//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/directionwake"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance/acceptancetest"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// Decisions that can wait (#4930, decision_wait.go). All names, ids and texts are placeholders.

// A decision that can wait is raised without a push and without a card, and is in Needs you at once with its default.
func TestDecisionThatCanWaitIsNotPushed(t *testing.T) {
	s, f, todo, posts, _ := conclusionService(t, false)
	briefingOn(s, true)
	waitsForReview(t, s, f, todo.ID, "两种走法：A 先灰度，B 直接全量。")
	reviewTask(t, s, todo.ID, waitingDecision())
	if n := deadlinePushes(f, todo.ID); n != 0 {
		t.Fatalf("%d pushes, want none", n)
	}
	if cards := cardsWith(posts(), rolloutReason); len(cards) != 0 {
		t.Fatalf("a card went out: %q", cards)
	}
	a := askOf(s, todo.ID)
	if a == nil || !a.ForBriefing || !a.NoCard || a.MessageID != "" || !a.Reversible {
		t.Fatalf("ask %+v", a)
	}
	if d := time.Until(a.Deadline); d < 23*time.Hour || d > 24*time.Hour {
		t.Fatalf("its 24-hour default moved: in %v", d)
	}
	ask, ok := s.todoAsks(context.Background())[todo.ID]
	if !ok || ask.Recommend != "先灰度 10%" || ask.Default != defaultTaken || !ask.ForBriefing {
		t.Fatalf("not in Needs you as any decision, marked as held: %+v", ask)
	}
	s.retryAcceptance(time.Now().Add(20 * time.Minute)) // no card is due while it waits
	if cards := cardsWith(posts(), rolloutReason); len(cards) != 0 {
		t.Fatalf("the retry posted its card: %q", cards)
	}
}

// can_wait is ignored for a decision that is never taken by default, one whose deadline is near, and when the daily briefing on is not due while the owner would still have 12 hours to answer (the answer says why: testdata/prompts/tool_results/task_review.golden); without can_wait nothing changes. (With no briefing on at all it is held: TestUnansweredDecisionReachesTheOwner.)
func TestDecisionThatCannotWaitIsPushedAsBefore(t *testing.T) {
	needsLarkLayer(t)
	on := func(s *Service) { briefingOn(s, true) }
	for _, c := range []struct {
		name     string
		args     func() map[string]any
		briefing func(*Service)
	}{
		{"cannot be undone", func() map[string]any { a := dropTableDecision(); a["can_wait"] = true; return a }, on},
		{"cannot be undone, no briefing on", func() map[string]any { a := dropTableDecision(); a["can_wait"] = true; return a }, func(s *Service) { briefingOn(s, false) }},
		{"others will see it", func() map[string]any { a := waitingDecision(); a["why_owner"] = whyVisible; return a }, on},
		{"a deadline that is not taken by default", func() map[string]any {
			a := waitingDecision()
			a["deadline"], a["reversible"] = "20h", false
			return a
		}, on},
		{"a deadline within 12 hours", func() map[string]any {
			a := waitingDecision()
			a["deadline"], a["reversible"] = "11h", true
			return a
		}, on},
		// The default is taken 24 hours after it is raised: a briefing 14 hours from now leaves the owner 10.
		{"the briefing comes too late for its default", waitingDecision, func(s *Service) { briefingIn(s, 14*time.Hour, true) }},
		{"the briefing comes too late for its own deadline", func() map[string]any {
			a := waitingDecision()
			a["deadline"], a["reversible"] = "13h", true
			return a
		}, func(s *Service) { briefingIn(s, 3*time.Hour, true) }},
		{"no briefing within 24 hours", func() map[string]any {
			a := waitingDecision()
			a["deadline"], a["reversible"] = "120h", true
			return a
		}, func(s *Service) {
			day := int(time.Now().Add(48 * time.Hour).In(s.location(context.Background())).Weekday())
			if day == 0 {
				day = 7
			}
			setTasks(s, schedule.Task{ID: "morning", Title: "morning", Prompt: "p", Repeat: schedule.RepeatDaily, Time: "12:00", Weekdays: []int{day}, Enabled: true, Facts: true})
		}},
		{"not marked", rolloutDecision, on},
	} {
		s, f, todo, posts, _ := conclusionService(t, false)
		c.briefing(s)
		waitsForReview(t, s, f, todo.ID, "两种走法。")
		args := c.args()
		reviewTask(t, s, todo.ID, args)
		a := askOf(s, todo.ID)
		if a == nil || a.ForBriefing || a.NoCard || a.MessageID == "" {
			t.Errorf("%s: ask %+v", c.name, a)
		}
		if n := deadlinePushes(f, todo.ID); n != 1 {
			t.Errorf("%s: %d pushes, want 1", c.name, n)
		}
		if cards := cardsWith(posts(), args["reason"].(string)); len(cards) != 1 {
			t.Errorf("%s: %d cards, want 1", c.name, len(cards))
		}
	}
	// A deadline of its own waits when a briefing is due 12 hours before it.
	s, f, todo, _, _ := conclusionService(t, false)
	briefingOn(s, true)
	waitsForReview(t, s, f, todo.ID, "两种走法。")
	args := waitingDecision()
	args["deadline"], args["reversible"] = "13h", true
	reviewTask(t, s, todo.ID, args)
	if a := askOf(s, todo.ID); !a.ForBriefing || deadlinePushes(f, todo.ID) != 0 {
		t.Errorf("a 13-hour deadline with a briefing within the hour did not wait: %+v", a)
	}
}

