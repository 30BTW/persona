package assistant

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"time"
)

func (s *Service) openTaskPlansForSession(ctx context.Context, session string) []time.Time {
	plans, _ := s.conversationPlans(ctx, session)
	out := make([]time.Time, 0, len(plans))
	for _, p := range plans {
		if s.planAwaitsOwnerStart(ctx, p) {
			out = append(out, p.CreatedAt)
		}
	}
	return out
}

// openPlanIDsForSession projects the owner-start-waiting plan ids for the background fold's active set, so a
// task_plan receipt naming one stays protected. The machine argument matches the history callback shape.
func (s *Service) openPlanIDsForSession(ctx context.Context, _ string, session string) []string {
	plans, _ := s.conversationPlans(ctx, session)
	out := make([]string, 0, len(plans))
	for _, p := range plans {
		if p != nil && p.ID != "" && s.planAwaitsOwnerStart(ctx, p) {
			out = append(out, p.ID)
		}
	}
	return out
}

// planAwaitsOwnerStart reports whether a task plan is genuinely waiting for the owner to tap Start
// rather than already started, automatically released/admitting, worker-scoped, dismissed, or covered.
func (s *Service) planAwaitsOwnerStart(ctx context.Context, p *TaskPlan) bool {
	if p == nil || p.State != planOpen {
		return false
	}
	if len(p.Tasks) == 0 {
		return true
	}
	var active []PlanTask
	for _, task := range p.Tasks {
		if task.Skipped || task.CoveredBy != nil {
			continue
		}
		if task.TodoID != "" || task.OwnerStarted || task.automaticStartFailed || task.Parent != "" {
			return false
		}
		active = append(active, task)
	}
	if len(active) == 0 {
		return false
	}
	orchestrates := s.supervisionRoleOf(ctx, p.Conversation).IsLeader() || (s.isMain(ctx, p.Conversation) && !s.mainPlansWait)
	if !orchestrates {
		return true
	}
	if s.selfPolicy(ctx, p.Conversation).ConfirmOutbound {
		return true
	}
	// In a supervisor conversation (Main or a direction lead), a plan only waits for the owner when at
	// least one active task carries an owner gate (outbound confirmation, owner step, request gate,
	// owner-gated continuation, sensitive memory handoff, or a legacy row lacking ConfirmOutbound).
	for _, task := range active {
		if task.ConfirmOutbound == nil || *task.ConfirmOutbound || len(task.MemoryTopic) > 0 ||
			task.RequestGate != "" || task.continuationNeedsOwner(true) {
			return true
		}
	}
	return planOwnerStep(active) != ""
}

// The owner's own kinds of step a planned task can declare (PlanTask.OwnerStep): what keeps a plan waiting for the
// owner's Start when its supervisor releases it. Kinds 4, 3 and 5 of the six the owner decides (card_layers.go).
const (
	ownerStepMoney        = "money"
	ownerStepOutward      = "outward"
	ownerStepIrreversible = "irreversible"
)

func validOwnerStep(step string) bool {
	switch step {
	case "", ownerStepMoney, ownerStepOutward, ownerStepIrreversible:
		return true
	}
	return false
}

// planOwnerStep gives irreversible work priority in a batch, then uses the first declared owner step.
func planOwnerStep(tasks []PlanTask) string {
	step := ""
	for _, t := range tasks {
		if t.OwnerStep == ownerStepIrreversible {
			return ownerStepIrreversible
		}
		if step == "" {
			step = t.OwnerStep
		}
	}
	return step
}

// irreversibleScopeChanged checks the work and its target after applying a Start edit. It also rejects edits
// to the brief, whose scope fields a normal Start does not apply.
func irreversibleScopeChanged(before, after, edit PlanTask) bool {
	goal := strings.TrimSpace(edit.Goal)
	return before.Title != after.Title || before.Prompt != after.Prompt || before.Machine != after.Machine ||
		before.Cwd != after.Cwd || before.MachinePolicy != after.MachinePolicy || before.Permission != after.Permission ||
		!reflect.DeepEqual(before.Workspace, after.Workspace) ||
		(goal != "" && goal != before.Goal) ||
		(edit.DoneWhen != nil && !slices.Equal(before.DoneWhen, edit.DoneWhen)) ||
		(edit.OutOfBounds != nil && !slices.Equal(before.OutOfBounds, edit.OutOfBounds))
}

// planCardSource is the card ledger's source for a plan waiting for Start: the owner step it waits for, or the plain
// plan card (none of the six) when it waits for something else.
func planCardSource(step string) string {
	switch step {
	case ownerStepMoney:
		return cardPlanMoney
	case ownerStepOutward:
		return cardPlanOutward
	case ownerStepIrreversible:
		return cardPlanIrreversible
	}
	return cardPlanWaiting
}
