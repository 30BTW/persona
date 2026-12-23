package projection

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	todoview "github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestWrittenMapsTheV2Scalars(t *testing.T) {
	created := time.Date(2026, 12, 1, 9, 0, 0, 0, time.FixedZone("x", 5*3600))
	updated := created.Add(time.Hour)
	done := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	cancelledAt := time.Date(2026, 12, 2, 11, 0, 0, 0, time.UTC)
	due := time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC)
	seen := time.Date(2026, 12, 3, 8, 30, 0, 0, time.UTC)

	facts := &todoview.Facts{
		ID: "t1", Title: "Ship W2-S2", CreatedAt: created, UpdatedAt: updated,
		DoneAt: &done, SeenAt: &seen, CancelledAt: &cancelledAt,
		DueAt: &due, Priority: "high", Project: "roadmap", Quiet: true,
	}
	got := Written("mgr", facts, true, "n")
	if got.ID != "t1" || got.Manager != "mgr" || got.Title != "Ship W2-S2" || got.Notes != "n" {
		t.Fatalf("identity fields wrong: %+v", got)
	}
	if got.CreatedAt.Location().String() != "UTC" || !got.CreatedAt.Equal(created.UTC()) {
		t.Fatalf("created_at not normalized to UTC: %v", got.CreatedAt)
	}
	if !got.DoneAt.Equal(done) || !got.SeenAt.Equal(seen) {
		t.Fatalf("done/seen times wrong: %+v", got)
	}
	if !got.CancelledAt.Equal(cancelledAt) || !got.DueAt.Equal(due) {
		t.Fatalf("cancelled/due times wrong: %+v", got)
	}
	if got.Project != "roadmap" {
		t.Fatalf("project = %q", got.Project)
	}
	if got.Priority != assistantwire.CoreTaskPriorityHigh {
		t.Fatalf("priority = %q, want closed high", got.Priority)
	}
	if !got.Quiet {
		t.Fatal("quiet should map through")
	}
}

func TestWrittenPriorityUsesClosedSet(t *testing.T) {
	for raw, want := range map[string]assistantwire.CoreTaskPriority{
		"high":   assistantwire.CoreTaskPriorityHigh,
		"normal": assistantwire.CoreTaskPriorityNormal,
		"low":    assistantwire.CoreTaskPriorityLow,
		"":       "",
		"urgent": "", // outside the closed set is not forged into a known priority
	} {
		if got := Written("m", &todoview.Facts{Priority: raw}, false, ""); got.Priority != want {
			t.Fatalf("priorityOf(%q) via Written = %q, want %q", raw, got.Priority, want)
		}
	}
}

func TestWrittenCancellationNormalization(t *testing.T) {
	done := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	marker := done.Add(time.Hour)

	// A stored marker wins even when the row is flagged cancelled.
	marked := Written("m", &todoview.Facts{DoneAt: &done, CancelledAt: &marker}, true, "")
	if !marked.CancelledAt.Equal(marker) {
		t.Fatalf("stored cancelled_at must win, got %v", marked.CancelledAt)
	}
	// A legacy cancelled row with no own marker borrows done_at.
	legacy := Written("m", &todoview.Facts{DoneAt: &done}, true, "")
	if !legacy.CancelledAt.Equal(done) {
		t.Fatalf("legacy cancellation must borrow done_at, got %v", legacy.CancelledAt)
	}
	// An open task never borrows done_at as cancelled_at.
	open := Written("m", &todoview.Facts{DoneAt: &done}, false, "")
	if !open.CancelledAt.IsZero() {
		t.Fatalf("open task must omit cancelled_at, got %v", open.CancelledAt)
	}
}

func TestWrittenJSONOmitsEmptyV2ScalarsAndUsesKeys(t *testing.T) {
	raw, err := json.Marshal(Written("m", &todoview.Facts{ID: "t"}, false, ""))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"due_at"`, `"priority"`, `"project"`, `"cancelled_at"`} {
		if strings.Contains(string(raw), key) {
			t.Fatalf("zero receipt must omit %s: %s", key, raw)
		}
	}

	due := time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC)
	raw, err = json.Marshal(Written("m", &todoview.Facts{
		ID: "t", DueAt: &due, Priority: "low", Project: "p", DoneAt: &due,
	}, true, ""))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, want := range []string{`"due_at":"2026-12-20T18:00:00Z"`, `"priority":"low"`, `"project":"p"`, `"cancelled_at":"2026-12-20T18:00:00Z"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("receipt JSON %s missing %s", text, want)
		}
	}
}