// A decision whose hold could not be written is not held in memory only: it is pushed when it is raised, and the supervisor is not told that it waits for a briefing.
func TestDecisionThatCannotBeKeptAsHeldIsPushed(t *testing.T) {
	s, f, todo, _, _ := conclusionService(t, false)
	briefingOn(s, true)
	waitsForReview(t, s, f, todo.ID, "两种走法。")
	st := acceptPutFails()
	// Only the acceptance write fails: keep the settings so the replacement store cannot reset the briefing's time zone.
	if err := st.memStore.PutSetting(context.Background(), settingsKey, s.settings(context.Background())); err != nil {
		t.Fatal(err)
	}
	s.setStore(func() Store { return st })
	setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
	reviewTask(t, s, todo.ID, waitingDecision())
	if a := askOf(s, todo.ID); a == nil || a.ForBriefing || a.NoCard {
		t.Fatalf("ask %+v", a)
	}
	if n := deadlinePushes(f, todo.ID); n != 1 {
		t.Fatalf("%d pushes, want 1", n)
	}
}

// can_wait is the decision's: any other verdict with it is refused.
func TestCanWaitIsForDecisionsOnly(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	waitsForReview(t, s, f, todo.ID, "做完了。")
	accept := func() map[string]any {
		return map[string]any{"verdict": "accepted", "note": "做完了", "checks": completeReviewChecks(todoNow(s, todo.ID))}
	}
	withWait := accept()
	withWait["can_wait"] = true
	if _, err := reviewErr(s, todo.ID, withWait); err == nil {
		t.Fatal("accepted with can_wait")
	}
	if v := todoNow(s, todo.ID); v.DoneAt != nil || v.Supervision.State != todobook.ReviewPending || len(v.Supervision.Reviews) != 0 {
		t.Fatalf("a refused review changed the task: %+v", v.Supervision)
	}
	reviewTask(t, s, todo.ID, accept()) // without can_wait the same review goes through
	if v := todoNow(s, todo.ID); v.DoneAt == nil {
		t.Fatalf("not accepted without can_wait: %+v", v.Supervision)
	}
}

// The briefing lists a held decision with its recommendation; once one reached the owner with it, it is not pushed later.
func TestBriefingListsADecisionThatWaited(t *testing.T) {
	needsBriefingModule(t)
	s, f, todo, _, _ := conclusionService(t, false)
	briefingOn(s, true)
	waitsForReview(t, s, f, todo.ID, "两种走法。")
	reviewTask(t, s, todo.ID, waitingDecision())
	now := time.Now()
	facts := s.briefFactsAt(context.Background(), now, "morning")
	if len(facts.Accept) != 1 || facts.Accept[0].ID != todo.ID {
		t.Fatalf("the briefing's rows: %+v", facts.Accept)
	}
	if row := s.briefBodyOf(facts, "morning").Accept[0]; row.Outcome != acceptance.OutcomeDecide || row.Recommend != "先灰度 10%" || row.AskedAt.IsZero() {
		t.Fatalf("the brief item's row: %+v", row)
	}
	// A run whose facts were made for another round changes nothing.
	old := *facts
	old.Accept = []modapi.BriefBoardRow{{ID: todo.ID, Asked: now.Add(-time.Hour)}}
	s.briefListed(&old)
	if !askOf(s, todo.ID).ForBriefing {
		t.Fatal("another round's row ended the wait")
	}
	s.briefListed(facts)
	if a := askOf(s, todo.ID); a.ForBriefing || !a.AcceptedAt.IsZero() {
		t.Fatalf("after the briefing: %+v", a)
	}
	s.sweepWaitingDecisions(now.Add(48 * time.Hour))
	if n := deadlinePushes(f, todo.ID); n != 0 {
		t.Fatalf("pushed %d times after a briefing listed it", n)
	}
}

