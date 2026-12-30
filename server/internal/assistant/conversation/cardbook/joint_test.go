package cardbook

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Some decisions read the session list and a card as of one moment. Each case runs one, and changes the card from
// elsewhere at the very time the list is read: the change must wait, or the decision was made on two moments.
func TestTheCardIsHeldWhileTheSessionListIsRead(t *testing.T) {
	held := func(b *Book, ix proto.Interaction) *Card {
		c := put(b, ix)
		b.RouteAsk(ix, "todo", NewLadder("mac", []string{"mac", "mac"}, []string{"lead", "main"}), start)
		return c
	}
	for name, tc := range map[string]struct {
		setup  func(*Book) *Card
		decide func(*Book, *Card, *sessionList)
	}{
		// A rung that starts its turn just now would lose a card it was given time for.
		"moving an overdue card": {
			func(b *Book) *Card { return held(b, permission("ix")) },
			func(b *Book, _ *Card, l *sessionList) {
				b.AdvanceOverdue(start.Add(time.Hour), NewHolds(time.Minute, time.Minute, 2), l, func(string) bool { return false }, "", anyone)
			},
		},
		// Approving a plan goes on in the mode the session had before it planned; its next list may drop that.
		"approving a plan": {
			func(b *Book) *Card {
				ix := permission("ix")
				ix.Kind = proto.IxPlan
				return put(b, ix)
			},
			func(b *Book, _ *Card, l *sessionList) {
				l.mode = proto.ModeBypass
				yes := true
				got := b.Answer(context.Background(), "ix", proto.Resolution{Approve: &yes, AnsweredBy: proto.AnsweredByAssistant, Mode: proto.ModeDefault}, NewAnswerer("device", anyone), l, &nativeStore{})
				if got.Answer().Mode != proto.ModeBypass {
					t.Fatalf("approved plan mode = %q, want %q", got.Answer().Mode, proto.ModeBypass)
				}
			},
		},
		// A turn that ends between the two would leave the approval paused for good.
		"accepting a question": {
			func(b *Book) *Card {
				return putApproval(b, permission("ix"), context.Background(), approvalops.Operation{})
			},
			func(b *Book, _ *Card, l *sessionList) {
				res, err := b.Ask(context.Background(), "ix", NewQuestion("q", "why?", ""), nil)
				if err != nil {
					panic(err)
				}
				b.Asked(res.Asking(), "", nil, l, windows(time.Hour))
			},
		},
		// A schedule that sees the card gone and the old state would take a waiting session for free.
		"what a session waits on": {
			func(b *Book) *Card { return put(b, permission("ix")) },
			func(b *Book, _ *Card, l *sessionList) { b.WaitingOf("mac", "run", l) },
		},
		// An answer queued between the check and the new list misses the stop, and waits for the next one.
		"keeping a list": {
			func(b *Book) *Card { return put(b, permission("ix")) },
			func(b *Book, _ *Card, l *sessionList) {
				b.RecheckIdle(fleetinventory.Observe("mac", nil, time.Time{}, nil, fleetinventory.Previous{}, false), l)
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			var b Book
			c := tc.setup(&b)
			var changed sync.WaitGroup
			early, read := false, false
			l := &sessionList{state: map[string]string{}, turn: map[string]bool{}}
			l.inside = func() {
				read = true
				done := make(chan struct{})
				changed.Go(func() { b.Take(c); close(done) })
				select {
				case <-done:
					early = true
				case <-time.After(50 * time.Millisecond):
				}
			}
			tc.decide(&b, c, l)
			changed.Wait()
			if !read || early {
				t.Fatalf("list read: %v; the card changed while it was: %v", read, early)
			}
		})
	}
}

func TestOneEndWins(t *testing.T) {
	for range 200 {
		var b Book
		c := put(&b, permission("ix"))
		var mu sync.Mutex
		var won []string
		win := func(name string, ok bool) {
			if ok {
				mu.Lock()
				defer mu.Unlock()
				won = append(won, name)
			}
		}
		var all sync.WaitGroup
		for range 3 {
			all.Go(func() { win("answer", answer(&b, "ix", allow(true)).Outcome() == AnswerTaken) })
			all.Go(func() { win("time", b.Leave(c, true, Grace{}).Left() == LeftClaimed) })
		}
		all.Go(func() { win("session", len(b.EndSession("run", func(string) bool { return true }, nil)) == 1) })
		all.Go(func() { win("terminal", b.TakeAnsweredThere(c)) })
		all.Wait()
		if len(won) != 1 {
			t.Fatalf("ended by %v", won)
		}
	}
}

