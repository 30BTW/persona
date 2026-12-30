package cardbook

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// TestRapidParkedRemindersExhaustionAndSingleRelease exercises the parked-reminder state machine across
// randomized ladder lengths, reminder caps, tick intervals, card kinds, restart restorations, answers,
// supervisor climbs/transfers, and concurrent manual releases. It checks five invariants:
//  1. A rule work card is never reported exhausted before all askRemindMax reminders and their hold run out.
//  2. Ordinary parked cards (permissions, plans, non-work questions, private work cards, closeout work cards)
//     never escalate to the user.
//  3. ReleaseExhausted/ReleaseToUser atomically mark a card told so it is handed off to the user at most once,
//     even under concurrent manual ask_escalate calls.
//  4. Once answered/claimed or already escalated (including across restart restoration), a card never escalates again.
//  5. A stale Exhausted check can never steal a card after ClimbTask or Transfer moved it to a new supervisor.
func TestRapidParkedRemindersExhaustionAndSingleRelease(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		base := time.Unix(1_700_000_000, 0).UTC()
		ladderLen := rapid.IntRange(1, 3).Draw(t, "ladderLen")
		remindMax := rapid.IntRange(1, 4).Draw(t, "remindMax")
		holdMin := rapid.IntRange(1, 5).Draw(t, "holdMin")
		holdDur := time.Duration(holdMin) * time.Minute
		holds := NewHolds(holdDur, 24*time.Hour, remindMax)

		cardKind := rapid.SampledFrom([]string{
			"rule_wake", "rule_limit", "rule_model", "closeout_work", "private_work", "ord_question", "ord_permission", "ord_plan",
		}).Draw(t, "cardKind")
		isRuleUser := cardKind == "rule_wake" || cardKind == "rule_limit" || cardKind == "rule_model"

		ix := proto.Interaction{
			ID: "card_prop", MachineID: "mac", SessionID: "run",
			CreatedAt: base, ExpiresAt: base.Add(48 * time.Hour),
		}
		var hasWork bool
		var work proto.WorkState
		switch cardKind {
		case "rule_wake":
			ix.Kind, ix.ToolName = proto.IxQuestion, assistantwire.WorkCardTool
			ix.Questions = []proto.Question{{Header: i18n.T(i18n.En, "assistant-agents_work.header_wakes"), Question: "woken 6 times?"}}
			hasWork, work = true, proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, By: "rule"}
		case "rule_limit":
			ix.Kind, ix.ToolName = proto.IxQuestion, assistantwire.WorkCardTool
			ix.Questions = []proto.Question{{Header: i18n.T(i18n.ZhHans, "assistant-agents_work.header_limit"), Question: "limit hit"}}
			hasWork, work = true, proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, By: "rule"}
		case "rule_model":
			ix.Kind, ix.ToolName = proto.IxQuestion, assistantwire.WorkCardTool
			ix.Questions = []proto.Question{{Header: i18n.T(i18n.Ja, "assistant-agents_work.header_model"), Question: "400 invalid argument"}}
			hasWork, work = true, proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, By: "rule"}
		case "closeout_work":
			ix.Kind, ix.ToolName = proto.IxQuestion, assistantwire.WorkCardTool
			ix.Questions = []proto.Question{{Question: "waiting on owner"}}
			hasWork, work = true, proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, By: "rule", Closeout: &proto.Closeout{Status: proto.CloseoutBlocked, Unblock: "user"}}
		case "private_work":
			ix.Kind, ix.ToolName, ix.Private = proto.IxQuestion, assistantwire.WorkCardTool, true
			ix.Questions = []proto.Question{{Header: i18n.T(i18n.En, "assistant-agents_work.header_wakes"), Question: "private"}}
			hasWork, work = true, proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, By: "rule"}
		case "ord_question":
			ix.Kind, ix.ToolName = proto.IxQuestion, "AskUserQuestion"
			ix.Questions = []proto.Question{{Question: "Which branch?"}}
		case "ord_permission":
			ix.Kind, ix.ToolName = proto.IxPermission, "Bash"
		case "ord_plan":
			ix.Kind, ix.ToolName = proto.IxPlan, "ExitPlanMode"
		}

		rungs := make([]string, ladderLen)
		machines := make([]string, ladderLen)
		for i := range ladderLen {
			rungs[i] = string(rune('a' + i))
			machines[i] = "mac"
		}

		var b Book
		put(&b, ix)
		if rapid.Bool().Draw(t, "restored") {
			if _, ok := b.RouteRestored(ix, "todo_1", NewLadder("mac", machines, rungs), base); !ok {
				t.Fatal("RouteRestored failed")
			}
		} else {
			if got := b.RouteAsk(ix, "todo_1", NewLadder("mac", machines, rungs), base); got != RouteAttached {
				t.Fatalf("RouteAsk = %v", got)
			}
		}

		neverDead := func(string) bool { return false }
		notInternal := func(proto.Interaction) bool { return false }
		list := &sessionList{state: map[string]string{}}
		fp := func(proto.Interaction) string { return "fp_" + ix.ID }
		escRec := NewEscalation("todo_1", true, false, assistantwire.LevelP1, "", "")

		now := base
		remindersSinceHandoff := 0
		releases := 0
		claimed := false
		escalated := false
		var savedSnap = b.escalations.snapshotLocked(base)
		var staleChecks []OwnerCheck
		handoffSeq := 0
		currentRung := func() string {
			b.mu.Lock()
			defer b.mu.Unlock()
			if c := b.cards[ix.ID]; c != nil && c.route != nil {
				return c.route.At()
			}
			return ""
		}

		steps := rapid.IntRange(4, 16).Draw(t, "steps")
		for step := range steps {
			op := rapid.SampledFrom([]string{"tick", "tick", "tick", "tick", "manual_escalate", "answer", "concurrent_release", "climb_task", "transfer"}).Draw(t, "op")
			switch op {
			case "tick":
				dtSec := rapid.Int64Range(1, int64((2*holdDur)/time.Second)).Draw(t, "dtSec")
				now = now.Add(time.Duration(dtSec) * time.Second)
				due := b.AdvanceOverdue(now, holds, list, neverDead, "", notInternal)
				remindersSinceHandoff += len(due.Remind)
				for _, ex := range due.Exhausted {
					if ex.Ix.ID != ix.ID {
						t.Fatalf("unexpected exhausted id %q", ex.Ix.ID)
					}
					// Invariant 1: never exhausted before remindMax reminders have been sent.
					if remindersSinceHandoff < remindMax {
						t.Fatalf("step %d: exhausted after only %d/%d reminders", step, remindersSinceHandoff, remindMax)
					}
					// Invariant 4: never exhausted once claimed or already escalated.
					if claimed || escalated {
						t.Fatalf("step %d: claimed=%v escalated=%v card appeared in Exhausted", step, claimed, escalated)
					}
					// Invariant 2: non-work cards and private work cards never enter Exhausted.
					if ix.Private || ix.Kind != proto.IxQuestion || ix.ToolName != assistantwire.WorkCardTool {
						t.Fatalf("step %d: non-eligible card %s entered Exhausted", step, cardKind)
					}
					if !cardpolicy.RuleUserWorkCard(ex.Ix, hasWork, work) {
						continue
					}
					if !isRuleUser {
						t.Fatalf("step %d: non-rule card %s matched RuleUserWorkCard", step, cardKind)
					}
					// Invariant 5: interleave ClimbTask or Transfer before ReleaseExhausted and prove it cannot steal.
					interleave := rapid.SampledFrom([]string{"none", "none", "climb", "transfer", "race_manual"}).Draw(t, "interleave")
					switch interleave {
					case "climb":
						at := currentRung()
						handoffSeq++
						next := "up_" + string(rune('0'+handoffSeq%9))
						up, _ := b.ClimbTask(at, []string{ix.ID}, NewLadder("mac", []string{"mac"}, []string{next}), now.Add(time.Second))
						if len(up) == 1 {
							remindersSinceHandoff = 0
							staleChecks = append(staleChecks, ex)
							out := b.ReleaseExhausted([]OwnerCheck{ex}, escRec, fp, now.Add(2*time.Second))
							if len(out.Cards) != 0 {
								t.Fatalf("step %d: ReleaseExhausted stole card after ClimbTask to %s", step, next)
							}
							if _, ok := b.AnswersFrom(ix.ID, next, false); !ok {
								t.Fatalf("step %d: climbed card lost holder %s", step, next)
							}
							continue
						}
					case "transfer":
						handoffSeq++
						target := "sup_" + string(rune('0'+handoffSeq%9))
						tr := b.Transfer(target, now.Add(time.Second), func(todo, _ string, _ proto.Interaction) string { return todo })
						if len(tr.Moves) == 1 {
							remindersSinceHandoff = 0
							staleChecks = append(staleChecks, ex)
							out := b.ReleaseExhausted([]OwnerCheck{ex}, escRec, fp, now.Add(2*time.Second))
							if len(out.Cards) != 0 {
								t.Fatalf("step %d: ReleaseExhausted stole card after Transfer to %s", step, target)
							}
							if _, ok := b.AnswersFrom(ix.ID, target, false); !ok {
								t.Fatalf("step %d: transferred card lost holder %s", step, target)
							}
							continue
						}
					case "race_manual":
						var wg sync.WaitGroup
						results := make([]int, 2)
						wg.Add(2)
						go func() {
							defer wg.Done()
							out := b.ReleaseExhausted([]OwnerCheck{ex}, escRec, fp, now)
							results[0] = len(out.Cards)
						}()
						go func() {
							defer wg.Done()
							out := b.ReleaseToUser([]string{ix.ID}, &proto.Delegate{Reason: "manual"}, escRec, fp, now)
							results[1] = len(out.Cards)
						}()
						wg.Wait()
						if results[0]+results[1] != 1 {
							t.Fatalf("step %d: race ReleaseExhausted vs ReleaseToUser = %v, want sum 1", step, results)
						}
						releases++
						escalated = true
						savedSnap = b.escalations.snapshotLocked(now)
						continue
					}
					out := b.ReleaseExhausted([]OwnerCheck{ex}, escRec, fp, now)
					releases += len(out.Cards)
					if len(out.Cards) > 0 {
						escalated = true
						savedSnap = out.Save
					}
				}
			case "climb_task":
				if claimed || escalated {
					continue
				}
				if at := currentRung(); at != "" {
					handoffSeq++
					next := "climb_" + string(rune('0'+handoffSeq%9))
					if up, _ := b.ClimbTask(at, []string{ix.ID}, NewLadder("mac", []string{"mac"}, []string{next}), now); len(up) == 1 {
						remindersSinceHandoff = 0
					}
				}
			case "transfer":
				if claimed || escalated {
					continue
				}
				handoffSeq++
				target := "xfer_" + string(rune('0'+handoffSeq%9))
				if tr := b.Transfer(target, now, func(todo, _ string, _ proto.Interaction) string { return todo }); len(tr.Moves) == 1 {
					remindersSinceHandoff = 0
				}
			case "manual_escalate":
				out := b.ReleaseToUser([]string{ix.ID}, &proto.Delegate{Reason: "manual"}, escRec, fp, now)
				if claimed || escalated {
					if len(out.Cards) != 0 {
						t.Fatalf("step %d: ReleaseToUser re-released claimed=%v escalated=%v card", step, claimed, escalated)
					}
				} else {
					releases += len(out.Cards)
					if len(out.Cards) == 1 {
						escalated = true
						savedSnap = out.Save
					}
				}
			case "concurrent_release":
				if claimed || escalated {
					continue
				}
				var wg sync.WaitGroup
				results := make([]int, 2)
				for g := range 2 {
					wg.Add(1)
					go func(idx int) {
						defer wg.Done()
						out := b.ReleaseToUser([]string{ix.ID}, nil, escRec, fp, now)
						results[idx] = len(out.Cards)
					}(g)
				}
				wg.Wait()
				sum := results[0] + results[1]
				if sum != 1 {
					t.Fatalf("step %d: concurrent ReleaseToUser released %v (sum %d), want exactly 1", step, results, sum)
				}
				releases += sum
				escalated = true
				savedSnap = b.escalations.snapshotLocked(now)
			case "answer":
				if claimed {
					continue
				}
				var r proto.Resolution
				switch ix.Kind {
				case proto.IxQuestion:
					r = proto.Resolution{Answers: map[string]string{ix.Questions[0].Question: "ok"}}
				case proto.IxPermission:
					r = allow(true)
				case proto.IxPlan:
					yes := true
					r = proto.Resolution{Approve: &yes}
				}
				got := b.Answer(context.Background(), ix.ID, r, NewAnswerer("device", anyone), list, &nativeStore{})
				if got.Outcome() == AnswerTaken {
					claimed = true
				}
			}

			// Stale checks collected before a ClimbTask/Transfer can never steal the card on any later step.
			if len(staleChecks) > 0 {
				if out := b.ReleaseExhausted(staleChecks, escRec, fp, now); len(out.Cards) != 0 {
					t.Fatalf("step %d: stale exhausted check stole card later: %+v", step, out.Cards)
				}
			}
			// Invariant 3: a card is handed off to the user at most once across its entire lifecycle.
			if releases > 1 {
				t.Fatalf("step %d: card released %d times, want <= 1", step, releases)
			}
			// Invariant 2: without manual escalation, ordinary / closeout / private cards are never released.
			if !isRuleUser && !escalated && releases != 0 {
				t.Fatalf("step %d: ordinary parked card %s was released %d times", step, cardKind, releases)
			}
		}

		// After restart with restored escalations, an already-escalated card ID is recognized by EscalationOf.
		if escalated {
			var b2 Book
			b2.RestoreEscalations(savedSnap, now)
			if _, ok := b2.EscalationOf(ix.ID, "", now); !ok {
				t.Fatal("restored book lost escalated card ID")
			}
		}
		// If never claimed or manually escalated, push well past every hold + remindMax reminders to verify terminal behavior.
		if !claimed && !escalated {
			for range ladderLen + remindMax + handoffSeq + 4 {
				now = now.Add(2 * holdDur)
				due := b.AdvanceOverdue(now, holds, list, neverDead, "", notInternal)
				remindersSinceHandoff += len(due.Remind)
				for _, ex := range due.Exhausted {
					if cardpolicy.RuleUserWorkCard(ex.Ix, hasWork, work) {
						out := b.ReleaseExhausted([]OwnerCheck{ex}, escRec, fp, now)
						releases += len(out.Cards)
						if len(out.Cards) > 0 {
							escalated = true
						}
					}
				}
			}
			if isRuleUser && releases != 1 {
				t.Fatalf("rule card %s was released %d times after reminders ran out, want 1", cardKind, releases)
			}
			if !isRuleUser && releases != 0 {
				t.Fatalf("ordinary parked card %s was released %d times, want 0", cardKind, releases)
			}
		}
	})
}