func TestWrittenNormalizesDoneAtForFollowUpStartFailure(t *testing.T) {
	round1At := time.Date(2026, 12, 23, 15, 0, 0, 0, time.UTC)
	failedAt := round1At.Add(30 * time.Minute)
	closedAt := failedAt.Add(10 * time.Minute)
	priorAgent := todoview.Agent{MachineID: "box", SessionID: "worker-r1", LinkedAt: &round1At}
	finishedSession := proto.Session{
		MachineID: "box", SessionID: "worker-r1", State: proto.StateUnread, Status: proto.StatusIdle, UpdatedAt: round1At,
	}

	t.Run("open_follow_up_start_failure_omits_done_at", func(t *testing.T) {
		for _, mode := range []struct {
			name      string
			canonical *assistantwire.TodoDisplayState
		}{
			{name: "legacy", canonical: nil},
			{name: "canonical", canonical: &assistantwire.TodoDisplayState{Lifecycle: "open", ExecutionState: "start_failed", Section: "needs_you"}},
		} {
			t.Run(mode.name, func(t *testing.T) {
				got := Written("mgr", &todoview.Facts{
					ID: "t_followup", Title: "Retry review", CreatedAt: round1At, UpdatedAt: failedAt,
					DoneAt: &failedAt, StartError: "readonly_unsupported",
					Agents: []todoview.Agent{priorAgent}, Sessions: []proto.Session{finishedSession},
					Canonical: mode.canonical,
				}, false, "notes")
				if !got.DoneAt.IsZero() {
					t.Fatalf("Written.DoneAt = %v, want zero for open follow-up start failure", got.DoneAt)
				}
				raw, err := json.Marshal(got)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(raw), `"done_at"`) {
					t.Fatalf("open follow-up start failure receipt leaked done_at: %s", raw)
				}
			})
		}
	})

	t.Run("initial_failed_start_preserves_done_at", func(t *testing.T) {
		dismissedAt := round1At
		cases := []struct {
			name     string
			agents   []todoview.Agent
			sessions []proto.Session
		}{
			{name: "no_agents"},
			{name: "agent_start_error", agents: []todoview.Agent{{MachineID: "box", SessionID: "s1", StartError: "boom"}}},
			{name: "dismissed_agent", agents: []todoview.Agent{{MachineID: "box", SessionID: "s1", DismissedAt: &dismissedAt}}},
			{name: "session_start_error", agents: []todoview.Agent{{MachineID: "box", SessionID: "s1"}}, sessions: []proto.Session{{MachineID: "box", SessionID: "s1", StartError: "boom"}}},
			{name: "session_starting", agents: []todoview.Agent{{MachineID: "box", SessionID: "s1"}}, sessions: []proto.Session{{MachineID: "box", SessionID: "s1", Starting: true}}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got := Written("mgr", &todoview.Facts{
					ID: "t_initial", Title: "Never started", CreatedAt: round1At, UpdatedAt: failedAt,
					DoneAt: &failedAt, StartError: "readonly_unsupported",
					Agents: tc.agents, Sessions: tc.sessions,
				}, false, "")
				if !got.DoneAt.Equal(failedAt) {
					t.Fatalf("Written.DoneAt = %v, want %v", got.DoneAt, failedAt)
				}
			})
		}
	})

	t.Run("closed_and_cancelled_preserve_done_at", func(t *testing.T) {
		completed := Written("mgr", &todoview.Facts{
			ID: "t_done", Title: "Completed", CreatedAt: round1At, UpdatedAt: closedAt,
			DoneAt: &closedAt, Agents: []todoview.Agent{priorAgent}, Sessions: []proto.Session{finishedSession},
		}, false, "")
		if !completed.DoneAt.Equal(closedAt) || !completed.CancelledAt.IsZero() {
			t.Fatalf("completed receipt = %+v, want done_at=%v and zero cancelled_at", completed, closedAt)
		}

		cancelledAfterFollowUp := Written("mgr", &todoview.Facts{
			ID: "t_cancel", Title: "Cancelled after retry failure", CreatedAt: round1At, UpdatedAt: failedAt,
			DoneAt: &failedAt, StartError: "readonly_unsupported",
			Agents: []todoview.Agent{priorAgent}, Sessions: []proto.Session{finishedSession},
		}, true, "")
		if !cancelledAfterFollowUp.DoneAt.Equal(failedAt) || !cancelledAfterFollowUp.CancelledAt.Equal(failedAt) {
			t.Fatalf("cancelled receipt = %+v, want done_at and cancelled_at = %v", cancelledAfterFollowUp, failedAt)
		}
	})
}
