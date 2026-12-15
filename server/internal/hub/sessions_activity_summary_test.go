package hub

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestRuntimeSummaryBackgroundProgress(t *testing.T) {
	at := time.Date(2026, 11, 10, 8, 0, 0, 0, time.UTC)
	s := proto.Session{MachineID: "fixture-device", SessionID: "worker", State: "working", BackgroundWorking: true,
		Background: []proto.BackgroundTask{{ID: "command", Kind: "shell", Command: "private command"}, {ID: "monitor", Kind: "monitor"}, {ID: "flow", Kind: "workflow"}, {ID: "sub", Kind: "agent"}, {ID: "service", Kind: "shell", Daemon: true}},
		Subagents:  []proto.Subagent{{Running: true}},
		Workflows: []proto.Workflow{{TaskID: "ended", Status: "completed"}, {TaskID: "flow", Running: true, Status: "running", Name: strings.Repeat("n", 300), Phase: "Adversarial review", Phases: []string{"Review", "Adversarial review"}, PhaseIndex: 2,
			AgentsStarted: 6, AgentsDone: 5, AgentsRunning: 1, StartedAt: at, Agents: []proto.WorkflowAgent{{ID: "private-agent"}}, Error: "private error"}},
	}
	s.SetBackgroundEnded([]proto.BackgroundTask{{ID: "ended", Kind: "shell", Command: "private ended command"}})
	got := runtimeSummary(s)
	if len(got.BackgroundEnded()) != 0 || len(s.BackgroundEnded()) != 1 || len(s.Background) != 5 || !s.Background[4].Daemon {
		t.Fatalf("summary retained outcomes or mutated details: got %+v source %+v", got.BackgroundEnded(), s.Background)
	}
	if got.BackgroundTasksCount != 2 || got.RunningSubagents != 1 || got.RunningWorkflows != 1 || got.BackgroundCount != 4 || agentStateOf(&s).background != 4 || !got.Waiting {
		t.Fatalf("wrong independent counts: %+v", got)
	}
	flow := got.WorkflowProgress
	if flow == nil || flow.TaskID != "flow" || flow.Phase != "Adversarial review" || flow.AgentsDone != 5 || flow.AgentsStarted != 6 || flow.PhaseCount != 2 || len(flow.Name) != 256 {
		t.Fatalf("missing compact progress: %+v", flow)
	}
	b, err := json.Marshal(&got)
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	for _, want := range []string{`"background_tasks_count":2`, `"workflow_progress":`, `"agents_done":5`, `"phase":"Adversarial review"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %s: %s", want, text)
		}
	}
	for _, private := range []string{"private command", "private ended command", "private-agent", "private error", `"agents":`, `"phases":`, `"background":`, `"background_ended":`, `"subagents":`, `"workflows":`} {
		if strings.Contains(text, private) {
			t.Fatalf("summary includes detail %s: %s", private, text)
		}
	}
	ended := runtimeSummary(proto.Session{Background: s.Background[4:]}) // Only the service remains.
	b, _ = json.Marshal(ended)
	if ended.Waiting || ended.BackgroundCount != 0 || ended.BackgroundTasksCount != 0 ||
		ended.WorkflowProgress != nil || strings.Contains(string(b), `"workflow_progress"`) || !strings.Contains(string(b), `"background_tasks_count":0`) {
		t.Fatalf("finished work did not clear: %s", b)
	}
}

func TestRuntimeSummaryLegacyBackgroundKinds(t *testing.T) {
	got := runtimeSummary(proto.Session{Background: []proto.BackgroundTask{{ID: "flow", Kind: "workflow"}, {ID: "sub", Kind: "agent"}, {ID: "shell", Kind: "shell"}}})
	if got.BackgroundTasksCount != 1 || got.RunningWorkflows != 1 || got.RunningSubagents != 1 || got.WorkflowProgress != nil {
		t.Fatalf("legacy work kinds lost: %+v", got)
	}
}

// An assistant conversation's model pick stays on its summary row: Android swaps its Persona chats for the list's rows
// whole, and Apple keeps only the fields it copies back (#5033).
func TestRuntimeSummaryKeepsTheModelPick(t *testing.T) {
	got := runtimeSummary(proto.Session{SessionID: "chat", Assistant: true, ModelPick: &proto.ModelPick{Launcher: "cx", Model: "gpt-5"}})
	b, err := json.Marshal(&got)
	if err != nil || !strings.Contains(string(b), `"model_pick":{"launcher":"cx","model":"gpt-5"}`) {
		t.Fatalf("%s %v", b, err)
	}
}

func TestRuntimeSummaryKeepsEffortChange(t *testing.T) {
	row := runtimeSummary(proto.Session{Effort: "low", PendingEffort: new("high"), EffortChangeFailed: true})
	if row.Effort != "low" || row.PendingEffort == nil || *row.PendingEffort != "high" || !row.EffortChangeFailed {
		t.Fatalf("effort status lost: %+v", row)
	}
}

// A Just finished row stays one on its summary row (#9751): the apps' lists are mostly summary rows, and the web drops
// what a summary row leaves out of work.
func TestRuntimeSummaryKeepsJustFinished(t *testing.T) {
	got := runtimeSummary(proto.Session{SessionID: "done", State: proto.StateIdle,
		Work: &proto.WorkState{Phase: proto.WorkDone, Line: "Merged", JustFinished: true}})
	b, err := json.Marshal(&got)
	if err != nil || !strings.Contains(string(b), `"just_finished":true`) {
		t.Fatalf("%s %v", b, err)
	}
}

func TestRuntimeSummaryKeepsUnseenResultWithCards(t *testing.T) {
	row := runtimeSummary(proto.Session{Status: proto.StatusDone, State: proto.StateNeedsYou, PendingInteractions: 2, UnseenResult: true})
	data, err := json.Marshal(&row)
	if err != nil || !strings.Contains(string(data), `"unseen_result":true`) || row.PendingInteractions != 2 || row.State != proto.StateNeedsYou {
		t.Fatalf("summary: %s (%v)", data, err)
	}
}

// Web uses the same conversation identity in the sidebar summary and in the full chat.
func TestRuntimeSummaryAgyConversationID(t *testing.T) {
	const conversation = "agy-aaaaaaaa-0000-4000-8000-000000000001"
	pane := proto.Session{Agent: "agy", SessionID: "agy-w6g-p6", PaneID: "w6g:p6"}
	pane.SetAliases([]string{conversation, "agy-w1-p1"})
	for _, row := range []any{pane, runtimeSummary(pane)} {
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		var got proto.Session
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got.SessionID != pane.SessionID || got.ConversationID() != conversation || !proto.SessionNamesID(got, "agy-w1-p1") || got.SourceThreadID != "" {
			t.Fatalf("lost AGY routing or conversation identity in %T: %s", row, raw)
		}
	}
}
