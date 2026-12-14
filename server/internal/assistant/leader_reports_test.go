//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// What the leaders report up (leader_reports.go, #3485): reached, decision and stuck, each told once from the ledger;
// a replay or a restart tells nothing again; stuck at most once per 24 hours. All ids are placeholders.

func TestLeaderReportsReachedAndDecisionOncePerReview(t *testing.T) {
	st := &memStore{}
	e := directionEnv(t, st)
	e.leaders("conv_lead_a")
	e.s.leaderReportsSync(context.Background(), time.Now(), false) // reports start now: earlier reviews are history

	a := e.leaderTask("Android sidebar groups", "conv_lead_a")
	b := e.leaderTask("Fix push after redeploy", "conv_lead_a")
	mainTask := e.leaderTask("A task of the main conversation", e.s.settings(context.Background()).Main)
	e.s.todos.mu.Lock()
	e.s.todos.todos[a].PRURL = "https://example.com/pull/7"
	e.s.todos.mu.Unlock()
	e.review(a, reviewAccepted, "")
	e.review(b, reviewNeedsUser, "Ship behind a flag, or wait for the SDK?")
	e.review(mainTask, reviewAccepted, "")

	got := e.reports(time.Now(), false)
	if len(got) != 2 {
		t.Fatalf("reports: %+v", got)
	}
	byTodo := map[string]assistantwire.LeaderReportEvent{got[0].Todo: got[0], got[1].Todo: got[1]}
	if r := byTodo[a]; r.Kind != "reached" || r.Leader != "conv_lead_a" || r.Link != "https://example.com/pull/7" ||
		!strings.Contains(r.Text, "Android sidebar groups") || !strings.HasPrefix(r.ID, "lrep_") || r.At.IsZero() {
		t.Fatalf("reached: %+v", r)
	}
	if r := byTodo[b]; r.Kind != "decision" || !strings.Contains(r.Text, "Ship behind a flag") || r.Link != "" {
		t.Fatalf("decision: %+v", r)
	}

	// Replayed: nothing again. A restart on the same store: nothing again.
	if got = e.reports(time.Now(), true); len(got) != 0 {
		t.Fatalf("replay: %+v", got)
	}
	e2 := directionEnv(t, st)
	e2.leaders("conv_lead_a")
	for _, id := range []string{a, b} { // the same ledger, as loaded again
		tt, _ := e.s.todoNow(id)
		e2.s.todos.mu.Lock()
		cp := tt
		e2.s.todos.todos[id] = &cp
		e2.s.todos.mu.Unlock()
	}
	e2.told()
	if got = e2.reports(time.Now(), false); len(got) != 0 {
		t.Fatalf("a restart told again: %+v", got)
	}

	// A new review is news: reworked, then accepted again.
	e.review(b, reviewRework, "")
	e.review(b, reviewAccepted, "")
	if got = e.reports(time.Now(), false); len(got) != 1 || got[0].Todo != b || got[0].Kind != "reached" {
		t.Fatalf("a new review: %+v", got)
	}
}

func TestLeaderReportsStuckOncePerDay(t *testing.T) {
	for _, space := range []bool{false, true} {
		t.Run(map[bool]string{false: "original", true: "USM04"}[space], func(t *testing.T) {
			e := directionEnv(t, &memStore{})
			if space {
				setSettings(t, e.s, func(v *Settings) { v.Main = "conv_main" })
				spaceSupervised(e.s, "space-alpha", "conv_lead_a")
				e.s.noteConversationSpaces(t.Context(), []db.ConversationSpace{{MachineID: e.s.settings(t.Context()).MachineID, SessionID: "conv_lead_a", Space: "space-alpha"}})
			} else {
				e.leaders("conv_lead_a")
			}
			e.f.setSessions("mac", proto.Session{MachineID: "mac", SessionID: "s-idle", State: proto.StateIdle},
				proto.Session{MachineID: "mac", SessionID: "s-run", State: proto.StateWorking})
			idle := e.leaderTask("Stopped unfinished", "conv_lead_a")
			running := e.leaderTask("Running for days", "conv_lead_a")
			offline := e.leaderTask("On a machine that does not answer", "conv_lead_a")
			e.s.todos.mu.Lock()
			e.s.todos.todos[idle].Agents = []TodoAgent{{MachineID: "mac", SessionID: "s-idle"}}
			e.s.todos.todos[running].Agents = []TodoAgent{{MachineID: "mac", SessionID: "s-run"}}
			e.s.todos.todos[offline].Agents = []TodoAgent{{MachineID: "gone", SessionID: "s-x"}}
			e.s.todos.mu.Unlock()
			start := time.Now()

			if got := e.reports(start.Add(119*time.Minute), true); len(got) != 0 {
				t.Fatalf("under two hours: %+v", got)
			}
			got := e.reports(start.Add(121*time.Minute), true)
			if len(got) != 1 || got[0].Todo != idle || got[0].Kind != "stuck" || !strings.Contains(got[0].Text, "Stopped unfinished") {
				t.Fatalf("stuck: %+v", got)
			}
			if space && got[0].SpaceSlug != "space-alpha" {
				t.Fatal(got)
			}
			if space {
				waitForLeaderStuck(t, e.s, idle, "[space:space-alpha]")
			}
			first := got[0].ID
			if got = e.reports(start.Add(3*time.Hour), true); len(got) != 0 {
				t.Fatalf("stuck again within the day: %+v", got)
			}
			// Only the loop reads stuck tasks (it asks the machines): a change's read does not.
			if got = e.reports(start.Add(60*time.Hour), false); len(got) != 0 {
				t.Fatalf("a change's read told stuck: %+v", got)
			}
			got = e.reports(start.Add(50*time.Hour), true)
			if len(got) != 1 || got[0].Todo != idle || got[0].ID == first {
				t.Fatalf("the next day: %+v", got)
			}
		})
	}
}

