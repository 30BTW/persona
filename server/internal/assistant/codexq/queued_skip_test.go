package codexq

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A skip retires the card on Persona, so no delivery state of a native question answers it as queued, unconfirmed
// or unreadable. Everything else a queued or unconfirmed card refused before is still refused.
func TestSkipLeavesQueuedResolveToTheSkipPath(t *testing.T) {
	answer := proto.Resolution{Answers: map[string]string{"Color?": "Blue"}}
	skip, dismiss := proto.Resolution{Cancel: true}, proto.Resolution{Dismiss: true}
	for _, tc := range []struct {
		name          string
		native        bool
		delivery      proto.AnswerDelivery
		sourceUnknown bool
		r             proto.Resolution
		want          error // nil: not handled here
	}{
		{"queued skip", true, proto.QueueAnswer(time.Now()), false, skip, nil},
		{"unconfirmed skip", true, proto.QueueAnswer(time.Now()).AfterAttempt(proto.AnswerUnconfirmed), false, skip, nil},
		{"unreadable skip", true, proto.AnswerDelivery{}, true, skip, nil},
		{"unreadable unconfirmed skip", true, proto.QueueAnswer(time.Now()).AfterAttempt(proto.AnswerUnconfirmed), true, skip, nil},
		{"queued answer", true, proto.QueueAnswer(time.Now()), false, answer, ErrQueued},
		{"queued dismissal", true, proto.QueueAnswer(time.Now()), false, dismiss, ErrQueued},
		{"unconfirmed answer", true, proto.QueueAnswer(time.Now()).AfterAttempt(proto.AnswerUnconfirmed), false, answer, ErrUnconfirmed},
		{"unreadable answer", true, proto.AnswerDelivery{}, true, answer, ErrUnavailable},
		{"queued cancel of a card that is no native question", false, proto.QueueAnswer(time.Now()), false, skip, ErrQueued},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ix := sampleNativeIx(time.Now().UTC())
			if !tc.native {
				ix.ToolName, ix.ToolUseID, ix.NativeQuestionIndices = "", "", nil
			}
			delivery, was := tc.delivery, tc.delivery
			kept := &db.CodexQuestionIntent{Resolution: answer, By: "owner"}
			intent := kept
			var waitReason string
			var intCh, recheckCh, slot chan struct{}
			var intReq bool
			st := NewPendingState(ix, true, tc.sourceUnknown, func() { t.Error("the reminder was stopped") },
				&delivery, &intent, &waitReason, &intCh, &recheckCh, &slot, &intReq)
			handled, deliver, err := HandleQueuedResolve(t.Context(), st, tc.r, "owner", false,
				func(context.Context, proto.Interaction, *db.CodexQuestionIntent) error {
					t.Error("the saved answer was rewritten")
					return nil
				})
			if handled != (tc.want != nil) || deliver || !errors.Is(err, tc.want) {
				t.Fatalf("handled=%t deliver=%t err=%v, want %v", handled, deliver, err, tc.want)
			}
			if delivery != was || intent != kept || slot != nil {
				t.Fatalf("the resolve call changed the queued answer: %+v %+v", delivery, intent)
			}
		})
	}
}

type skipWriteStub struct {
	during func()
	err    error
	wrote  int
}

func (s *skipWriteStub) FinishInteractionOccurrence(context.Context, proto.Interaction, string, *proto.Resolution) (bool, bool, error) {
	s.wrote++
	s.during()
	return s.err == nil, true, s.err
}

func (s *skipWriteStub) InteractionOutcome(context.Context, string) (string, *proto.Resolution, error) {
	return "cancelled", &proto.Resolution{Cancel: true}, nil
}

// A skip holds every free slot of the call while it saves and lets them go on every way out; with an answer at the
// node it saves nothing.
func TestPersistSkipTakesTheAttemptSlots(t *testing.T) {
	ix, skip := sampleNativeIx(time.Now().UTC()), proto.Resolution{Cancel: true}
	free, other, atNode := NewAttemptSlot(), NewAttemptSlot(), NewAttemptSlot()
	held := func() int { return len(free) + len(other) }
	store := &skipWriteStub{during: func() {
		if held() != 2 {
			t.Errorf("%d of 2 slots held during the write", held())
		}
	}}
	if err := PersistSkip(t.Context(), store, ix, skip, "owner", time.Second, free, nil, other); err != nil || store.wrote != 1 || held() != 0 {
		t.Fatalf("free slots: err=%v writes=%d held=%d", err, store.wrote, held())
	}
	store.err = errors.New("could not save skip")
	if err := PersistSkip(t.Context(), store, ix, skip, "owner", time.Second, free, other); !errors.Is(err, store.err) || held() != 0 {
		t.Fatalf("failed write: err=%v held=%d", err, held())
	}
	store.err, store.wrote = nil, 0
	atNode <- struct{}{} // a delivery attempt has this card's slot
	for _, slots := range [][]chan struct{}{{atNode}, {free, atNode, other}, {free, other, atNode}} {
		if err := PersistSkip(t.Context(), store, ix, skip, "owner", time.Second, slots...); !errors.Is(err, ErrUnconfirmed) || store.wrote != 0 || held() != 0 {
			t.Fatalf("answer at the node: err=%v writes=%d held=%d", err, store.wrote, held())
		}
	}
	if len(atNode) != 1 {
		t.Fatal("the refused skip took the attempt's slot away")
	}
}

