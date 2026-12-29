package proto

import "testing"

func TestBlocksPlannedSwitch(t *testing.T) {
	for _, tc := range []struct {
		status, state string
		restartGone   bool
		busy          bool
	}{
		{StatusIdle, "", false, false}, {StatusDone, StateUnread, false, false}, {StatusOffline, StateOffline, false, false},
		{StatusUnknown, StateIdle, false, true}, {StatusIdle, StateUnknown, false, true}, {StatusDone, StateWorking, false, true},
		{StatusWorking, StateIdle, false, true}, {StatusBlocked, "", false, true}, {"", "", false, true}, {"future", "", false, true},
		{StatusIdle, "future", false, true}, {StatusInterrupted, StateOffline, false, false},
		{StatusInterrupted, "", false, true}, {StatusInterrupted, StateIdle, false, true}, {StatusInterrupted, StateUnread, false, true},
		{StatusInterrupted, StateUnknown, false, true}, {StatusInterrupted, StateNeedsYou, false, true},
		// Explicit node proof that a restart-interrupted agent is gone settles both raw ("") and manager-projected (unknown) rows.
		{StatusInterrupted, "", true, false},
		{StatusInterrupted, StateUnknown, true, false},
		{StatusInterrupted, StateOffline, true, false},
		{StatusInterrupted, StateIdle, true, false},
		{StatusInterrupted, StateUnread, true, false},
		{StatusInterrupted, StateWorking, true, true},
		{StatusInterrupted, StateNeedsYou, true, true},
		{StatusInterrupted, "future", true, true},
		// RestartGone has no effect on non-interrupted statuses.
		{StatusWorking, StateIdle, true, true},
		{StatusBlocked, "", true, true},
		{StatusUnknown, StateUnknown, true, true},
		{StatusIdle, StateUnknown, true, true},
		{"", "", true, true},
		{"future", "", true, true},
	} {
		s := Session{SessionID: "s", Status: tc.status, State: tc.state}
		s.SetRestartGone(tc.restartGone)
		wantSettled := tc.status == StatusInterrupted && (tc.state == StateOffline || tc.restartGone)
		if InterruptedSettled(s) != wantSettled {
			t.Errorf("InterruptedSettled(status=%q state=%q restartGone=%t) = %t, want %t",
				tc.status, tc.state, tc.restartGone, InterruptedSettled(s), wantSettled)
		}
		if BlocksPlannedSwitch(s) != tc.busy {
			t.Errorf("BlocksPlannedSwitch(status=%q state=%q restartGone=%t) = %t, want %t",
				tc.status, tc.state, tc.restartGone, BlocksPlannedSwitch(s), tc.busy)
		}
	}
	for _, s := range []Session{{Starting: true}, {Queued: []string{"pending"}}, {PendingInteractions: 1},
		{BackgroundWorking: true}, {BackgroundWaiting: true},
		{Compaction: &Compaction{State: CompactionRunning}},
		{Workflows: []Workflow{{Running: true, Status: WorkflowCompleted}}}, {Workflows: []Workflow{{Status: WorkflowRunning}}},
		{Workflows: []Workflow{{Status: WorkflowCompleted, AgentsRunning: 1}}}, {Workflows: []Workflow{{Status: "future"}}},
		{Subagents: []Subagent{{Running: true}}}, {Background: []BackgroundTask{{ID: "task"}}}} {
		s.SessionID = "s"
		s.Status, s.State = StatusInterrupted, StateOffline
		if !BlocksPlannedSwitch(s) {
			t.Fatal("stopped projection hid active work")
		}
		s.State = ""
		s.SetRestartGone(true)
		if !BlocksPlannedSwitch(s) {
			t.Fatal("restart_gone hid active work on raw row")
		}
		s.State = StateUnknown
		if !BlocksPlannedSwitch(s) {
			t.Fatal("restart_gone hid active work on manager-projected row")
		}
		s.SetRestartGone(false)
		s.Status, s.State = StatusIdle, ""
		if !BlocksPlannedSwitch(s) {
			t.Fatal("secondary activity invisible")
		}
	}
}

func TestPlannedSwitchRequiresWorkflowToEnd(t *testing.T) {
	for _, tc := range []struct {
		flow  Workflow
		block bool
	}{
		{Workflow{Status: WorkflowCompleted, Agents: []WorkflowAgent{{Status: WorkflowAgentDone}}}, false},
		{Workflow{Status: WorkflowKilled}, false},
		{Workflow{Status: WorkflowFailed}, false},
		{Workflow{Status: WorkflowStalled}, true},
		{Workflow{Status: WorkflowFailed, PhaseStats: []WorkflowPhaseStats{{Running: 1}}}, true},
		{Workflow{Status: WorkflowCompleted, Agents: []WorkflowAgent{{Status: WorkflowAgentRunning}}}, true},
		{Workflow{Status: WorkflowCompleted, Agents: []WorkflowAgent{{Status: WorkflowAgentDone, Running: true}}}, true},
		{Workflow{Status: WorkflowCompleted, Agents: []WorkflowAgent{{Status: "future"}}}, true},
	} {
		if BlocksPlannedSwitch(Session{SessionID: "s", Status: StatusInterrupted, State: StateOffline, Workflows: []Workflow{tc.flow}}) != tc.block {
			t.Errorf("workflow %+v, want block=%t", tc.flow, tc.block)
		}
	}
}

func TestPlannedSwitchRequiresKnownCompactionResult(t *testing.T) {
	for _, state := range []string{"", "future", CompactionRunning, CompactionDone, CompactionFailed} {
		s := Session{SessionID: "s", Status: StatusInterrupted, State: StateOffline, Compaction: &Compaction{State: state}}
		if BlocksPlannedSwitch(s) != (state != CompactionDone && state != CompactionFailed) {
			t.Errorf("compaction %q", state)
		}
	}
}
