package projection

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// TestRapidCanonicalRunningAgentFallbackInvariant verifies the projection invariant for open
// canonical running rows across arbitrary combinations of active/released/errored/dismissed agent
// histories, supervision, StartInFlight, wait gates (RepoGate, active blockers, ledger wait), and
// ExternalRun status:
//   - When every linked local agent has been dismissed/released/errored (with at least one historical
//     agent) and StartInFlight is false and ExternalRun is nil, the row never projects as working and
//     never increments InProgress unless lifted to waiting by an explicit gate/blocker/wait.
//   - When StartInFlight is true (without a live local run), the row stays working/starting.
//   - When any active local agent has a working session, the row stays working.
//   - When ExternalRun is bound on a dismissed/released legacy running row, projection follows the
//     external run's own status (running -> working, waiting -> needs_you, done -> ready/just_finished,
//     failed/cancelled -> todo or waiting if gated).
func TestRapidCanonicalRunningAgentFallbackInvariant(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	at := now.Add(-2 * time.Hour)
	releasedAt := at.Add(time.Minute)

	rapid.Check(t, func(rt *rapid.T) {
		nActive := rapid.IntRange(0, 2).Draw(rt, "n_active")
		nReleased := rapid.IntRange(0, 2).Draw(rt, "n_released")
		nErrored := rapid.IntRange(0, 1).Draw(rt, "n_errored")
		hasDismissed := rapid.Bool().Draw(rt, "has_dismissed")
		supervised := rapid.Bool().Draw(rt, "supervised")
		startInFlight := rapid.Bool().Draw(rt, "start_in_flight")
		waitKind := rapid.SampledFrom([]string{"none", "repo_gate", "active_blocker", "ledger_wait"}).Draw(rt, "wait_kind")
		extKind := rapid.SampledFrom([]string{"none", "running", "waiting", "done", "failed", "cancelled"}).Draw(rt, "ext_kind")

		f := Facts{
			ID:                 "todo_rapid_proj",
			Title:              "Rapid projection task",
			CreatedAt:          at.Add(-time.Hour),
			UpdatedAt:          at,
			Canonical:          &assistantwire.TodoDisplayState{Section: "working", Lifecycle: "open", ExecutionState: "running"},
			HasDismissedAgents: hasDismissed,
			StartInFlight:      startInFlight,
		}
		if supervised {
			f.Supervision = &Supervision{Supervisor: "conv_main", State: "working"}
		}
		for i := range nActive {
			sid := "s-act-" + string(rune('a'+i))
			f.Agents = append(f.Agents, Agent{MachineID: "box", SessionID: sid, Title: "Active", LinkedAt: &at})
			f.Sessions = append(f.Sessions, proto.Session{
				MachineID: "box", SessionID: sid, Title: "Active",
				Status: proto.StatusWorking, State: proto.StateWorking, StateSince: at, UpdatedAt: at,
			})
		}
		for i := range nReleased {
			sid := "s-rel-" + string(rune('a'+i))
			f.Agents = append(f.Agents, Agent{MachineID: "box", SessionID: sid, Title: "Released", LinkedAt: &at, ReleasedAt: &releasedAt})
			f.Sessions = append(f.Sessions, proto.Session{
				MachineID: "box", SessionID: sid, Title: "Released",
				Status: proto.StatusWorking, State: proto.StateWorking, StateSince: at, UpdatedAt: at,
			})
		}
		for i := range nErrored {
			sid := "s-err-" + string(rune('a'+i))
			f.Agents = append(f.Agents, Agent{MachineID: "box", SessionID: sid, Title: "Errored", LinkedAt: &at, StartError: "offline"})
		}
		switch waitKind {
		case "repo_gate":
			f.RepoGate = RepoGateWait("project", "https://github.com/example/project/pull/1", "")
		case "active_blocker":
			f.ActiveBlockers = []assistantwire.TodoActiveBlocker{{
				ID: "blk_1", Kind: "todo_done", TargetRef: "todo_other",
				State: assistantwire.TodoBlockerStateActive, TargetTitle: "Prerequisite", TargetStatus: assistantwire.TodoBlockerTargetStatusOpen,
			}}
		case "ledger_wait":
			f.WaitingKind = "external"
			f.WaitingOn = "deploy window"
		}
		if extKind != "none" {
			f.ExternalRun = &assistantwire.TodoExternalRun{
				Source:    "workflow",
				RunID:     "ext-1",
				Status:    assistantwire.TodoExternalRunStatus(extKind),
				UpdatedAt: at,
			}
		}

		v := View(f, now)
		counts := Counts([]Facts{f}, []assistantwire.TodoSummary{v})
		hadAnyAgent := nActive > 0 || nReleased > 0 || nErrored > 0 || hasDismissed
		noActiveLinks := hadAnyAgent && nActive == 0

		switch {
		case nActive > 0:
			if v.Section != assistantwire.TodoListSectionWorking || counts.InProgress != 1 {
				rt.Fatalf("active local agent must stay working: view=%+v counts=%+v", v, counts)
			}
		case startInFlight:
			if v.Section != assistantwire.TodoListSectionWorking {
				rt.Fatalf("StartInFlight without active link must stay working: view=%+v", v)
			}
			if extKind != "running" && extKind != "waiting" && v.Reason != assistantwire.TodoReasonStarting {
				rt.Fatalf("StartInFlight without active external run must project working/starting: view=%+v", v)
			}
		case !hadAnyAgent:
			// Agentless canonical running row (todo_no_agent) stays working.
			if v.Section != assistantwire.TodoListSectionWorking {
				rt.Fatalf("agentless canonical running row must remain working: view=%+v", v)
			}
		case noActiveLinks && extKind == "none":
			if waitKind != "none" {
				if v.Phase != assistantwire.TodoPhaseWaiting || v.Section != assistantwire.TodoListSectionWaiting {
					rt.Fatalf("unlinked running with %s must lift to waiting: view=%+v", waitKind, v)
				}
			} else {
				if v.Phase != assistantwire.TodoPhaseTodo || v.Section != assistantwire.TodoListSectionTodo || v.Reason != assistantwire.TodoReasonRest || counts.InProgress != 0 {
					rt.Fatalf("unlinked running without waits must settle to todo/rest with InProgress=0: view=%+v counts=%+v", v, counts)
				}
			}
		case noActiveLinks && extKind == "running":
			if v.Phase != assistantwire.TodoPhaseWorking {
				rt.Fatalf("external running must project working: view=%+v", v)
			}
		case noActiveLinks && extKind == "waiting":
			if v.Phase != assistantwire.TodoPhaseNeedsYou {
				rt.Fatalf("external waiting must project needs_you: view=%+v", v)
			}
		case noActiveLinks && extKind == "done":
			if v.Phase != assistantwire.TodoPhaseReady || v.Section != assistantwire.TodoListSectionJustFinished {
				rt.Fatalf("external done must project ready/just_finished: view=%+v", v)
			}
		case noActiveLinks && (extKind == "failed" || extKind == "cancelled"):
			if waitKind != "none" {
				if v.Phase != assistantwire.TodoPhaseWaiting {
					rt.Fatalf("external %s with %s must lift to waiting: view=%+v", extKind, waitKind, v)
				}
			} else if v.Phase != assistantwire.TodoPhaseTodo || counts.InProgress != 0 {
				rt.Fatalf("external %s without waits must project todo with InProgress=0: view=%+v counts=%+v", extKind, v, counts)
			}
		}
	})
}
