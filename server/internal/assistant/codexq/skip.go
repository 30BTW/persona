package codexq

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// SkipHistory reports whether Persona closed an exact native call, including cards with a different set of remaining questions.
type SkipHistory interface {
	SkippedCodexQuestion(context.Context, proto.Interaction) (bool, error)
}

// SkippedCall checks the durable call history on a bounded context when the store supports it.
func SkippedCall(ctx context.Context, store any, ix proto.Interaction, timeout time.Duration) (bool, error) {
	history, ok := store.(SkipHistory)
	if !ok || !ix.IsNativeCodexQuestion() {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return history.SkippedCodexQuestion(ctx, ix)
}

// SkipOutcomeStore records an interaction outcome and reads it back.
type SkipOutcomeStore interface {
	FinishInteractionOccurrence(context.Context, proto.Interaction, string, *proto.Resolution) (matched, currentTerminal bool, err error)
	InteractionOutcome(context.Context, string) (string, *proto.Resolution, error)
}

// NewAttemptSlot is one queued answer's attempt slot. Its delivery worker holds the slot from the last check that
// the card is current until codex.answer returns. A skip takes the slot before it saves, so it never commits around
// an answer that is at the node, and the worker it kept waiting finds the card gone and sends nothing.
func NewAttemptSlot() chan struct{} { return make(chan struct{}, 1) }

// takeSlot waits for the worker's turn at slot. A nil slot has no skip to wait for. It reports false when ctx ends
// first.
func takeSlot(ctx context.Context, slot chan struct{}) bool {
	if slot == nil {
		return true
	}
	select {
	case slot <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func freeSlot(slot chan struct{}) {
	if slot != nil {
		<-slot
	}
}

// holdSlots takes every free slot without waiting. ok is false, with nothing held, when an attempt has one.
func holdSlots(slots []chan struct{}) (release func(), ok bool) {
	var held []chan struct{}
	release = func() {
		for _, slot := range held {
			<-slot
		}
	}
	for _, slot := range slots {
		if slot == nil {
			continue
		}
		select {
		case slot <- struct{}{}:
			held = append(held, slot)
		default:
			release()
			return func() {}, false
		}
	}
	return release, true
}

// PersistSkip verifies the saved cancellation before the manager retires the card. slots are the attempt slots of
// every card of the call, nil where no answer was queued: a skip retires them all. While one of their answers is at
// the node the skip is refused as unconfirmed and nothing is saved: that attempt's own result settles the card.
// Otherwise no attempt starts until PersistSkip returns, and the caller retires the cards under the lock it already
// holds, before any worker can look again.
func PersistSkip(ctx context.Context, store SkipOutcomeStore, ix proto.Interaction, r proto.Resolution, by string, timeout time.Duration, slots ...chan struct{}) error {
	release, ok := holdSlots(slots)
	if !ok {
		return ErrUnconfirmed
	}
	defer release()
	ctx, cancel := context.WithTimeout(db.WithEndedBy(context.WithoutCancel(ctx), by), timeout)
	defer cancel()
	matched, _, err := store.FinishInteractionOccurrence(ctx, ix, "cancelled", &r)
	if err != nil {
		return err
	}
	if !matched {
		return askround.ErrInteractionIDReused
	}
	_, kept, err := store.InteractionOutcome(ctx, ix.ID)
	if err != nil {
		return err
	}
	if kept == nil || !kept.IsQuestionCancel() {
		return askround.ErrInteractionIDReused
	}
	return nil
}

// DropQueuedAnswer forgets a skipped card's queued or unconfirmed answer and wakes its delivery worker, which
// finds the card gone and ends without another attempt.
func DropQueuedAnswer(intent **db.CodexQuestionIntent, delivery *proto.AnswerDelivery, waitReason *string, recheckCh chan<- struct{}) {
	*intent, *delivery, *waitReason = nil, proto.AnswerDelivery{}, ""
	Recheck(recheckCh)
}

// allowSkip derives the manager's action from the node's stable occurrence evidence.
func allowSkip(ix proto.Interaction, p proto.CodexInteractions, canStoreSkip bool) proto.Interaction {
	if ix.IsNativeCodexQuestion() {
		ix.CanCancel = canStoreSkip && p.NativeEvidence && !ix.CreatedAt.IsZero() &&
			slices.Contains(p.SkippableQuestions, proto.CodexQuestionID(ix.ID))
	}
	return ix
}

// RestoreListedIntent also consults the durable skip for the call if its remaining indices changed the card ID.
func RestoreListedIntent(ctx context.Context, store any, rec *db.InteractionRecord, ix proto.Interaction,
	sameOccurrence func(a, b proto.Interaction) bool, timeout time.Duration,
) (intent *db.CodexQuestionIntent, skip bool, err error) {
	intent, skip = RestoreIntent(rec, ix, sameOccurrence)
	if skip {
		return nil, true, nil
	}
	skipped, err := SkippedCall(ctx, store, ix, timeout)
	return intent, skipped || err != nil, err
}