// A held decision the briefing that is on did not list is pushed after all, once, with its card: none ran within 24 hours.
func TestHeldDecisionIsPushedWhenNoBriefingListsIt(t *testing.T) {
	needsLarkLayer(t)
	s, f, todo, posts, _ := conclusionService(t, false)
	briefingOn(s, true)
	waitsForReview(t, s, f, todo.ID, "两种走法。")
	reviewTask(t, s, todo.ID, waitingDecision())
	acceptancetest.Edit(s.accept, todo.ID, func(a *acceptance.Ask) { a.Deadline = time.Time{} }) // only what is tested ends the wait
	s.sweepWaitingDecisions(time.Now().Add(time.Minute))
	if n := deadlinePushes(f, todo.ID); n != 0 {
		t.Fatalf("pushed while a briefing was still to come")
	}
	at := time.Now().Add(directionwake.WaitFor)
	f.mu.Lock()
	f.failNotify = 1 // the hub does not take the first push: the decision stays held and the next sweep pushes it
	f.mu.Unlock()
	s.sweepWaitingDecisions(at)
	if a := askOf(s, todo.ID); !a.ForBriefing || deadlinePushes(f, todo.ID) != 0 {
		t.Fatalf("a push the hub did not take ended the wait: %+v", a)
	}
	at, listed := at.Add(time.Minute), s.revision.ListRevision()
	s.sweepWaitingDecisions(at)
	s.sweepWaitingDecisions(at.Add(time.Hour))
	if n := deadlinePushes(f, todo.ID); n != 1 {
		t.Errorf("%d pushes, want 1", n)
	}
	// Its card is due from the push, as a raised decision's is from its ask: the next tick posts it, once.
	if a, told := askOf(s, todo.ID), s.revision.ListRevision() != listed; a.ForBriefing || a.NoCard || !a.PushedAt.Equal(at) || !told {
		t.Fatalf("ask %+v, the lists were told to read it again: %v", a, told)
	}
	s.retryAcceptance(at.Add(10 * time.Minute))
	s.retryAcceptance(at.Add(20 * time.Minute))
	if cards := cardsWith(posts(), rolloutReason); len(cards) != 1 {
		t.Errorf("%d cards, want 1", len(cards))
	}
	if a := askOf(s, todo.ID); a.NoCard || a.MessageID == "" || !a.AcceptedAt.IsZero() {
		t.Errorf("ask %+v", a)
	}
}

// A card that cannot go out when the held decision is pushed is tried again for acceptPostWindow from the push, not from when the decision was raised a day before.
func TestHeldDecisionsCardIsRetriedFromThePush(t *testing.T) {
	needsLarkLayer(t)
	s, f, todo, posts, _ := conclusionService(t, false)
	briefingOn(s, true)
	waitsForReview(t, s, f, todo.ID, "两种走法。")
	reviewTask(t, s, todo.ID, waitingDecision())
	acceptancetest.Edit(s.accept, todo.ID, func(a *acceptance.Ask) { a.Deadline = time.Time{} })
	at := time.Now().Add(directionwake.WaitFor)
	s.sweepWaitingDecisions(at)
	away := true
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		if away {
			return nil, errors.New("the manager is away")
		}
		return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_me", Features: FeishuFeatures{Main: true, Cards: true, Reports: true}}, nil
	})
	s.retryAcceptance(at.Add(10 * time.Minute))
	if a := askOf(s, todo.ID); a.NoCard || a.MessageID != "" {
		t.Fatalf("a status that could not be read gave the card up: %+v", a)
	}
	away = false
	s.retryAcceptance(at.Add(20 * time.Minute))
	if cards := cardsWith(posts(), rolloutReason); len(cards) != 1 || askOf(s, todo.ID).MessageID == "" {
		t.Fatalf("%d cards after the retry, want 1", len(cards))
	}
}

// A lead's can_wait decision that is the direction's only work tells main at once (#33596); the deferred push after 24h then happens once and does not tell main a second time.
func TestLeaderConversationHeldDecisionEscalatesWhenPushed(t *testing.T) {
	for _, space := range []bool{false, true} {
		t.Run(map[bool]string{false: "original", true: "USM03"}[space], func(t *testing.T) {
			s, f, todo := newLeaderService(t)
			if space {
				setSettings(t, s, func(v *Settings) { v.Leaders = nil })
				spaceSupervised(s, "space-alpha", "lead1")
			}
			briefingOn(s, true)
			waitsForReview(t, s, f, todo.ID, "两种走法。")
			args := waitingDecision()
			args["todo_id"] = todo.ID
			if _, err := runJSON(t, s, "lead1", "task_review", args); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "immediate held escalation", func() bool { return len(f.noticesTo("conv1")) == 1 })
			s.sweepWaitingDecisions(time.Now().Add(directionwake.WaitFor))
			if n := deadlinePushes(f, todo.ID); n != 1 {
				t.Fatalf("%d pushes, want 1", n)
			}
			waitFor(t, "no duplicate escalation", func() bool { return len(f.noticesTo("conv1")) == 1 })
		})
	}
}

