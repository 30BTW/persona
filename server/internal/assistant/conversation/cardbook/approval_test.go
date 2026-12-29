package cardbook

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/codexq"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"pgregory.net/rapid"
)

func usual(approvalops.Operation, string) string { return "ended" }

func decide(b *Book, c *Card) DecideResult {
	return b.Decide(context.Background(), c, allow(true), NewAnswerer("device", anyone), nil)
}

// Expiry, a disconnect and the owner's answer all go through one claim, so an approval never gets two ends.
func TestAnApprovalEndsOnce(t *testing.T) {
	for range 100 {
		var b Book
		c := putApproval(&b, permission("ix"), context.Background(), approvalops.Operation{})
		var won atomic.Int32
		var all sync.WaitGroup
		for range 8 {
			all.Go(func() {
				if b.EndPrepared(context.Background(), c, NewEnding("expired", "", ""), usual) {
					won.Add(1)
					b.Deliver(c, proto.Resolution{})
				}
			})
			all.Go(func() {
				if decide(&b, c).Deciding() == DecideWon {
					won.Add(1)
					b.Deliver(c, proto.Resolution{})
				}
			})
		}
		all.Wait()
		if won.Load() != 1 {
			t.Fatalf("%d ends", won.Load())
		}
	}
}

func TestALateTimerDoesNotEndANewerWait(t *testing.T) {
	var b Book
	c := putApproval(&b, permission("ix"), context.Background(), approvalops.Operation{})
	old, _ := b.StartWait(c, windows(time.Hour))
	now, _ := b.StartWait(c, windows(time.Hour))
	if old == now {
		t.Fatal("the wait kept its number")
	}
	if b.WaitOver(c, old, Grace{}) {
		t.Error("the old wait is over a second time")
	}
	if _, ok := b.DetachWait(c, old); ok {
		t.Error("the old wait's timer kept the card for the owner")
	}
	if b.EndPrepared(context.Background(), c, NewEnding("expired", "", "").WhenWaitOver(old), usual) {
		t.Error("the old wait's timer ended the card")
	}
	if !b.EndPrepared(context.Background(), c, NewEnding("expired", "", "").WhenWaitOver(now), usual) {
		t.Error("the wait's own timer did not")
	}
}

// Past its deadline an approval takes no answer and no question, though its timer has not fired yet.
func TestAPastDeadlineCountsBeforeItsTimer(t *testing.T) {
	past := time.Now().Add(-time.Second)
	for name, set := range map[string]func(*Prepared){
		"kept for the owner": func(a *Prepared) { a.clarified, a.waiting = true, true },
		"asked about":        func(a *Prepared) { a.clarified = true },
	} {
		var b Book
		c := putApproval(&b, permission("ix"), context.Background(), approvalops.Operation{})
		set(c.prepared)
		c.prepared.decisionDeadline = past
		if got := decide(&b, c).Deciding(); got != DecideExpired {
			t.Errorf("%s: deciding = %v", name, got)
		}
		res, err := b.Ask(context.Background(), "ix", NewQuestion("q", "why?", ""), nil)
		if _, _, late := res.Late(); err != nil || !late {
			t.Errorf("%s: a question: late %v, %v", name, late, err)
		}
	}
	var b Book
	once := permission("once")
	once.ExpiresAt = past
	c := b.Register(NewDraft(once, start).Prepared(NewPrepared(context.Background(), approvalops.Operation{}, true)), nil).Card()
	if got := decide(&b, c).Deciding(); got != DecideExpired {
		t.Errorf("one shot: deciding = %v", got)
	}
	if _, ok := b.DetachWait(c, 0); ok {
		t.Error("a one-shot approval was kept for the owner")
	}
}

