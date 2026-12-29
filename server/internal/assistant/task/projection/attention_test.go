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

func TestFoldDirectionAttentionDecisionFreshnessAndBoundaries(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	manager := assistantwire.TaskManagerID("assistant")
	expires := now.Add(2 * time.Hour)
	asked := now.Add(-time.Hour)
	aged := now.Add(-8 * 24 * time.Hour)

	ownerDecides := assistantwire.TodoSummary{
		Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionNeedsYou, Reason: assistantwire.TodoReasonOwnerDecides,
		Asks: []assistantwire.OwnerAsk{{ID: "todo:decision@1", Kind: assistantwire.OwnerAskKindDecision, Home: assistantwire.OwnerAskHomeTodo}},
	}
	agentAsks := assistantwire.TodoSummary{
		Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionNeedsYou, Reason: assistantwire.TodoReasonAgentAsks,
		Asks: []assistantwire.OwnerAsk{{ID: "run:box/s1@1", Kind: assistantwire.OwnerAskKindQuestion, Home: assistantwire.OwnerAskHomeRun}},
	}
	canWait := assistantwire.TodoSummary{
		Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionNeedsYou, Reason: assistantwire.TodoReasonCanWait, CanWait: true,
	}

	facts := []todoview.Facts{
		{ID: "current", CreatedAt: asked, UpdatedAt: asked, LifecycleState: assistantwire.OverviewLifecycleActive, ExpiresAt: expires,
			Freshness: assistantwire.TodoFreshnessCurrent, Ask: &todoview.Ask{AskedAt: asked, Outcome: "decide"}},
		{ID: "recheck", CreatedAt: aged, UpdatedAt: aged, Freshness: assistantwire.TodoFreshnessRecheck,
			Ask: &todoview.Ask{AskedAt: aged, Outcome: "decide"}},
		{ID: "recheck-delivery", CreatedAt: aged, UpdatedAt: aged, Freshness: assistantwire.TodoFreshnessRecheck,
			Ask: &todoview.Ask{AskedAt: aged, Outcome: "decide"}, Delivery: &todoview.Delivery{Owner: true}},
		{ID: "recheck-live-ask", CreatedAt: aged, UpdatedAt: aged, Freshness: assistantwire.TodoFreshnessRecheck,
			Ask: &todoview.Ask{AskedAt: aged, Outcome: "decide"}},
		{ID: "can-wait-delivery", CreatedAt: asked, UpdatedAt: asked,
			Ask: &todoview.Ask{AskedAt: asked, Outcome: "decide", ForBriefing: true}, Delivery: &todoview.Delivery{Owner: true}},
		{ID: "quiet-recheck", CreatedAt: aged, UpdatedAt: aged, Quiet: true, Freshness: assistantwire.TodoFreshnessRecheck,
			Ask: &todoview.Ask{AskedAt: aged, Outcome: "decide"}},
	}
	views := map[string]assistantwire.TodoSummary{
		"current":           ownerDecides,
		"recheck":           ownerDecides,
		"recheck-delivery":  ownerDecides,
		"recheck-live-ask":  agentAsks,
		"can-wait-delivery": canWait,
		"quiet-recheck":     ownerDecides,
	}
	got := FoldDirectionAttention(manager, facts, func(int) *assistantwire.RolePipelineSummary { return nil }, views, nil, now)

	if a := got["current"]; !a.NeedsAttention() || a.RecheckHidden() || !a.FreshnessNext().Equal(expires) {
		t.Fatalf("current = (needs=%v recheckHidden=%v next=%v), want (true, false, %v)", a.NeedsAttention(), a.RecheckHidden(), a.FreshnessNext(), expires)
	}
	if a := got["recheck"]; a.NeedsAttention() || !a.RecheckHidden() {
		t.Fatalf("recheck = (needs=%v recheckHidden=%v), want (false, true)", a.NeedsAttention(), a.RecheckHidden())
	}
	if a := got["recheck-delivery"]; !a.NeedsAttention() || a.RecheckHidden() {
		t.Fatalf("recheck-delivery = (needs=%v recheckHidden=%v), want (true, false)", a.NeedsAttention(), a.RecheckHidden())
	}
	if a := got["recheck-live-ask"]; !a.NeedsAttention() || a.RecheckHidden() {
		t.Fatalf("recheck-live-ask = (needs=%v recheckHidden=%v), want (true, false)", a.NeedsAttention(), a.RecheckHidden())
	}
	if a := got["can-wait-delivery"]; !a.NeedsAttention() || a.RecheckHidden() {
		t.Fatalf("can-wait-delivery = (needs=%v recheckHidden=%v), want (true, false)", a.NeedsAttention(), a.RecheckHidden())
	}
	if a := got["quiet-recheck"]; a.NeedsAttention() || a.RecheckHidden() {
		t.Fatalf("quiet-recheck = (needs=%v recheckHidden=%v), want (false, false)", a.NeedsAttention(), a.RecheckHidden())
	}
}