// While an answer is saved, a waiter whose time runs out waits for it; when the save fails the card can be answered
// again, and the waiter hears the failure.
func TestTimeRunningOutWaitsForTheSave(t *testing.T) {
	for _, fail := range []error{nil, errStore} {
		var b Book
		c := put(&b, question("ix"))
		who := NewAnswerer("device", anyone).Saving(anyone)
		r := proto.Resolution{Answers: map[string]string{"which?": "a"}}
		got := b.Answer(context.Background(), "ix", r, who, &sessionList{}, &nativeStore{})
		if got.Outcome() != AnswerTaken {
			t.Fatalf("answer: %v %v", got.Outcome(), got.Err())
		}
		left := b.Leave(c, true, Grace{})
		if left.Left() != LeftSaving {
			t.Fatalf("left while saving: %v", left.Left())
		}
		b.Saved(c, fail)
		if _, err := left.Wait(); !errors.Is(err, fail) {
			t.Fatalf("the waiter heard %v, want %v", err, fail)
		}
		v, _ := b.View("ix")
		if v.Claimed() != (fail == nil) || v.Expired() {
			t.Fatalf("save failed %v: claimed %v, expired %v", fail != nil, v.Claimed(), v.Expired())
		}
	}
}

// An owner's decision that was refused gives the claim back and sends the waiter to decide again.
func TestARefusedDecisionIsGivenBack(t *testing.T) {
	var b Book
	ix := permission(ownercard.ActionInteractionID("batch", "item"))
	ix.OwnerProposal, ix.ApprovalBatchID, ix.ApprovalItemID = true, "batch", "item"
	c := put(&b, ix)
	if _, err := b.ClaimProposal(ix, allow(true), NewAnswerer("device", anyone)); err != nil {
		t.Fatal(err)
	}
	if _, err := b.ClaimProposal(ix, allow(false), NewAnswerer("device", anyone)); err == nil {
		t.Fatal("a second decision was claimed")
	}
	left := b.Leave(c, true, Grace{})
	if left.Left() != LeftSaving {
		t.Fatalf("time ran out during the decision: %v, want its waiter to wait for it", left.Left())
	}
	b.ReleaseProposal(c, errStore)
	if retry, _ := left.Wait(); !retry || b.EndedBy(c) != "" {
		t.Fatalf("retry %v, still ended by %q", retry, b.EndedBy(c))
	}
	if _, err := b.ClaimProposal(ix, allow(false), NewAnswerer("device", anyone)); err != nil {
		t.Fatalf("the next decision: %v", err)
	}
}

// Opening a proposal that is kept until it is answered starts no countdown for its waiter.
func TestAKeptProposalNeverRunsOut(t *testing.T) {
	for _, kept := range []bool{true, false} {
		var b Book
		ix := permission(ownercard.ActionInteractionID("batch", "item"))
		ix.OwnerProposal, ix.ApprovalBatchID, ix.ApprovalItemID, ix.Resumable, ix.NoExpiry = true, "batch", "item", true, kept
		c := put(&b, ix)
		wait, err := b.Await(c)
		if err != nil {
			t.Fatal(err)
		}
		b.NoteSeen(ix.ID, anyone, func(proto.Interaction) time.Duration { return time.Second }, time.Now())
		<-wait.Moved()
		if at := b.Expiry(c); at.IsZero() != kept {
			t.Errorf("kept %v: its waiter's time runs out at %v", kept, at)
		}
	}
}

func TestAHandoffIsSavedBeforeTheCardIsLetGo(t *testing.T) {
	for _, fail := range []error{nil, errStore} {
		var b Book
		ix := permission("ix")
		ix.Resumable = true
		put(&b, ix)
		b.RouteReview(ix, NewReview("", "mac", "reviewer"), start)
		var asSaved proto.Interaction
		_, err := b.HandToOwner("reviewer", "ix", proto.Delegate{Reason: "theirs"}, NewEscalation("", true, false, "p1", "", ""), 2, time.Now(),
			func(proto.Interaction) error { return nil }, func(ix proto.Interaction) error { asSaved = ix; return fail })
		if !errors.Is(err, fail) || asSaved.Delegate == nil || asSaved.Delegating {
			t.Fatalf("err %v, saved %+v", err, asSaved)
		}
		_, held := b.AnswersFrom("ix", "reviewer", false)
		v, _ := b.View("ix")
		if held != (fail != nil) || v.Told() == held {
			t.Fatalf("save failed %v: the reviewer still holds it %v, told %v", fail != nil, held, v.Told())
		}
		refused := answer(&b, "ix", proto.Resolution{Allow: new(bool), AnsweredBy: proto.AnsweredByAssistant}).Outcome() == AnswerRefused
		if refused != (fail == nil) {
			t.Fatalf("save failed %v: an assistant's answer refused %v", fail != nil, refused)
		}
	}
}

