package codexq

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// PendingState exposes the mutable queued-answer fields of a pending Codex card under the fleet lock.
type PendingState struct {
	Ix                 proto.Interaction
	Codex              bool
	Delivery           *proto.AnswerDelivery
	Intent             **db.CodexQuestionIntent
	WaitReason         *string
	InterruptCh        *chan struct{}
	InterruptRequested *bool
	SourceUnknown      bool
	StopReminder       func()
}

// ResolveDecision reports whether HandleQueuedResolve handled the interaction resolve call.
type ResolveDecision struct {
	Handled       bool
	StartDelivery bool
	Err           error
}

// HandleQueuedResolve handles queued-answer interruption, unconfirmed/source-unavailable refusal,
// and initial queueing for a pending Codex question under the caller's lock.
func HandleQueuedResolve(
	ctx context.Context,
	st PendingState,
	r proto.Resolution,
	by string,
	hasAuth bool,
	persist func(context.Context, proto.Interaction, *db.CodexQuestionIntent) error,
) ResolveDecision {
	if st.Delivery.IsQueued() {
		if r.Action == "interrupt_and_deliver" && r.AnsweredBy == "" && !hasAuth && st.Ix.CanInterruptAnswer && !*st.InterruptRequested {
			if *st.Intent != nil {
				intent := **st.Intent
				intent.InterruptAuthorized = true
				if err := persist(ctx, st.Ix, &intent); err != nil {
					return ResolveDecision{Handled: true, Err: err}
				}
				*st.Intent = &intent
			}
			*st.InterruptRequested = true
			select {
			case *st.InterruptCh <- struct{}{}:
			default:
			}
		}
		return ResolveDecision{Handled: true, Err: ErrQueued}
	}
	if st.Delivery.IsUnconfirmed() && !r.Dismiss {
		return ResolveDecision{Handled: true, Err: ErrUnconfirmed}
	}
	if st.Ix.IsNativeCodexQuestion() && st.SourceUnknown && !r.Dismiss {
		return ResolveDecision{Handled: true, Err: ErrUnavailable}
	}
	if st.Codex && st.Ix.CanQueueAnswer && !hasAuth && !r.Dismiss && !r.Cancel {
		if r.Action == "interrupt_and_deliver" {
			return ResolveDecision{Handled: true, Err: ErrInvalidAnswer}
		}
		if err := ValidateAnswer(st.Ix, r); err != nil {
			return ResolveDecision{Handled: true, Err: err}
		}
		now := time.Now().UTC()
		if st.Ix.IsNativeCodexQuestion() {
			intent := &db.CodexQuestionIntent{Resolution: r, By: by, At: now}
			if err := persist(ctx, st.Ix, intent); err != nil {
				return ResolveDecision{Handled: true, Err: err}
			}
			*st.Intent = intent
		}
		*st.Delivery = proto.QueueAnswer(now)
		*st.WaitReason = "checking"
		*st.InterruptCh = make(chan struct{}, 1)
		*st.InterruptRequested = false
		st.StopReminder()
		return ResolveDecision{Handled: true, StartDelivery: true, Err: ErrQueued}
	}
	return ResolveDecision{}
}