// The worker holds its slot from the check that the card is current until the node's result is applied, and not
// while it waits for the next attempt. A skip that holds the slot keeps the next attempt from starting; once it
// retired the card and woke the worker, the worker ends without another call.
func TestDeliverHoldsTheSlotThroughEachResult(t *testing.T) {
	busy := &rpc.Error{Code: proto.CodexAnswerBusy}
	for _, tc := range []struct {
		name   string
		result error
		ends   string // the hook the final result reaches
	}{
		{"confirmed", nil, "finish"}, {"lost", errors.New("connection lost"), "failure"},
		{"gone", &rpc.Error{Code: proto.CodexAnswerGone}, "failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ix := sampleNativeIx(time.Now().UTC())
				ix.ExpiresAt = time.Now().Add(time.Hour)
				slot, recheck := NewAttemptSlot(), make(chan struct{}, 1)
				results := make(chan error)
				current, calls, ended := true, 0, ""
				holding := func(step string) {
					if len(slot) != 1 {
						t.Errorf("%s ran without the slot", step)
					}
				}
				hooks := deliveryFuncs{
					IsCurrentF: func() bool { holding("the current check"); return current },
					ShowF:      func() {},
					CallNodeF: func(context.Context, map[string]any) error {
						holding("the node call")
						calls++
						return <-results
					},
					SetWaitF:     func(string) bool { holding("the wait reason"); return true },
					LogWaitF:     func(string) {},
					MarkFailureF: func(context.Context, string) { holding("the failure"); ended = "failure" },
					FinishF:      func(proto.Resolution, string, string) { holding("the settlement"); ended = "finish" },
				}
				done := make(chan struct{})
				go func() {
					defer close(done)
					Deliver(t.Context(), ix, proto.Resolution{}, "owner", time.Minute, nil, recheck, slot, hooks)
				}()
				synctest.Wait()
				if _, ok := holdSlots([]chan struct{}{slot}); ok || calls != 1 {
					t.Fatalf("a skip took the slot of an answer at the node (calls=%d)", calls)
				}
				results <- busy
				synctest.Wait()
				release, ok := holdSlots([]chan struct{}{slot})
				if !ok {
					t.Fatal("the worker kept its slot while waiting for the next attempt")
				}
				time.Sleep(time.Minute) // sleep-ok: the bubble's clock passes every retry delay while the skip saves
				synctest.Wait()
				if calls != 1 {
					t.Fatalf("an attempt started while a skip held the slot (calls=%d)", calls)
				}
				release() // the write failed: the queued answer goes on
				synctest.Wait()
				if calls != 2 {
					t.Fatalf("the worker did not go on after the skip let go (calls=%d)", calls)
				}
				results <- tc.result
				synctest.Wait()
				select {
				case <-done:
				default:
					t.Fatal("the worker did not end with its result")
				}
				if ended != tc.ends || len(slot) != 0 {
					t.Fatalf("ended in %q with %d slots held, want %q and none", ended, len(slot), tc.ends)
				}
			})
		})
	}
	t.Run("skipped", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ix := sampleNativeIx(time.Now().UTC())
			ix.ExpiresAt = time.Now().Add(time.Hour)
			slot, recheck := NewAttemptSlot(), make(chan struct{}, 1)
			results := make(chan error)
			current, calls := true, 0
			hooks := waitingDeliveryHooks(t)
			hooks.IsCurrentF = func() bool { return current }
			hooks.CallNodeF = func(context.Context, map[string]any) error { calls++; return <-results }
			done := make(chan struct{})
			go func() {
				defer close(done)
				Deliver(t.Context(), ix, proto.Resolution{}, "owner", time.Minute, nil, recheck, slot, hooks)
			}()
			synctest.Wait()
			results <- busy
			synctest.Wait()
			release, ok := holdSlots([]chan struct{}{slot})
			if !ok {
				t.Fatal("the waiting worker kept its slot")
			}
			intent, delivery, reason := &db.CodexQuestionIntent{}, proto.QueueAnswer(time.Now()), "busy"
			current = false // the skip is saved: the manager retires the card before the lock opens
			DropQueuedAnswer(&intent, &delivery, &reason, recheck)
			release()
			synctest.Wait()
			select {
			case <-done:
			default:
				t.Fatal("the worker of a skipped card still waits")
			}
			if calls != 1 || intent != nil || !delivery.IsOpen() || reason != "" || len(slot) != 0 {
				t.Fatalf("after the skip: calls=%d intent=%v delivery=%q reason=%q slots=%d", calls, intent, delivery.Code(), reason, len(slot))
			}
		})
	})
}

// Skip is offered only where the manager would take it: a terminal-only card refuses everything but a hand-back.
func TestDisplayOffersSkipOnlyWhereItWorks(t *testing.T) {
	ix := sampleNativeIx(time.Now().UTC())
	queued := proto.QueueAnswer(time.Now())
	for _, tc := range []struct {
		name                   string
		delivery               proto.AnswerDelivery
		terminalOnly, unknown  bool
		canSkip, wantCanCancel bool
	}{
		{"open", proto.AnswerDelivery{}, false, false, true, true},
		{"queued", queued, false, false, true, true},
		{"unconfirmed", queued.AfterAttempt(proto.AnswerUnconfirmed), false, false, true, true},
		{"unreadable", proto.AnswerDelivery{}, false, true, true, true},
		{"terminal only", proto.AnswerDelivery{}, true, false, true, false},
		{"no stable occurrence", queued, false, false, false, false},
	} {
		if got := DisplayInteraction(ix, tc.delivery, tc.terminalOnly, tc.unknown, "", false, tc.canSkip); got.CanCancel != tc.wantCanCancel {
			t.Errorf("%s: CanCancel=%t, want %t", tc.name, got.CanCancel, tc.wantCanCancel)
		}
	}
	listed := ix
	listed.TerminalOnly = true
	if got := DisplayInteraction(listed, proto.AnswerDelivery{}, false, false, "", false, true); got.CanCancel {
		t.Error("a card the node lists as terminal-only offers Skip")
	}
}