// While a question is on its way neither an answer nor another question goes ahead of it, and both give up with ctx.
func TestAQuestionOnItsWayIsWaitedFor(t *testing.T) {
	var b Book
	c := putApproval(&b, permission("ix"), context.Background(), approvalops.Operation{})
	first, err := b.Ask(context.Background(), "ix", NewQuestion("q1", "why?", ""), nil)
	if err != nil {
		t.Fatal(err)
	}
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if res := b.Decide(gone, c, allow(true), NewAnswerer("device", anyone), nil); !errors.Is(res.Err(), context.Canceled) {
		t.Errorf("answer: %v", res.Err())
	}
	if _, err := b.Ask(gone, "ix", NewQuestion("q2", "and?", ""), nil); !errors.Is(err, context.Canceled) {
		t.Errorf("question: %v", err)
	}
	decided := make(chan Deciding, 1)
	go func() { decided <- decide(&b, c).Deciding() }()
	select {
	case got := <-decided:
		t.Fatalf("decided during the question: %v", got)
	case <-time.After(30 * time.Millisecond):
	}
	b.Asked(first.Asking(), "", errStore, &sessionList{}, windows(time.Hour))
	if got := <-decided; got != DecideWon {
		t.Fatalf("after it failed: %v", got)
	}
}

// A turn answers the questions accepted before it began: one asked during it keeps the approval paused until the next
// turn is over.
func TestAQuestionWaitsForItsOwnTurn(t *testing.T) {
	var b Book
	c := putApproval(&b, permission("ix"), context.Background(), approvalops.Operation{})
	ask := func(id string) {
		t.Helper()
		q, err := b.Ask(context.Background(), "ix", NewQuestion(id, "why?", ""), nil)
		if err != nil {
			t.Fatal(err)
		}
		b.Sending(q.Asking())
		if out := b.Asked(q.Asking(), "", nil, &sessionList{}, windows(time.Hour)); out.Err != nil {
			t.Fatal(out.Err)
		}
	}
	want := func(step string, accepted, answered uint64, onTurn, paused bool) {
		t.Helper()
		b.mu.Lock()
		defer b.mu.Unlock()
		if p := c.prepared; p.acceptedSeq != accepted || p.answeredSeq != answered || p.turnActive != onTurn || p.paused != paused {
			t.Fatalf("%s: accepted %d, answered %d, on a turn %v, paused %v; want %d, %d, %v, %v", step, p.acceptedSeq, p.answeredSeq,
				p.turnActive, p.paused, accepted, answered, onTurn, paused)
		}
	}
	ask("q1")
	want("asked", 1, 0, false, true)
	b.TurnStarted("mac", "run")
	ask("q2")
	want("asked again during the turn", 2, 0, true, true)
	if shown := b.TurnEnded("mac", "run", windows(time.Hour)); len(shown) != 0 {
		t.Fatalf("the wait went on with a question open: %+v", shown)
	}
	want("the first turn is over", 2, 1, false, true)
	b.TurnStarted("mac", "run")
	if shown := b.TurnEnded("mac", "run", windows(time.Hour)); len(shown) != 1 {
		t.Fatalf("%d cards shown again, want the approval", len(shown))
	}
	want("the second turn is over", 2, 2, false, false)
}

// The second of two answers hears how the first one ended, not that it is under way.
func TestASecondAnswerHearsTheOutcome(t *testing.T) {
	var b Book
	c := putApproval(&b, permission("ix"), context.Background(), approvalops.Operation{})
	won := decide(&b, c)
	second := make(chan DecideResult, 1)
	go func() { second <- decide(&b, c) }()
	select {
	case <-second:
		t.Fatal("the second answer did not wait")
	case <-time.After(30 * time.Millisecond):
	}
	notice := &TerminalNotice{ID: "ix", Status: "stale"}
	b.Decided(won.Decision(), "cancelled", "stale", "gone stale", proto.Resolution{Dismiss: true}, notice, errStore)
	b.Deliver(c, proto.Resolution{})
	if got := <-second; got.Deciding() != DecideOver || got.Notice() != notice {
		t.Fatalf("second = %v, notice %v", got.Deciding(), got.Notice())
	}
}

func TestAnAssistantCannotAnswerWhatIsTheOwners(t *testing.T) {
	var b Book
	ix := permission("ix")
	ix.Resumable = true
	c := putApproval(&b, ix, context.Background(), approvalops.Operation{})
	b.RouteReview(c.ix, NewReview("", "mac", "reviewer"), start)
	ok := func(proto.Interaction) error { return nil }
	if _, err := b.HandToOwner("reviewer", "ix", proto.Delegate{}, NewEscalation("", true, false, "", "", ""), 2, time.Now(), ok, ok); err != nil {
		t.Fatal(err)
	}
	r := allow(true)
	r.AnsweredBy = proto.AnsweredByAssistant
	if res := b.Decide(context.Background(), c, r, NewAnswerer("", anyone), nil); !errors.Is(res.Err(), cardanswer.ErrHandedToOwner) {
		t.Fatalf("decide = %v", res.Err())
	}
}