// A held decision that no briefing brought to the owner is pushed while they still have 11 hours to answer, and its default is taken at the deadline as any decision's.
func TestHeldDecisionIsPushedBeforeItsDefaultIsTaken(t *testing.T) {
	s, f, todo, _, _ := conclusionService(t, false)
	briefingOn(s, true)
	waitsForReview(t, s, f, todo.ID, "两种走法。")
	reviewTask(t, s, todo.ID, waitingDecision())
	sent := len(sentToAgent(f))
	deadline := askOf(s, todo.ID).Deadline
	s.sweepDecisionDeadlines(deadline.Add(-directionwake.WaitNotice - time.Minute))
	if n := deadlinePushes(f, todo.ID); n != 0 {
		t.Fatalf("pushed %d times with more than 11 hours to its deadline", n)
	}
	s.sweepDecisionDeadlines(deadline.Add(-directionwake.WaitNotice))
	if n := deadlinePushes(f, todo.ID); n != 1 || len(sentToAgent(f)) != sent {
		t.Fatalf("%d pushes 11 hours before its deadline, want 1; sent %q", n, sentToAgent(f)[sent:])
	}
	pastDeadline(t, s, todo.ID) // its default is unchanged
	s.sweepDecisionDeadlines(time.Now())
	if a := askOf(s, todo.ID); !a.ByDefault || len(sentToAgent(f)) != sent+1 {
		t.Fatalf("its default was not taken at the deadline: %+v", a)
	}
}

// ageDecision makes task id's decision by older, as if that time had passed: the sweeps read the clock themselves.
func ageDecision(t *testing.T, s *Service, id string, by time.Duration) {
	replaceLedgerWithDoc(t, s, func(doc *turns.TaskTurnsDoc) {
		turn := doc.Turns[id]
		turn.At, turn.RecoveredEndAt = turn.At.Add(-by), time.Time{}
		doc.Turns[id] = turn
	})
	age := func(times ...*time.Time) {
		for _, at := range times {
			if !at.IsZero() {
				*at = at.Add(-by)
			}
		}
	}
	acceptancetest.Edit(s.accept, id, func(a *acceptance.Ask) {
		age(&a.AskedAt, &a.Deadline, &a.DueAt, &a.PushedAt, &a.RecheckAt, &a.RaisedAt)
	})
	s.todos.mu.Lock()
	defer s.todos.mu.Unlock()
	reviews := s.todos.todos[id].Supervision.Reviews
	r := &reviews[len(reviews)-1]
	age(&r.At, &r.RecheckAt)
}

