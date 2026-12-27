package projection

import (
	"testing"
	"time"

	todoview "github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestFoldDirectionAttention(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	manager := assistantwire.TaskManagerID("assistant")
	yes, no := true, false
	rp := func(ownerAction *bool, state assistantwire.RolePipelineEffectiveState) *assistantwire.RolePipelineSummary {
		return &assistantwire.RolePipelineSummary{
			State:               assistantwire.RolePipelineNeedsUser,
			EffectiveState:      state,
			OwnerActionRequired: ownerAction,
			UpdatedAt:           now.Add(-time.Minute),
		}
	}
	cases := []struct {
		name          string
		view          assistantwire.TodoSummary
		wait          *assistantwire.TodoWait
		rp            *assistantwire.RolePipelineSummary
		canonical     bool
		wantNeedsYou  bool
		wantCanonical bool
	}{
		{
			name:         "cardless pipeline action turns working into needs_you",
			view:         assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseWorking, Section: assistantwire.TodoListSectionWorking},
			rp:           rp(&yes, assistantwire.RolePipelineEffectiveStateNeedsUser),
			wantNeedsYou: true,
		},
		{
			name:          "pipeline without owner action keeps its task phase",
			view:          assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseWorking, Section: assistantwire.TodoListSectionWorking},
			rp:            rp(&no, assistantwire.RolePipelineEffectiveStateRunning),
			canonical:     true,
			wantCanonical: true,
		},
		{
			name:         "live needs_you view is already owned by the row",
			view:         assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionNeedsYou},
			rp:           rp(&yes, assistantwire.RolePipelineEffectiveStateNeedsUser),
			wantNeedsYou: false,
		},
		{
			name:         "projected wait reconciles the pipeline away",
			view:         assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseWaiting, Section: assistantwire.TodoListSectionWaiting},
			wait:         &assistantwire.TodoWait{Kind: assistantwire.TodoWaitKindExternalEvent, Reason: "waiting", Since: now},
			rp:           rp(&yes, assistantwire.RolePipelineEffectiveStateNeedsUser),
			wantNeedsYou: false,
		},
		{
			name:         "done task stays closed",
			view:         assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseDone, Section: assistantwire.TodoListSectionDone},
			rp:           rp(&yes, assistantwire.RolePipelineEffectiveStateNeedsUser),
			wantNeedsYou: false,
		},
		{
			name:          "canonical display state is reported without a pipeline",
			view:          assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseWorking, Section: assistantwire.TodoListSectionWorking},
			canonical:     true,
			wantCanonical: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			facts := []todoview.Facts{{ID: "todo_1", CreatedAt: now, UpdatedAt: now}}
			if tc.canonical {
				facts[0].Canonical = &assistantwire.TodoDisplayState{}
			}
			views := map[string]assistantwire.TodoSummary{"todo_1": tc.view}
			waits := map[string]*assistantwire.TodoWait{"todo_1": tc.wait}
			got := FoldDirectionAttention(manager, facts, func(int) *assistantwire.RolePipelineSummary { return tc.rp }, views, waits, now)
			attention, ok := got["todo_1"]
			if !ok {
				t.Fatalf("no attention for todo_1: %v", got)
			}
			if attention.Canonical() != tc.wantCanonical {
				t.Errorf("Canonical = %v, want %v", attention.Canonical(), tc.wantCanonical)
			}
			if attention.PipelineNeedsYou() != tc.wantNeedsYou {
				t.Errorf("PipelineNeedsYou = %v, want %v", attention.PipelineNeedsYou(), tc.wantNeedsYou)
			}
		})
	}
}