// A card can be handed on after a supervisor was let through and before its answer is claimed: the answer is then no
// longer its to give. Who answers without having been handed the card, as a chain's rung that denies, is not asked.
func TestOnlyWhoStillHasTheCardAnswersIt(t *testing.T) {
	for name, claim := range map[string]func(*Book, *Card, Answerer) error{
		"card": func(b *Book, _ *Card, who Answerer) error {
			return b.Answer(context.Background(), "ix", allow(true), who, &sessionList{}, &nativeStore{}).Err()
		},
		"approval": func(b *Book, c *Card, who Answerer) error {
			return b.Decide(context.Background(), c, allow(true), who, nil).Err()
		},
	} {
		t.Run(name, func(t *testing.T) {
			raise := func() (*Book, *Card) {
				b := new(Book)
				var c *Card
				if name == "approval" {
					c = putApproval(b, permission("ix"), context.Background(), approvalops.Operation{})
				} else {
					c = put(b, permission("ix"))
				}
				b.RouteAsk(c.ix, "todo", NewLadder("mac", nil, []string{"lead"}), start)
				b.Transfer("next", start, func(todo, _ string, _ proto.Interaction) string { return todo })
				return b, c
			}
			as := NewAnswerer("", anyone)
			b, c := raise()
			if err := claim(b, c, as.Reviewing(HandedTo("lead", mainIs("main")))); !errors.Is(err, cardanswer.ErrHandedOn) {
				t.Fatalf("the former supervisor: %v", err)
			}
			if v, ok := b.View("ix"); !ok || v.Claimed() {
				t.Fatal("the refused answer changed the card")
			}
			if err := claim(b, c, as.Reviewing(HandedTo("next", mainIs("main")))); err != nil {
				t.Fatalf("the new supervisor: %v", err)
			}
			for who, may := range map[string]Answerer{"the main conversation": as.Reviewing(HandedTo("main", mainIs("main"))), "a rung that was not handed it": as} {
				b, c := raise()
				if err := claim(b, c, may); err != nil {
					t.Errorf("%s: %v", who, err)
				}
			}
			// The main conversation was let through as such, and another took its place before the claim.
			main := "main"
			former := as.Reviewing(HandedTo("main", func() string { return main }))
			b, c = raise()
			main = "new main"
			if err := claim(b, c, former); !errors.Is(err, cardanswer.ErrHandedOn) {
				t.Fatalf("the former main conversation: %v", err)
			}
			if err := claim(b, c, as.Reviewing(HandedTo("new main", func() string { return main }))); err != nil {
				t.Fatalf("the new main conversation: %v", err)
			}
		})
	}
}