// Until the owner answers it, a decision is in Needs you or a push or a briefing brought it to them, whatever its deadline and recommendation, held or not, with the briefing on, off or switched, with pushes the hub does not take, and with immersive mode, which holds a push back for good. It goes to its supervisor only after the owner was told of it, with WaitNotice to answer one that waited; let lie there, it is back in Needs you a day later, without a default, and pushed, at most once in RemindEvery until it is answered.
func TestUnansweredDecisionReachesTheOwner(t *testing.T) {
	const never, day, notice, remind = -1, int(directionwake.RaiseAgainAfter / time.Hour), int(directionwake.WaitNotice / time.Hour), int(directionwake.RemindEvery / time.Hour)
	rapid.Check(t, func(rt *rapid.T) {
		s, f, todo, _, _ := conclusionServiceOn(t, planUpdateStore{&planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}, false)
		immersive := func() bool { // and whether the hub takes the next push
			mode := rapid.SampledFrom([]string{assistantwire.AttentionNormal, assistantwire.AttentionImmersive}).Draw(rt, "attention")
			if err := s.attentionMode().PutMode(t.Context(), assistantwire.Attention{Mode: mode, Until: time.Now().Add(time.Hour)}); err != nil {
				rt.Fatal(err)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			f.failNotify = rapid.IntRange(0, 1).Draw(rt, "the hub does not take a push")
			return mode == assistantwire.AttentionImmersive
		}
		on := rapid.Bool().Draw(rt, "a briefing is on")
		briefingOn(s, on)
		waitsForReview(t, s, f, todo.ID, "两种走法。")
		args, days := rolloutDecision(), rapid.IntRange(0, 4).Draw(rt, "days to its own deadline")
		args["can_wait"] = rapid.Bool().Draw(rt, "can wait")
		if rapid.Bool().Draw(rt, "recommends a grant") { // never taken by default
			args["options"] = []map[string]any{{"label": "先灰度 10%", "leads_to": "x", "grants_execute": true}, {"label": "直接全量", "leads_to": "y"}}
		} else if days > 0 {
			args["deadline"], args["reversible"] = fmt.Sprint(24*days, "h"), true
		}
		unheard := immersive()
		reviewTask(t, s, todo.ID, args)
		first, pushes := askOf(s, todo.ID), deadlinePushes(f, todo.ID)
		waits, told, last, back, raised := first.ForBriefing || first.Unpushed, never, never, never, never // the hours
		if heard := pushes == 1 && !unheard; heard == waits {
			rt.Fatalf("held %v, unpushed %v after %d pushes, immersive mode %v", first.ForBriefing, first.Unpushed, pushes, unheard)
		} else if heard {
			told, last = 0, 0
		}
		answered := rapid.IntRange(0, 14*day).Draw(rt, "the hour the owner looks and answers")
		for h := range 14 * day {
			if rapid.IntRange(0, 9).Draw(rt, "the briefing is switched") == 0 {
				on = !on
				briefingOn(s, on)
			}
			if a := askOf(s, todo.ID); (a.ForBriefing || a.Unpushed || !a.RaisedAt.IsZero()) && rapid.IntRange(0, 29).Draw(rt, "a briefing brings it") == 0 {
				facts := &briefFacts{Accept: []modapi.BriefBoardRow{{ID: todo.ID, Asked: a.AskedAt}}}
				if rapid.Bool().Draw(rt, "on its card") {
					s.briefAsked(facts, []string{todo.ID})
				} else {
					s.briefListed(facts)
				}
				if last = h; told == never { // it counts as the push that was due
					told = h
				}
			}
			unheard = immersive()
			s.sweepDecisionDeadlines(time.Now())
			a, n := askOf(s, todo.ID), deadlinePushes(f, todo.ID)
			_, listed := s.todoAsks(context.Background())[todo.ID]
			if a.ByDefault {
				if raised != never || first.Deadline.IsZero() || h < max(day, 24*days) {
					rt.Fatalf("hour %d: a default was taken, raised again at %d", h, raised)
				}
				return
			}
			if n > pushes {
				if n != pushes+1 || unheard || first.ForBriefing && h < day-notice || raised != never && last >= raised && h-last < remind {
					rt.Fatalf("hour %d: %d pushes more, the last at %d, raised again at %d, immersive mode %v", h, n-pushes, last, raised, unheard)
				}
				if pushes, last = n, h; told == never {
					told = h
				}
			}
			switch returned := !a.RecheckAt.IsZero(); {
			case returned == listed, !listed && told == never:
				rt.Fatalf("hour %d: with its supervisor %v, in Needs you %v, the owner told at %d", h, returned, listed, told)
			case returned && back == never:
				if back = h; h < day || waits && h-told < notice {
					rt.Fatalf("hour %d: back with its supervisor, the owner told at %d", h, told)
				}
			case returned && (raised != never || h-back >= day):
				rt.Fatalf("hour %d: with its supervisor since %d, raised again at %d", h, back, raised)
			case !returned && back != never && raised == never:
				raised = h
			case raised != never && last < raised && h-raised > 4*day:
				rt.Fatalf("hour %d: raised again at %d and not pushed", h, raised)
			}
			if h >= answered && listed {
				if rec := answerAsk(s, todo.ID, map[string]string{"option": "直接全量"}); rec.Code != http.StatusOK {
					rt.Fatalf("hour %d: not answerable: %d %s", h, rec.Code, rec.Body.String())
				}
				ageDecision(t, s, todo.ID, 10*24*time.Hour)
				s.sweepDecisionDeadlines(time.Now())
				if _, listed := s.todoAsks(context.Background())[todo.ID]; listed || deadlinePushes(f, todo.ID) != pushes {
					rt.Fatal("still in Needs you or pushed after the answer")
				}
				return
			}
			ageDecision(t, s, todo.ID, time.Hour)
		}
	})
}

// Answered from Needs you while it waits, a held decision is taken as any other and never pushed.
func TestHeldDecisionAnsweredInNeedsYouIsNotPushed(t *testing.T) {
	s, f, todo, _, _ := conclusionService(t, false)
	briefingOn(s, true)
	waitsForReview(t, s, f, todo.ID, "两种走法。")
	reviewTask(t, s, todo.ID, waitingDecision())
	sent := len(sentToAgent(f))
	if rec := answerAsk(s, todo.ID, map[string]string{}); rec.Code != 200 {
		t.Fatalf("OK: %d %s", rec.Code, rec.Body.String())
	}
	if got := sentToAgent(f)[sent:]; len(got) != 1 || !strings.Contains(got[0], "先灰度 10%") {
		t.Fatalf("to the agent: %q", got)
	}
	s.sweepWaitingDecisions(time.Now().Add(48 * time.Hour))
	if n := deadlinePushes(f, todo.ID); n != 0 {
		t.Fatalf("pushed %d times after it was answered", n)
	}
}

// A run that was only sent has not reached the owner: the hold stays, through a turn that failed, and the decision is pushed after all. The run's finished push (with the `brief` item listing every row) ends it, and so does the briefing's Lark card for the rows it shows.
func TestOnlyABriefingThatReachedTheOwnerEndsTheWait(t *testing.T) {
	needsBriefingModule(t)
	start := func(t *testing.T) (*Service, *fakeHub, Todo, *briefRun) {
		s, f, todo, _, _ := conclusionService(t, false)
		briefingOn(s, true)
		waitsForReview(t, s, f, todo.ID, "两种走法。")
		reviewTask(t, s, todo.ID, waitingDecision())
		run := &briefRun{Facts: s.briefFactsAt(context.Background(), time.Now(), "morning"), Label: "morning"}
		s.briefSetTaskRun("morning", run)
		s.briefSent(schedule.ScheduleRun{RefID: "morning", SessionID: "conv-briefing", Retried: true})
		if a := askOf(s, todo.ID); !a.ForBriefing {
			t.Fatalf("sending the run ended the wait: %+v", a)
		}
		return s, f, todo, run
	}
	t.Run("the turn failed", func(t *testing.T) {
		s, f, todo, _ := start(t)
		if run, _, claimed := s.retainedBriefingRunner().ClaimMirror("conv-briefing", "⏰ morning", "failed-turn", true); run != nil || claimed {
			t.Fatal("a failed turn got the briefing card")
		}
		if got, _, _ := s.retainedBriefingRunner().ClaimPush("conv-briefing", string(i18n.ZhHans), false); got != "" || !askOf(s, todo.ID).ForBriefing {
			t.Fatalf("a turn that is not the run's ended the wait (%q)", got)
		}
		s.sweepWaitingDecisions(askOf(s, todo.ID).Deadline.Add(-directionwake.WaitNotice))
		if n := deadlinePushes(f, todo.ID); n != 1 {
			t.Fatalf("%d pushes after a briefing that failed, want 1", n)
		}
	})
	t.Run("the finished push", func(t *testing.T) {
		s, f, todo, _ := start(t)
		if got, _, _ := s.retainedBriefingRunner().ClaimPush("conv-briefing", string(i18n.ZhHans), true); got == "" {
			t.Fatal("no counts for the run's push")
		}
		if a := askOf(s, todo.ID); a.ForBriefing || a.PushedAt.IsZero() || !a.AcceptedAt.IsZero() {
			t.Fatalf("after the run's push: %+v", a)
		}
		s.sweepWaitingDecisions(time.Now().Add(48 * time.Hour))
		if n := deadlinePushes(f, todo.ID); n != 0 {
			t.Fatalf("pushed %d times after the briefing reached the owner", n)
		}
	})
	t.Run("the card", func(t *testing.T) {
		s, _, todo, run := start(t)
		s.briefAsked(run.Facts, nil) // the card had no room for its row
		if !askOf(s, todo.ID).ForBriefing {
			t.Fatal("a card that did not show it ended the wait")
		}
		_, _, shown := s.briefCard(run.Facts, run.Label, "早上好")
		s.briefAsked(run.Facts, shown)
		if a := askOf(s, todo.ID); a.ForBriefing || a.PushedAt.IsZero() || !a.AcceptedAt.IsZero() {
			t.Fatalf("after the card: shown %q, ask %+v", shown, a)
		}
	})
}

// The background supervisor's held decision is told to the main conversation once it is pushed after all, as a leader's is: its task's ledger names the main conversation, so who raised it is kept with the held decision. That goes for the push of a day's wait and for the reminder at its deadline, when its default did not reach the Agent.
func TestBackgroundSupervisorsHeldDecisionEscalatesWhenItIsPushed(t *testing.T) {
	for name, push := range map[string]func(*Service, *fakeHub, string){
		"after a day": func(s *Service, _ *fakeHub, _ string) { s.sweepWaitingDecisions(time.Now().Add(directionwake.WaitFor)) },
		"reminded at its deadline": func(s *Service, f *fakeHub, id string) {
			pastDeadline(t, s, id)
			fail := func(err error) { f.mu.Lock(); f.failSend = err; f.mu.Unlock() }
			fail(errors.New("node down"))
			s.sweepTaskDeadlines(time.Now())
			fail(nil)
		},
	} {
		t.Run(name, func(t *testing.T) { heldDecisionEscalates(t, push) })
	}
}

func heldDecisionEscalates(t *testing.T, push func(s *Service, f *fakeHub, id string)) {
	t.Helper()
	s, f, todo := newBackgroundService(t)
	briefingOn(s, true)
	setSettings(t, s, func(v *Settings) { v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "bg1", "server" })
	f.known["bg1"] = true
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "bg1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "两种走法。", 0)
	waitFor(t, "main's supervision message", func() bool { return len(f.noticesTo("conv1")) == 1 })
	bg := "bg1"
	tellLegacyBackground(t, s, f, todo.ID, bg)
	args := waitingDecision()
	args["todo_id"] = todo.ID
	res, err := runJSON(t, s, bg, "task_review", args)
	if err != nil {
		t.Fatalf("the background supervisor's needs_user: %s %v", res, err)
	}
	if a := askOf(s, todo.ID); a == nil || !a.ForBriefing || a.RaisedBy != bg {
		t.Fatalf("the held decision does not say who raised it: %+v", a)
	}
	if n := f.noticesTo("conv1"); len(n) != 1 {
		t.Fatalf("a held decision added a main message: %q", n)
	}
	push(s, f, todo.ID)
	if n := deadlinePushes(f, todo.ID); n != 1 {
		t.Fatalf("%d pushes, want 1", n)
	}
	waitFor(t, "main's escalation", func() bool { return len(f.noticesTo("conv1")) == 2 })
	n := f.noticesTo("conv1")[1]
	for _, want := range []string{"跟进它的后台督办对话判断要用户决定", "后台督办对话推荐：先灰度 10%"} {
		if !strings.Contains(n, want) {
			t.Errorf("the main conversation's message lacks %q:\n%s", want, n)
		}
	}
	if a := askOf(s, todo.ID); a.ForBriefing || a.RaisedBy != "" {
		t.Errorf("the pushed decision is still kept as held: %+v", a)
	}
}

// The main conversation's own held decision on a task of its own is not told back to it when it is pushed.
func TestMainConversationsHeldDecisionIsNotEscalated(t *testing.T) {
	s, f, todo, _, _ := conclusionService(t, false)
	briefingOn(s, true)
	waitsForReview(t, s, f, todo.ID, "两种走法。")
	reviewTask(t, s, todo.ID, waitingDecision())
	if a := askOf(s, todo.ID); a == nil || !a.ForBriefing || a.RaisedBy != "" {
		t.Fatalf("ask %+v", a)
	}
	s.sweepWaitingDecisions(time.Now().Add(directionwake.WaitFor))
	if n := deadlinePushes(f, todo.ID); n != 1 {
		t.Fatalf("%d pushes, want 1", n)
	}
	id := superviseSignal{Todo: todo.ID, Kind: sigEscalated}.id()
	s.supervise.mu.Lock()
	defer s.supervise.mu.Unlock()
	if _, waits := s.supervise.pending[id]; waits || s.supervise.sent[id] != "" {
		t.Fatal("the main conversation is told of its own decision")
	}
}

func TestUSM03Immediate(t *testing.T) {
	s, f, todo := newLeaderService(t)
	setSettings(t, s, func(v *Settings) { v.Leaders = nil })
	spaceSupervised(s, "space-alpha", "lead1")
	waitsForReview(t, s, f, todo.ID, "Choose a release.")
	args := rolloutDecision()
	args["todo_id"] = todo.ID
	if _, err := runJSON(t, s, "lead1", "task_review", args); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "escalation to main", func() bool { return strings.Contains(strings.Join(f.noticesTo("conv1"), " "), "space-alpha") })
	if len(f.noticesTo("lead1")) != 0 {
		t.Fatal("unexpected side delivery")
	}
}

