package agysubagent

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAttachBackgroundMetadataKeepsCompanionInventory(t *testing.T) {
	rows := []proto.BackgroundTask{{ID: "build"}, {ID: "preview"}}
	s := proto.Session{Background: rows}
	AttachBackgroundMetadata(&s, []proto.BackgroundTask{{ID: "preview", Daemon: true}, {ID: "rewound", Daemon: true}}, nil)
	if len(s.Background) != 2 || s.Background[0].Daemon || !s.Background[1].Daemon || rows[1].Daemon {
		t.Fatalf("joined rows %+v, cached rows %+v", s.Background, rows)
	}
}

func TestAttachBackgroundMetadataAttachesExpiresAt(t *testing.T) {
	localExp := time.Date(2026, 12, 30, 14, 0, 0, 0, time.UTC)
	companionExp := localExp.Add(time.Hour)
	rows := []proto.BackgroundTask{
		{ID: "timer-1", Kind: proto.BackgroundTaskKindMonitor},
		{ID: "timer-2", Kind: proto.BackgroundTaskKindMonitor, ExpiresAt: &companionExp},
	}
	s := proto.Session{Background: rows}
	AttachBackgroundMetadata(&s, []proto.BackgroundTask{
		{ID: "timer-1", Kind: proto.BackgroundTaskKindMonitor, ExpiresAt: &localExp},
		{ID: "timer-2", Kind: proto.BackgroundTaskKindMonitor, ExpiresAt: &localExp},
	}, nil)
	if s.Background[0].ExpiresAt == nil || !s.Background[0].ExpiresAt.Equal(localExp) {
		t.Fatalf("timer-1 ExpiresAt = %v, want %v", s.Background[0].ExpiresAt, localExp)
	}
	if rows[0].ExpiresAt != nil {
		t.Fatalf("AttachBackgroundMetadata mutated input slice: %v", rows[0].ExpiresAt)
	}
	if s.Background[1].ExpiresAt == nil || !s.Background[1].ExpiresAt.Equal(companionExp) {
		t.Fatalf("timer-2 companion ExpiresAt overwritten: %v, want %v", s.Background[1].ExpiresAt, companionExp)
	}
}

func TestAttachBackgroundMetadataAttachesCronDescription(t *testing.T) {
	rows := []proto.BackgroundTask{
		{ID: "cron-1", Kind: proto.BackgroundTaskKindMonitor, Description: "Timer: 60s"},
		{ID: "cron-2", Kind: proto.BackgroundTaskKindMonitor, Description: "Daily check"},
		{ID: "cron-3", Kind: proto.BackgroundTaskKindMonitor, Description: "Cron: 0 * * * * Existing"},
		{ID: "rewound-shell", Kind: proto.BackgroundTaskKindShell, Description: "Build"},
		{ID: "invalid-local-cron", Kind: proto.BackgroundTaskKindMonitor, Description: "Timer: 60s"},
	}
	s := proto.Session{Background: rows}
	AttachBackgroundMetadata(&s, []proto.BackgroundTask{
		{ID: "cron-1", Kind: proto.BackgroundTaskKindMonitor, Description: "Cron: 0 * * * *"},
		{ID: "cron-2", Kind: proto.BackgroundTaskKindMonitor, Description: "Cron: 0 * * * *"},
		{ID: "cron-3", Kind: proto.BackgroundTaskKindMonitor, Description: "Cron: @daily, Prompt: Local prompt"},
		{ID: "rewound-shell", Kind: proto.BackgroundTaskKindMonitor, Description: "Cron: 0 * * * *"},
		{ID: "invalid-local-cron", Kind: proto.BackgroundTaskKindMonitor, Description: "Cron: 65 * * * *"},
	}, nil)

	if s.Background[0].Description != "Cron: 0 * * * *" {
		t.Fatalf("cron-1 Description = %q, want %q", s.Background[0].Description, "Cron: 0 * * * *")
	}
	if s.Background[1].Description != "Cron: 0 * * * *, Prompt: Daily check" {
		t.Fatalf("cron-2 Description = %q, want %q", s.Background[1].Description, "Cron: 0 * * * *, Prompt: Daily check")
	}
	if s.Background[2].Description != "Cron: 0 * * * * Existing" {
		t.Fatalf("cron-3 existing Cron description overwritten: %q", s.Background[2].Description)
	}
	if s.Background[3].Description != "Build" {
		t.Fatalf("non-monitor row Description overwritten: %q", s.Background[3].Description)
	}
	if s.Background[4].Description != "Timer: 60s" {
		t.Fatalf("invalid local cron overwrote Description: %q", s.Background[4].Description)
	}
	if rows[0].Description != "Timer: 60s" {
		t.Fatalf("AttachBackgroundMetadata mutated input slice: %q", rows[0].Description)
	}
}

