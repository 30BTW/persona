package projection

import (
	"testing"
	"time"

	todoview "github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestSummaryProjectsFailedStartSuperseded(t *testing.T) {
	at := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		facts     todoview.Facts
		view      assistantwire.TodoSummary
		wantPhase assistantwire.CoreTaskPhase
		want      assistantwire.FailedStartSuperseded
	}{
		{
			name:      "no failed start",
			view:      assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseTodo},
			wantPhase: assistantwire.CoreTaskPhaseIdle,
			want:      assistantwire.FailedStartSupersededDefault,
		},
		{
			name:      "failed start still open",
			facts:     todoview.Facts{StartError: "agent did not start"},
			view:      assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseTodo},
			wantPhase: assistantwire.CoreTaskPhaseIdle,
			want:      assistantwire.FailedStartSupersededFalse,
		},
		{
			name:      "failed start superseded",
			facts:     todoview.Facts{StartError: "agent did not start", Superseded: true},
			view:      assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseDone, Reason: assistantwire.TodoReasonSuperseded},
			wantPhase: assistantwire.CoreTaskPhaseDone,
			want:      assistantwire.FailedStartSupersededTrue,
		},
		{
			name:      "cancelled failed start omits failed_start_superseded",
			facts:     todoview.Facts{StartError: "agent did not start", DoneAt: &at, CancelledAt: &at},
			view:      assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseDone, Reason: assistantwire.TodoReasonCanceled},
			wantPhase: assistantwire.CoreTaskPhaseCancelled,
			want:      assistantwire.FailedStartSupersededDefault,
		},
		{
			name: "completed task omits failed_start_superseded even with stale canonical start_failed",
			facts: todoview.Facts{
				DoneAt: &at, DoneBy: "review",
				Canonical: &assistantwire.TodoDisplayState{Lifecycle: "closed", ExecutionState: "start_failed"},
			},
			view:      assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseDone, Reason: assistantwire.TodoReasonCompleted},
			wantPhase: assistantwire.CoreTaskPhaseDone,
			want:      assistantwire.FailedStartSupersededDefault,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Summary("assistant", &tc.facts, tc.view, nil, false)
			if got.Phase != tc.wantPhase {
				t.Fatalf("phase = %q, want %q", got.Phase, tc.wantPhase)
			}
			if got.FailedStartSuperseded != tc.want {
				t.Fatalf("failed_start_superseded = %v, want %v", got.FailedStartSuperseded, tc.want)
			}
		})
	}
}