// A task waiting on the owner (its review needs them) for a day is stuck too, in those words; once its leader ended,
// nothing of its tasks is reported.
func TestLeaderReportsStuckWaitingAndEndedLeader(t *testing.T) {
	e := directionEnv(t, &memStore{})
	e.leaders("conv_lead_a")
	e.s.leaderReportsSync(context.Background(), time.Now(), false)
	a := e.leaderTask("Pick the release branch", "conv_lead_a")
	e.review(a, reviewNeedsUser, "")
	if got := e.reports(time.Now(), false); len(got) != 1 || got[0].Kind != "decision" {
		t.Fatalf("decision: %+v", got)
	}
	got := e.reports(time.Now().Add(25*time.Hour), true)
	if len(got) != 1 || got[0].Kind != "stuck" || !strings.Contains(got[0].Text, "在等你") {
		t.Fatalf("stuck waiting: %+v", got)
	}

	e.leaders()
	b := e.leaderTask("Another", "conv_lead_a")
	e.review(b, reviewAccepted, "")
	if got = e.reports(time.Now().Add(80*time.Hour), true); len(got) != 0 {
		t.Fatalf("an ended leader's tasks: %+v", got)
	}
}

func TestTaskStuckEstimateBoundaries(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name        string
		supervision *Supervision
		after       time.Duration
	}{
		{"no supervision", nil, 2 * time.Hour},
		{"no estimate", &Supervision{}, 2 * time.Hour},
		{"short estimate", &Supervision{ExpectMinutes: 30}, 2 * time.Hour},
		{"long estimate", &Supervision{ExpectMinutes: 180}, 270 * time.Minute},
		{"maximum estimate", &Supervision{ExpectMinutes: 1440}, 36 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := Todo{Supervision: tc.supervision, Agents: []TodoAgent{{SessionID: "worked"}}}
			tr := todoTriage{Section: triageOther, Last: now.Add(-tc.after)}
			if taskStuck(task, tr, true, now.Add(-time.Nanosecond)) {
				t.Fatal("stuck before threshold")
			}
			if !taskStuck(task, tr, true, now) {
				t.Fatal("not stuck at threshold")
			}
			if taskStuck(task, tr, false, now) {
				t.Fatal("offline task reported stuck")
			}
			task.DoneAt = &now
			if taskStuck(task, tr, true, now) {
				t.Fatal("completed task reported stuck")
			}
			task.DoneAt, task.Agents = nil, nil
			if taskStuck(task, tr, true, now) {
				t.Fatal("not-started task reported stuck")
			}
			tr.Section = triageWaiting
			if !taskStuck(task, tr, true, now) {
				t.Fatal("waiting task not stuck at threshold")
			}
		})
	}
	t.Run("sub-day reports", checkLeaderStuckSubDayWording)
}

// A short task can be stuck within its first day. The localized report must not turn
// that signal into a one-day age claim; the supervision and briefing have P1 goldens.
// Keep these cases under the existing estimate-boundary test: the shared runner partitions
// top-level names round-robin, so adding a new name would reassign unrelated tests.
func checkLeaderStuckSubDayWording(t *testing.T) {
	now := time.Now().UTC()
	task := Todo{Title: "Example task", Supervision: &Supervision{ExpectMinutes: 180},
		Agents: []TodoAgent{{SessionID: "worked"}}}
	last := now.Add(-270 * time.Minute)
	for _, section := range []string{triageWaiting, triageOther} {
		t.Run(section, func(t *testing.T) {
			if !taskStuck(task, todoTriage{Section: section, Last: last}, true, now) {
				t.Fatal("short task must be stuck at 270 minutes, before its first day")
			}
			for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
				t.Run(string(lang), func(t *testing.T) {
					report := leaderReportText(lang, assistantwire.LeaderStuck, task, "", section)
					for _, wrongAge := range []string{"over a day", "一天", "1 日以上"} {
						if strings.Contains(report, wrongAge) {
							t.Errorf("report claims a day for 270 minutes: %s", report)
						}
					}
					if !strings.Contains(report, task.Title) {
						t.Errorf("report lost the task title: %s", report)
					}
				})
			}
		})
	}
}