func TestAdvanceOverdueReportsExhaustedWorkCardsOnly(t *testing.T) {
	var b Book
	workIx := proto.Interaction{
		ID: "work_1", MachineID: "mac", SessionID: "run", Kind: proto.IxQuestion, ToolName: assistantwire.WorkCardTool,
		Questions: []proto.Question{{Question: "wait cap reached"}}, CreatedAt: start, ExpiresAt: start.Add(24 * time.Hour),
	}
	privateWorkIx := workIx
	privateWorkIx.ID, privateWorkIx.Private = "work_priv", true
	ordQ := question("ix_q")
	ordPerm := permission("ix_p")
	for _, ix := range []proto.Interaction{workIx, privateWorkIx, ordQ, ordPerm} {
		put(&b, ix)
		b.RouteAsk(ix, "todo_1", NewLadder("mac", []string{"mac"}, []string{"lead"}), start)
	}
	holds := NewHolds(time.Minute, time.Hour, 2)
	neverDead := func(string) bool { return false }
	notInternal := func(proto.Interaction) bool { return false }
	list := &sessionList{state: map[string]string{}}

	// Tick 1: park + reminder 1/2; Tick 2: reminder 2/2. Neither exhausts reminders yet.
	for step := 1; step <= 2; step++ {
		due := b.AdvanceOverdue(start.Add(time.Duration(2*step)*time.Minute), holds, list, neverDead, "", notInternal)
		if len(due.Remind) != 4 || len(due.Exhausted) != 0 {
			t.Fatalf("step %d: remind=%d exhausted=%d, want 4 and 0", step, len(due.Remind), len(due.Exhausted))
		}
	}
	// Tick 3: reminders ran out; only the non-private work card is reported in Exhausted.
	due := b.AdvanceOverdue(start.Add(6*time.Minute), holds, list, neverDead, "", notInternal)
	if len(due.Remind) != 0 || len(due.Exhausted) != 1 || due.Exhausted[0].Ix.ID != "work_1" || due.Exhausted[0].Todo != "todo_1" {
		t.Fatalf("step 3: remind=%d exhausted=%+v, want only work_1", len(due.Remind), due.Exhausted)
	}
}