// A card that ended before a former supervisor's answer came in tells how it ended, not that it was handed on.
func TestAFormerSupervisorHearsHowTheCardEnded(t *testing.T) {
	past := permission("ix")
	past.ExpiresAt = time.Now().Add(-time.Minute)
	queued := codexQuestion("ix")
	queued.CanQueueAnswer = true
	pick := proto.Resolution{Answers: map[string]string{"which?": "a"}}
	decided := func(want Deciding) func(*testing.T, *Book, *Card, Answerer) {
		return func(t *testing.T, b *Book, c *Card, who Answerer) {
			if got := b.Answer(context.Background(), "ix", allow(true), who, &sessionList{}, &nativeStore{}); b.IsCurrent(c) && got.Outcome() != AnswerPrepared {
				t.Fatalf("answer = %v, %v", got.Outcome(), got.Err())
			}
			if got := b.Decide(context.Background(), c, allow(true), who, nil); got.Deciding() != want {
				t.Fatalf("decide = %v, %v, want %v", got.Deciding(), got.Err(), want)
			}
		}
	}
	for name, tc := range map[string]struct {
		put  func(*Book) *Card
		end  func(*Book, *Card)
		hear func(*testing.T, *Book, *Card, Answerer)
	}{
		"its time was up, though its timer is late": {
			func(b *Book) *Card {
				return b.Register(NewDraft(past, start).Prepared(NewPrepared(context.Background(), approvalops.Operation{}, true)), nil).Card()
			}, func(*Book, *Card) {}, decided(DecideExpired)},
		"cancelled": {
			func(b *Book) *Card {
				return putApproval(b, permission("ix"), context.Background(), approvalops.Operation{})
			},
			func(b *Book, c *Card) {
				b.EndPrepared(context.Background(), c, NewEnding("cancelled", "", ""), usual)
				b.Deliver(c, proto.Resolution{Cancel: true})
			}, decided(DecideOver)},
		"out of the book": {
			func(b *Book) *Card {
				return putApproval(b, permission("ix"), context.Background(), approvalops.Operation{})
			},
			func(b *Book, c *Card) { b.Take(c) }, decided(DecideOver)},
		"answered": {
			func(b *Book) *Card { return put(b, permission("ix")) },
			func(b *Book, _ *Card) { answer(b, "ix", allow(false)) },
			func(t *testing.T, b *Book, _ *Card, who Answerer) {
				got := b.Answer(context.Background(), "ix", allow(true), who, &sessionList{}, &nativeStore{})
				if first, _ := got.First(); got.Outcome() != AnswerSecond || first.Allow == nil || *first.Allow {
					t.Fatalf("answer = %v, %v, first %+v", got.Outcome(), got.Err(), first)
				}
			}},
		"its answer waits for Codex": {
			func(b *Book) *Card { return putNative(t, b, queued) },
			func(b *Book, _ *Card) { answer(b, "ix", pick) },
			func(t *testing.T, b *Book, _ *Card, who Answerer) {
				if got := b.Answer(context.Background(), "ix", pick, who, &sessionList{}, &nativeStore{}); !errors.Is(got.Err(), codexq.ErrQueued) {
					t.Fatalf("answer = %v, %v", got.Outcome(), got.Err())
				}
			}},
	} {
		t.Run(name, func(t *testing.T) {
			b := new(Book)
			c := tc.put(b)
			b.RouteAsk(b.Interaction(c), "todo", NewLadder("mac", nil, []string{"lead"}), start)
			b.Transfer("next", start, func(todo, _ string, _ proto.Interaction) string { return todo })
			tc.end(b, c)
			tc.hear(t, b, c, NewAnswerer("", anyone).Reviewing(HandedTo("lead", mainIs("main"))))
		})
	}
}

// An answer Codex could not take for a draft or a dialog may be given again, by who has the card then.
func TestAnAnswerSentBackIsGivenAgainOnlyByWhoHasTheCard(t *testing.T) {
	pick := proto.Resolution{Answers: map[string]string{"which?": "a"}}
	for code, open := range map[string]bool{screen.InputDraft: true, screen.DialogOpen: true, proto.AnswerUnconfirmed: false} {
		t.Run(code, func(t *testing.T) {
			b, ix := new(Book), codexQuestion("ix")
			ix.CanQueueAnswer = true
			c := putNative(t, b, ix)
			b.RouteAsk(ix, "todo", NewLadder("mac", nil, []string{"lead"}), start)
			give := func(who string) Answered {
				return b.Answer(context.Background(), "ix", pick, NewAnswerer("", anyone).Reviewing(HandedTo(who, mainIs("main"))), &sessionList{}, &nativeStore{})
			}
			if got := give("lead"); got.Outcome() != AnswerQueued || !got.Deliver() {
				t.Fatalf("first answer = %v, %v", got.Outcome(), got.Err())
			}
			b.NoteDeliveryStopped(context.Background(), c, code, &nativeStore{})
			b.Transfer("next", start, func(todo, _ string, _ proto.Interaction) string { return todo })
			want := cardanswer.ErrHandedOn
			if !open {
				want = codexq.ErrUnconfirmed
			}
			if got := give("lead"); !errors.Is(got.Err(), want) {
				t.Fatalf("the former supervisor = %v, %v, want %v", got.Outcome(), got.Err(), want)
			}
			if got := give("next"); got.Deliver() != open {
				t.Fatalf("the new supervisor = %v, %v, want delivered %v", got.Outcome(), got.Err(), open)
			}
		})
	}
}

