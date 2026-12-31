package codexhome_test

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"pgregory.net/rapid"
)

func TestPaneTrackerNewPaneRolloutGuardQuickRestartAndAtomicPlan(t *testing.T) {
	var tracker codexhome.PaneTracker
	t0 := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

	prePane := host.Agent{
		Agent: "codex", PaneID: "orca:t1:p1", ForegroundPID: 1001,
		AgentSession: &host.AgentSession{Kind: "id", Value: "old-pre"},
	}
	// First scan at node startup: prePane gets zero appearedAt; idlePane has a stale binding.
	restarted, left := tracker.Observe(
		[]host.Agent{prePane},
		map[string]string{"orca:t1:p1": "old-pre", "orca:t2:p1": "stale-closed"},
		func(string) bool { return false },
		func(a host.Agent) (int, string, time.Time) { return a.ForegroundPID, "mark-1001", time.Time{} },
		nil,
		t0,
	)
	if len(restarted) != 0 || len(left) != 0 {
		t.Fatalf("first scan reported restart/left: %v %v", restarted, left)
	}
	if !tracker.AllowRolloutGuess("orca:t1:p1", "old-pre", t0.Add(-time.Hour)) {
		t.Fatal("pre-existing pane must allow older rollouts")
	}

	// Same confirmed PID + same startMark with transiently missing agent_session is NOT a restart.
	missingSessPane := host.Agent{Agent: "codex", PaneID: "orca:t1:p1", ForegroundPID: 1001}
	restarted, _ = tracker.Observe(
		[]host.Agent{missingSessPane},
		map[string]string{"orca:t1:p1": "old-pre", "orca:t2:p1": "stale-closed"},
		func(string) bool { return false },
		func(a host.Agent) (int, string, time.Time) { return a.ForegroundPID, "mark-1001", time.Time{} },
		nil,
		t0.Add(time.Second),
	)
	if len(restarted) != 0 {
		t.Fatalf("same PID/startMark with transiently missing agent_session falsely triggered restart: %v", restarted)
	}

	// Discarded PlanObserve must NOT mutate committed tracker state.
	tStale := t0.Add(2 * time.Second)
	_, staleRestarted, _ := tracker.PlanObserve(
		[]host.Agent{{Agent: "codex", PaneID: "orca:t1:p1", ForegroundPID: 9999}},
		map[string]string{"orca:t1:p1": "old-pre"},
		func(string) bool { return false },
		func(a host.Agent) (int, string, time.Time) { return a.ForegroundPID, "mark-9999", time.Time{} },
		nil,
		tStale,
	)
	if _, ok := staleRestarted["orca:t1:p1"]; !ok {
		t.Fatal("expected PlanObserve to detect restart in planned diff")
	}
	if !tracker.AppearedAt("orca:t1:p1").IsZero() {
		t.Fatal("uncommitted PlanObserve mutated PaneTracker state")
	}

	// Transient empty startMark on the same PID must preserve the last valid startMark,
	// so a later PID reuse with a different startMark still detects quick restart.
	tMarkMiss := t0.Add(3 * time.Second)
	restarted, _ = tracker.Observe(
		[]host.Agent{prePane},
		map[string]string{"orca:t1:p1": "old-pre", "orca:t2:p1": "stale-closed"},
		func(string) bool { return false },
		func(a host.Agent) (int, string, time.Time) { return a.ForegroundPID, "", time.Time{} }, // transient miss
		nil,
		tMarkMiss,
	)
	if len(restarted) != 0 {
		t.Fatalf("transient empty startMark falsely triggered restart: %v", restarted)
	}
	tMarkReused := t0.Add(4 * time.Second)
	restarted, _ = tracker.Observe(
		[]host.Agent{prePane},
		map[string]string{"orca:t1:p1": "old-pre", "orca:t2:p1": "stale-closed"},
		func(string) bool { return false },
		func(a host.Agent) (int, string, time.Time) { return a.ForegroundPID, "mark-reused", time.Time{} },
		nil,
		tMarkReused,
	)
	if replaced, ok := restarted["orca:t1:p1"]; !ok || replaced != "old-pre" {
		t.Fatalf("transient empty startMark wiped prior startMark or wrong replacedID: %v", restarted)
	}

	// Scan with a brand-new pane orca:t3:p1 (with real process start time tightening appearedAt)
	// and reopened orca:t2:p1.
	t1 := t0.Add(10 * time.Second)
	procStarted := t0.Add(8 * time.Second)
	newPane := host.Agent{Agent: "codex", PaneID: "orca:t3:p1", ForegroundPID: 2001}
	reopenedPane := host.Agent{Agent: "codex", PaneID: "orca:t2:p1", ForegroundPID: 2002}
	restarted, left = tracker.Observe(
		[]host.Agent{prePane, newPane, reopenedPane},
		map[string]string{"orca:t1:p1": "old-pre", "orca:t2:p1": "stale-closed"},
		func(string) bool { return false },
		func(a host.Agent) (int, string, time.Time) {
			if a.PaneID == "orca:t1:p1" {
				return a.ForegroundPID, "mark-reused", time.Time{}
			}
			if a.PaneID == "orca:t3:p1" {
				return a.ForegroundPID, "mark-new", procStarted
			}
			return a.ForegroundPID, "mark-new", time.Time{}
		},
		nil,
		t1,
	)
	if _, ok := restarted["orca:t2:p1"]; len(left) != 0 || !ok {
		t.Fatalf("unexpected restart/left: restarted=%v left=%v", restarted, left)
	}
	if _, ok := restarted["orca:t3:p1"]; ok {
		t.Fatalf("brand-new pane flagged as restart: %v", restarted)
	}
	// Rollout created between prior scan (tMarkReused=t0+4s) and real procStarted (t0+8s)
	// must be rejected because procStartTime tightened appearedAt.
	if tracker.AllowRolloutGuess("orca:t3:p1", "peer-before-start", t0.Add(6*time.Second)) {
		t.Fatal("new Codex pane allowed guessing peer rollout created before its process started")
	}
	if tracker.AllowRolloutGuess("orca:t3:p1", "unknown-ts", time.Time{}) {
		t.Fatal("new Codex pane allowed guessing rollout with unknown creation timestamp")
	}
	if tracker.AllowRolloutGuess("orca:t2:p1", "stale-closed", t1.Add(time.Second)) {
		t.Fatal("reopened pane allowed re-claiming its excluded previous session")
	}
	if !tracker.AllowRolloutGuess("orca:t3:p1", "fresh-thread", procStarted) {
		t.Fatal("new Codex pane rejected its own fresh rollout at procStarted")
	}

	// Atomic Commit stores both guessed rows and unknown-identity sessions, exposed atomically via Provenance(),
	// and preserves the replaced excludedID across subsequent scans of the restarted process generation.
	upd, _, _ := tracker.PlanObserve([]host.Agent{newPane, reopenedPane}, nil, nil, func(a host.Agent) (int, string, time.Time) {
		return a.ForegroundPID, "mark-new", time.Time{}
	}, nil, t1.Add(time.Second))
	if got := tracker.ExcludedIDFrom(upd, "orca:t2:p1"); got != "stale-closed" {
		t.Fatalf("ExcludedIDFrom on scan #2 after restart = %q, want stale-closed", got)
	}
	id, named, titled := codexhome.FilterExcludedIdentity("stale-closed", "stale-closed", "stale-closed", "stale-closed")
	if id != "" || named != "" || titled != "" {
		t.Fatalf("FilterExcludedIdentity failed to clear excluded ID: %q %q %q", id, named, titled)
	}
	tracker.Commit(upd, map[string]string{"orca:t3:p1": "fresh-thread"}, map[string]string{"w1:p9": "live-unknown"})
	if !tracker.IsGuessed("orca:t3:p1", "fresh-thread") || tracker.IsGuessed("orca:t3:p1", "other") {
		t.Fatal("IsGuessed returned unexpected result after Commit")
	}
	if got := tracker.UnknownIdentitySessions(); !slices.Equal(got, []string{"live-unknown"}) {
		t.Fatalf("UnknownIdentitySessions = %v, want [live-unknown]", got)
	}
	guessedSnap, unknownSnap := tracker.Provenance()
	if guessedSnap["orca:t3:p1"] != "fresh-thread" || unknownSnap["w1:p9"] != "live-unknown" {
		t.Fatalf("Provenance = (%v, %v)", guessedSnap, unknownSnap)
	}
}

func TestPaneTrackerRapidInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var tracker codexhome.PaneTracker
		now := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
		panes := []string{"w1:p1", "w1:p2", "orca:t1:p1"}

		// First scan initializes startup panes.
		startupPanes := map[string]bool{}
		var initAgents []host.Agent
		for _, p := range panes {
			if rapid.Bool().Draw(rt, "init_"+p) {
				startupPanes[p] = true
				initAgents = append(initAgents, host.Agent{Agent: "codex", PaneID: p, ForegroundPID: 100})
			}
		}
		upd, _, _ := tracker.PlanObserve(initAgents, nil, nil, func(a host.Agent) (int, string, time.Time) { return a.ForegroundPID, "start-100", time.Time{} }, nil, now)
		tracker.Commit(upd, nil, nil)
		for p := range startupPanes {
			if !tracker.AppearedAt(p).IsZero() {
				rt.Fatalf("startup pane %s got non-zero appearedAt", p)
			}
		}

		steps := rapid.IntRange(10, 40).Draw(rt, "steps")
		for range steps {
			now = now.Add(time.Duration(rapid.IntRange(1, 5).Draw(rt, "dt")) * time.Second)
			var agents []host.Agent
			marks := map[string]string{}
			for _, p := range panes {
				if rapid.Bool().Draw(rt, "present") {
					pid := rapid.IntRange(100, 102).Draw(rt, "pid")
					markChoices := []string{"", "m1", "m2"}
					marks[p] = markChoices[rapid.IntRange(0, 2).Draw(rt, "mark")]
					agents = append(agents, host.Agent{Agent: "codex", PaneID: p, ForegroundPID: pid})
				}
			}
			beforeApp := map[string]time.Time{}
			for _, p := range panes {
				beforeApp[p] = tracker.AppearedAt(p)
			}
			u, _, _ := tracker.PlanObserve(agents, nil, nil, func(a host.Agent) (int, string, time.Time) { return a.ForegroundPID, marks[a.PaneID], time.Time{} }, nil, now)
			commit := rapid.Bool().Draw(rt, "commit")
			if !commit {
				// Discarded plan MUST leave every tracked appearedAt unchanged.
				for _, p := range panes {
					if !tracker.AppearedAt(p).Equal(beforeApp[p]) {
						rt.Fatalf("uncommitted PlanObserve mutated appearedAt for %s", p)
					}
				}
				continue
			}
			tracker.Commit(u, nil, nil)
			for _, p := range panes {
				app := tracker.AppearedAt(p)
				if !app.IsZero() {
					if tracker.AllowRolloutGuess(p, "any", time.Time{}) {
						rt.Fatalf("post-startup pane %s allowed zero createdAt", p)
					}
					if tracker.AllowRolloutGuess(p, "any", app.Add(-time.Nanosecond)) {
						rt.Fatalf("post-startup pane %s allowed createdAt before appearedAt", p)
					}
				}
			}
		}
	})
}