func TestReleaseExhaustedRejectsClimbedTransferredReplacedAndExpiredCards(t *testing.T) {
	holds := NewHolds(time.Minute, time.Hour, 2)
	neverDead := func(string) bool { return false }
	notInternal := func(proto.Interaction) bool { return false }
	list := &sessionList{state: map[string]string{}}
	fp := func(ix proto.Interaction) string { return "fp_" + ix.ID }
	esc := NewEscalation("todo_1", true, false, assistantwire.LevelP1, "", "")

	exhaust := func(t *testing.T, id string) (*Book, OwnerCheck, time.Time) {
		t.Helper()
		var b Book
		ix := proto.Interaction{
			ID: id, MachineID: "mac", SessionID: "run", Kind: proto.IxQuestion, ToolName: assistantwire.WorkCardTool,
			Questions: []proto.Question{{Question: "wait cap reached"}}, CreatedAt: start, ExpiresAt: start.Add(24 * time.Hour),
		}
		put(&b, ix)
		b.RouteAsk(ix, "todo_1", NewLadder("mac", []string{"mac"}, []string{"lead"}), start)
		for step := 1; step <= 2; step++ {
			b.AdvanceOverdue(start.Add(time.Duration(2*step)*time.Minute), holds, list, neverDead, "", notInternal)
		}
		at := start.Add(6 * time.Minute)
		due := b.AdvanceOverdue(at, holds, list, neverDead, "", notInternal)
		if len(due.Exhausted) != 1 {
			t.Fatalf("expected 1 exhausted check for %s, got %+v", id, due.Exhausted)
		}
		return &b, due.Exhausted[0], at
	}

	t.Run("climb_task_rejects_stale_exhausted", func(t *testing.T) {
		b, ch, at := exhaust(t, "work_climb")
		up, _ := b.ClimbTask("lead", []string{ch.Ix.ID}, NewLadder("mac", []string{"mac"}, []string{"main"}), at.Add(time.Second))
		if len(up) != 1 || up[0].To != "main" {
			t.Fatalf("ClimbTask = %+v", up)
		}
		if out := b.ReleaseExhausted([]OwnerCheck{ch}, esc, fp, at.Add(2*time.Second)); len(out.Cards) != 0 {
			t.Fatalf("ReleaseExhausted stole climbed card: %+v", out.Cards)
		}
		if todo, ok := b.AnswersFrom(ch.Ix.ID, "main", false); !ok || todo != "todo_1" {
			t.Fatalf("climbed card not held by new rung main: ok=%v todo=%q", ok, todo)
		}
		if _, ok := b.EscalationOf(ch.Ix.ID, "", at.Add(2*time.Second)); ok {
			t.Fatal("stale ReleaseExhausted recorded an escalation for climbed card")
		}
	})

	t.Run("transfer_rejects_stale_exhausted", func(t *testing.T) {
		b, ch, at := exhaust(t, "work_transfer")
		tr := b.Transfer("lead2", at.Add(time.Second), func(todo, from string, _ proto.Interaction) string {
			if from == "lead" {
				return todo
			}
			return ""
		})
		if len(tr.Moves) != 1 || tr.Moves[0].To != "lead2" {
			t.Fatalf("Transfer = %+v", tr.Moves)
		}
		if out := b.ReleaseExhausted([]OwnerCheck{ch}, esc, fp, at.Add(2*time.Second)); len(out.Cards) != 0 {
			t.Fatalf("ReleaseExhausted stole transferred card: %+v", out.Cards)
		}
		if todo, ok := b.AnswersFrom(ch.Ix.ID, "lead2", false); !ok || todo != "todo_1" {
			t.Fatalf("transferred card not held by lead2: ok=%v todo=%q", ok, todo)
		}
		if _, ok := b.EscalationOf(ch.Ix.ID, "", at.Add(2*time.Second)); ok {
			t.Fatal("stale ReleaseExhausted recorded an escalation for transferred card")
		}
	})

	t.Run("replaced_card_rejects_stale_exhausted", func(t *testing.T) {
		b, ch, at := exhaust(t, "work_replace")
		newer := ch.Ix
		newer.CreatedAt = at.Add(time.Second)
		put(b, newer)
		b.RouteAsk(newer, "todo_1", NewLadder("mac", []string{"mac"}, []string{"lead"}), at.Add(time.Second))
		if out := b.ReleaseExhausted([]OwnerCheck{ch}, esc, fp, at.Add(2*time.Second)); len(out.Cards) != 0 {
			t.Fatalf("ReleaseExhausted stole replaced card: %+v", out.Cards)
		}
		if todo, ok := b.AnswersFrom(newer.ID, "lead", false); !ok || todo != "todo_1" {
			t.Fatalf("newer card lost its route: ok=%v todo=%q", ok, todo)
		}
	})

	t.Run("rerouted_card_rejects_stale_exhausted", func(t *testing.T) {
		b, ch, at := exhaust(t, "work_reroute")
		b.Unroute(ch.Ix)
		b.RouteAsk(ch.Ix, "todo_1", NewLadder("mac", []string{"mac"}, []string{"lead"}), at.Add(time.Second))
		if out := b.ReleaseExhausted([]OwnerCheck{ch}, esc, fp, at.Add(2*time.Second)); len(out.Cards) != 0 {
			t.Fatalf("ReleaseExhausted stole re-routed card: %+v", out.Cards)
		}
	})

	t.Run("expired_card_rejects_exhausted", func(t *testing.T) {
		b, ch, _ := exhaust(t, "work_expired")
		if out := b.ReleaseExhausted([]OwnerCheck{ch}, esc, fp, ch.Ix.ExpiresAt); len(out.Cards) != 0 {
			t.Fatalf("ReleaseExhausted released expired card: %+v", out.Cards)
		}
	})

	t.Run("unchanged_exhausted_releases_once", func(t *testing.T) {
		b, ch, at := exhaust(t, "work_ok")
		out := b.ReleaseExhausted([]OwnerCheck{ch}, esc, fp, at)
		if len(out.Cards) != 1 || out.Cards[0].ID != ch.Ix.ID || out.Cards[0].PushLevel != assistantwire.LevelP1 {
			t.Fatalf("first ReleaseExhausted = %+v", out.Cards)
		}
		if out2 := b.ReleaseExhausted([]OwnerCheck{ch}, esc, fp, at); len(out2.Cards) != 0 {
			t.Fatalf("second ReleaseExhausted = %+v, want 0", out2.Cards)
		}
		if out3 := b.ReleaseToUser([]string{ch.Ix.ID}, &proto.Delegate{Reason: "late"}, esc, fp, at); len(out3.Cards) != 0 {
			t.Fatalf("ReleaseToUser after ReleaseExhausted = %+v, want 0", out3.Cards)
		}
	})
}