func TestAWithdrawalKeepsEveryoneElseOff(t *testing.T) {
	var b Book
	c := putApproval(&b, permission("ix"), context.Background(), approvalops.Operation{})
	held := b.HoldToWithdraw("ix")
	if held.Found() != WithdrawHeld || b.HoldToWithdraw("ix").Found() != WithdrawWait {
		t.Fatal("two withdrawals hold the approval")
	}
	gone, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if res := b.Decide(gone, c, allow(true), NewAnswerer("device", anyone), nil); res.Deciding() != DecideNot {
		t.Fatalf("answered while it was being withdrawn: %v", res.Deciding())
	}
	b.KeepAsked(held)
	if got := decide(&b, c).Deciding(); got != DecideWon {
		t.Fatalf("after the withdrawal failed: %v", got)
	}
	if b.HoldToWithdraw("ix").Found() != WithdrawSettled {
		t.Fatal("an answered approval can be withdrawn")
	}
}

// A record that recovery closes is not brought back by a restore reading it at the same time.
func TestRecoveryHoldsTheCardsWhileItCloses(t *testing.T) {
	var b Book
	restored := make(chan struct{})
	early := false
	_, _, found, err := b.Recover("ix", anyone, "cancelled", "cancelled", "", "", proto.Resolution{}, func() error {
		go func() { put(&b, permission("ix")); close(restored) }()
		select {
		case <-restored:
			early = true
		case <-time.After(30 * time.Millisecond):
		}
		return nil
	})
	<-restored
	if err != nil || found != RecoverAbsent || early {
		t.Fatalf("found %v, %v; a card came back during the close: %v", found, err, early)
	}
	b.EndSession("run", func(string) bool { return true }, nil)
	if _, _, _, err := b.Recover("ix", anyone, "cancelled", "", "", "", proto.Resolution{}, nil); !errors.Is(err, ErrBeingAnswered) {
		t.Fatalf("closing a card that is being answered: %v", err)
	}
}

// A new proposal takes the place of the one eligible older one, and of no other card.
func TestRapidANewProposalSupersedesOne(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var b Book
		type spec struct{ session, token, state string }
		specs := map[string]spec{}
		eligible, asking := 0, 0
		for i := range rapid.IntRange(0, 6).Draw(t, "cards") {
			s := spec{rapid.SampledFrom([]string{"run", "other"}).Draw(t, "session"), rapid.SampledFrom([]string{"token", "else", ""}).Draw(t, "token"),
				rapid.SampledFrom([]string{"asked", "first wait", "claimed", "asking"}).Draw(t, "state")}
			if s.state == "asking" && asking > 0 {
				s.state = "asked"
			}
			ix := permission(fmt.Sprint("ix", i))
			ix.SessionID = s.session
			c := putApproval(&b, ix, context.Background(), approvalops.Operation{})
			c.prepared.op.Replacement, c.prepared.clarified = s.token, s.state != "first wait"
			switch s.state {
			case "claimed":
				c.claimed = true
			case "asking":
				c.prepared.attempt = &ClarifyAttempt{Done: make(chan struct{})}
			}
			if s.session == "run" && s.token == "token" && (s.state == "asked" || s.state == "asking") {
				eligible++
				if s.state == "asking" {
					asking++
				}
			}
			specs[ix.ID] = s
		}
		fresh := permission("new")
		d := NewDraft(fresh, start).Prepared(NewPrepared(context.Background(), approvalops.Operation{Replacement: "token"}, false))
		got, wait := b.register(d, nil)
		if wait != nil {
			if asking == 0 || b.cards["new"] != nil {
				t.Fatalf("waits for %d questions, registered %v", asking, b.cards["new"] != nil)
			}
			return
		}
		if (got.Replaced() != nil) != (eligible > 0) {
			t.Fatalf("superseded %v with %d eligible", got.Replaced() != nil, eligible)
		}
		for id, s := range specs {
			c := b.cards[id]
			if ended := c.prepared.terminal; ended != (c == got.Replaced()) || !ended && c.claimed != (s.state == "claimed") {
				t.Fatalf("card %s (%+v): ended %v, claimed %v", id, s, ended, c.claimed)
			}
		}
		if old := got.Replaced(); old != nil && (!old.claimed || old.resolution.Reason != "replaced" || old.prepared.reportStatus != "replaced") {
			t.Fatalf("superseded card: claimed %v, %+v, reported %q", old.claimed, old.resolution, old.prepared.reportStatus)
		}
	})
}