func TestAttachBackgroundMetadataKeepsCompanionPrompt(t *testing.T) {
	for _, tc := range []struct {
		name, companion, local, want string
	}{
		{"timer prompt", "Timer: 60s, Prompt: Daily check", "Cron: 0 * * * *", "Cron: 0 * * * *, Prompt: Daily check"},
		{"prefer companion over local prompt", "Daily check", "Cron: @daily, Prompt: Local prompt", "Cron: @daily, Prompt: Daily check"},
		{"use local prompt as fallback", "Timer: 60s", "Cron: @daily, Prompt: Local prompt", "Cron: @daily, Prompt: Local prompt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := []proto.BackgroundTask{{ID: "monitor", Kind: proto.BackgroundTaskKindMonitor, Description: tc.companion}}
			local := []proto.BackgroundTask{{ID: "monitor", Kind: proto.BackgroundTaskKindMonitor, Description: tc.local}}
			var s proto.Session
			s.SetBackgroundEnded(rows)
			AttachBackgroundMetadata(&s, nil, local)
			if got := s.BackgroundEnded()[0].Description; got != tc.want {
				t.Fatalf("companion Description = %q, want %q", got, tc.want)
			}
			if rows[0].Description != tc.companion {
				t.Fatalf("AttachBackgroundMetadata mutated input slice: %q", rows[0].Description)
			}
		})
	}
}

func TestAgyBackgroundHelpers(t *testing.T) {
	if got := AgyToolName(" default_api:manage_task "); got != "manage_task" {
		t.Fatalf("AgyToolName = %q, want manage_task", got)
	}
	if !AgyStepIsDone("DONE") || !AgyStepIsDone("CORTEX_STEP_STATUS_DONE") || AgyStepIsDone("CORTEX_STEP_STATUS_ERROR") {
		t.Fatal("AgyStepIsDone mismatch")
	}
	if !AgyLiveStatus("RUNNING") || !AgyLiveStatus("CORTEX_STEP_STATUS_RUNNING") || !AgyLiveStatus("CORTEX_STEP_STATUS_PENDING") || AgyLiveStatus("DONE") {
		t.Fatal("AgyLiveStatus mismatch")
	}
	for _, tc := range []struct {
		raw  string
		want proto.BackgroundTaskStatus
		ok   bool
	}{
		{"CORTEX_STEP_STATUS_DONE", proto.BackgroundTaskStatusCompleted, true},
		{"CORTEX_STEP_STATUS_ERROR", proto.BackgroundTaskStatusFailed, true},
		{"CORTEX_STEP_STATUS_CANCELED", proto.BackgroundTaskStatusKilled, true},
		{"CORTEX_STEP_STATUS_CANCELLED", proto.BackgroundTaskStatusKilled, true},
		{"CORTEX_STEP_STATUS_RUNNING", "", false},
	} {
		got, ok := AgyTerminalStatus(tc.raw)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("AgyTerminalStatus(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.ok)
		}
	}
	for _, tc := range []struct {
		raw, errText string
		want         proto.BackgroundTaskStatus
		ok           bool
	}{
		{"CORTEX_STEP_STATUS_DONE", "", proto.BackgroundTaskStatusCompleted, true},
		{"CORTEX_STEP_STATUS_DONE", "exit status 1", proto.BackgroundTaskStatusFailed, true},
		{"FINISHED", "boom", proto.BackgroundTaskStatusFailed, true},
		{"CORTEX_STEP_STATUS_CANCELED", "aborted", proto.BackgroundTaskStatusKilled, true},
		{"CORTEX_STEP_STATUS_RUNNING", "partial", "", false},
	} {
		got, ok := AgyStepTerminalStatus(tc.raw, tc.errText)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("AgyStepTerminalStatus(%q, %q) = (%q, %v), want (%q, %v)", tc.raw, tc.errText, got, ok, tc.want, tc.ok)
		}
	}
	if AgyPlannerFailed("", "") || AgyPlannerFailed("DONE", "") || AgyPlannerFailed("CORTEX_STEP_STATUS_DONE", "") || AgyPlannerFailed("CORTEX_STEP_STATUS_RUNNING", "") {
		t.Fatal("AgyPlannerFailed falsely flagged non-failed planner")
	}
	if !AgyPlannerFailed("DONE", "boom") || !AgyPlannerFailed("CORTEX_STEP_STATUS_ERROR", "") || !AgyPlannerFailed("CORTEX_STEP_STATUS_CANCELLED", "") {
		t.Fatal("AgyPlannerFailed missed failed planner")
	}
	if !AgyDoneErrorOutput("Error: denied") || !AgyDoneErrorOutput("Failed to kill subagent x") || AgyDoneErrorOutput("Successfully killed 1 subagent(s).") {
		t.Fatal("AgyDoneErrorOutput mismatch")
	}
}