// #33596: A fires only when the reviewed task was the direction's only work; B tells main once after 2h with no briefing.
func TestHeldMainNoticeWiring(t *testing.T) {
	newAsk := func(t *testing.T, briefed bool, setup func(*Service, *fakeHub)) (*Service, *fakeHub, Todo) {
		s, f, todo := newLeaderService(t)
		briefingOn(s, briefed)
		waitsForReview(t, s, f, todo.ID, "两种走法。")
		if setup != nil {
			setup(s, f)
		}
		return s, f, todo
	}
	setAsked := func(s *Service, id string, at time.Time) {
		acceptancetest.Edit(s.accept, id, func(a *acceptance.Ask) { a.AskedAt = at })
	}
	review := func(t *testing.T, s *Service, f *fakeHub, todo Todo) string {
		args := waitingDecision()
		args["todo_id"] = todo.ID
		res, err := runJSON(t, s, "lead1", "task_review", args)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	sibling := func(s *Service, f *fakeHub, status, state string) {
		f.setSessions("box", proto.Session{SessionID: "s1", MachineID: "box", Status: proto.StatusDone},
			proto.Session{SessionID: "sib001", MachineID: "box", Status: status})
		s.todos.mu.Lock()
		s.todos.todos["todo_sib"] = &Todo{ID: "todo_sib", Title: "sib", Origin: "lead1", Agents: []TodoAgent{{MachineID: "box", SessionID: "sib001"}},
			Supervision: &Supervision{Supervisor: "lead1", State: state}}
		s.todos.mu.Unlock()
	}
	t.Run("A blockers: another working task or follow-up blocks; stopped sibling does not", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			block bool
			setup func(*Service, *fakeHub)
		}{
			{"another working task", true, func(s *Service, f *fakeHub) { sibling(s, f, proto.StatusWorking, "") }},
			{"follow-up this direction", true, func(s *Service, f *fakeHub) {
				setTasks(s, schedule.Task{ID: "fu1", Title: "fu", Prompt: "p", Repeat: schedule.RepeatOnce,
					At: time.Now().Add(time.Hour), Enabled: true, SessionID: "lead1"})
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s, f, todo := newAsk(t, true, tc.setup)
				res := review(t, s, f, todo)
				waitFor(t, "held ask", func() bool { return askOf(s, todo.ID) != nil && !askOf(s, todo.ID).AskedAt.IsZero() })
				flushSuperviseDigest(t, context.Background(), s)
				got, told := len(f.noticesTo("conv1")), !askOf(s, todo.ID).MainToldAt.IsZero()
				if tc.block {
					if got != 0 || told || strings.Contains(res, "only active work") {
						t.Fatalf("A fired with blocker: notices=%d res=%s", got, res)
					}
					return
				}
				if got != 1 || !told || !strings.Contains(res, "only active work") {
					t.Fatalf("A did not fire: notices=%d res=%s", got, res)
				}
				if !strings.Contains(f.noticesTo("conv1")[0], "blocking the direction") {
					t.Fatalf("A wording: %s", f.noticesTo("conv1")[0])
				}
			})
		}
	})
	t.Run("stopped sibling is not active after the session list shows it idle", func(t *testing.T) {
		s, f, todo := newAsk(t, true, func(s *Service, f *fakeHub) { sibling(s, f, proto.StatusIdle, todobook.ReviewPending) })
		res := review(t, s, f, todo)
		waitFor(t, "held ask", func() bool { return askOf(s, todo.ID) != nil && !askOf(s, todo.ID).AskedAt.IsZero() })
		flushSuperviseDigest(t, context.Background(), s)
		if len(f.noticesTo("conv1")) != 1 || askOf(s, todo.ID).MainToldAt.IsZero() || !strings.Contains(res, "only active work") {
			t.Fatalf("A did not fire: notices=%d res=%s", len(f.noticesTo("conv1")), res)
		}
	})
	t.Run("B 2h01m tells once, no repeat, reload keeps told", func(t *testing.T) {
		s, f, todo := newAsk(t, false, func(s *Service, f *fakeHub) { sibling(s, f, proto.StatusWorking, "") })
		review(t, s, f, todo)
		waitFor(t, "held ask", func() bool { return askOf(s, todo.ID) != nil && !askOf(s, todo.ID).AskedAt.IsZero() })
		setAsked(s, todo.ID, time.Now().Add(-directionwake.FallbackAfter-time.Minute))
		s.sweepWaitingDecisions(time.Now())
		flushSuperviseDigest(t, context.Background(), s)
		if got := len(f.noticesTo("conv1")); got != 1 {
			t.Fatalf("B notices=%d want 1", got)
		}
		n := f.noticesTo("conv1")[0]
		if !strings.Contains(n, "2h no-briefing fallback") || strings.Contains(n, "blocking the direction") {
			t.Fatalf("B wording = %s", n)
		}
		rereadAsks(s)
		setAsked(s, todo.ID, time.Now().Add(-directionwake.FallbackAfter-2*time.Minute))
		s.sweepWaitingDecisions(time.Now().Add(time.Hour))
		flushSuperviseDigest(t, context.Background(), s)
		if got := len(f.noticesTo("conv1")); got != 1 {
			t.Fatalf("after reload B told %d times", got)
		}
	})
	t.Run("answered held decision is never told by B", func(t *testing.T) {
		s, f, todo := newAsk(t, false, func(s *Service, f *fakeHub) { sibling(s, f, proto.StatusWorking, "") })
		review(t, s, f, todo)
		waitFor(t, "held ask", func() bool { return askOf(s, todo.ID) != nil && !askOf(s, todo.ID).AskedAt.IsZero() })
		if rec := answerAsk(s, todo.ID, map[string]string{}); rec.Code != 200 {
			t.Fatalf("answer: %d %s", rec.Code, rec.Body.String())
		}
		setAsked(s, todo.ID, time.Now().Add(-directionwake.FallbackAfter-2*time.Minute))
		s.sweepWaitingDecisions(time.Now().Add(time.Hour))
		flushSuperviseDigest(t, context.Background(), s)
		if got := len(f.noticesTo("conv1")); got != 0 {
			t.Fatalf("answered decision told %d times", got)
		}
	})
	t.Run("private space digest redacts the held notice", func(t *testing.T) {
		s2, f2 := newQuietServiceOn(t, nil)
		spaceSupervised(s2, "space-alpha", "lead1")
		privateSpace(s2, "space-alpha")
		f2.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
			proto.Session{SessionID: "lead1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
		f2.judge = `{"verdict":"done","reason":"调研有结论了"}`
		raw, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{
			"title": "修登录崩溃", "prompt": "iPad 横屏登录崩溃", "machine": "box", "cwd": "/code/app", "readonly": true,
			"why": "仓库在 box 上", "done_when": []string{"PR 合并到 main"}, "expect_minutes": 30,
		}}})
		planAndStart(t, s2, "lead1", raw)
		waitFor(t, "the link", func() bool { return len(onlyTodo(s2).Agents) == 1 && s2.taskStarting.Load() == 0 })
		tokenSendDone(t, s2, "box")
		waitAgentTabNaming(t, s2)
		todo := onlyTodo(s2)
		review(t, s2, f2, todo)
		flushSuperviseDigest(t, context.Background(), s2)
		joined := strings.Join(f2.noticesTo("conv1"), "\n")
		for _, secret := range []string{"两种走法", "先灰度", "space-alpha"} {
			if strings.Contains(joined, secret) {
				t.Fatalf("private held notice leaks %q: %s", secret, joined)
			}
		}
	})
}
