package assistant

import (
	"context"
	"errors"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func (s *Service) automaticReleasePlans(ctx context.Context, conversation string) ([]*TaskPlan, error) {
	return plansFromRows(s.tasks.planBook.AutomaticRelease(ctx, s.store(), conversation))
}

// Leader dispatches are internal attempts, never owner confirmation cards.
// Use the persisted reference even after the original session has disappeared.
func (p *TaskPlan) directWorkerPlan() bool {
	_, _, leader := parseLeaderRef(p.Conversation)
	return slices.ContainsFunc(p.Tasks, func(t PlanTask) bool {
		return cardpolicy.DirectWorker(leader, t.Parent, t.ReuseTodo, t.Continues, t.TodoID)
	})
}

// openTaskPlans uses only this manager's store; managers have independent databases.
func (s *Service) openTaskPlans(ctx context.Context) ([]*TaskPlan, error) {
	st := s.store()
	rows, err := s.tasks.planBook.Pending(ctx, st)
	if err != nil {
		return nil, err
	}
	var out []*TaskPlan
	for _, row := range rows {
		p := planFromRow(row)
		if (st != nil || p.State == planOpen || hasDeferredPermissions(p)) && !p.directWorkerPlan() {
			out = append(out, p)
		}
	}
	return out, nil
}

// Main's Needs you has every open plan but Health's: Health keeps its own decisions (what they say stays in the health
// space); a domain space's plan waits on the owner like any other conversation's and is decided from Main too.
func (s *Service) mainPendingPlans(ctx context.Context) ([]*TaskPlan, error) {
	plans, err := s.openTaskPlans(ctx)
	if err != nil {
		return nil, err
	}
	return s.filterMainPendingPlans(ctx, plans)
}

func (s *Service) feedMainPendingPlans(ctx context.Context, tail bool, ids []string) ([]*TaskPlan, error) {
	if !tail {
		return s.mainPendingPlans(ctx)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := s.tasks.planBook.ByID(ctx, s.store(), ids)
	if err != nil {
		return nil, err
	}
	plans := make([]*TaskPlan, 0, len(rows))
	for _, row := range rows {
		if p := planFromRow(row); (row.State == planOpen || hasDeferredPermissions(p)) && !p.directWorkerPlan() {
			plans = append(plans, p)
		}
	}
	return s.filterMainPendingPlans(ctx, plans)
}

func (s *Service) filterMainPendingPlans(ctx context.Context, plans []*TaskPlan) ([]*TaskPlan, error) {
	ids := make([]string, 0, len(plans))
	for _, p := range plans {
		ids = append(ids, p.Conversation)
	}
	spaces := s.conversationSpaces(ctx, ids)
	archived, ready := s.archive().Machines()
	if !ready {
		return nil, errors.New("pending plans: archive state unavailable")
	}
	out := make([]*TaskPlan, 0, len(plans))
	for _, p := range plans {
		if space := spaces[p.Conversation]; space.known && space.space == SpaceHealth {
			continue
		}
		if _, hidden := archived[p.Conversation]; hidden {
			continue
		}
		if err := s.conversationIDAvailable(ctx, p.Conversation); err != nil {
			continue
		}
		out = append(out, p)
	}
	return out, nil
}

func todoHasStartedAgent(todo Todo) bool {
	return slices.ContainsFunc(todo.Agents, func(a TodoAgent) bool {
		return a.StartError == "" && a.SessionID != ""
	})
}

func (s *Service) republishTodoPlan(ctx context.Context, todo Todo) {
	p, _, err := s.currentPlanAssignment(ctx, todo)
	if err != nil {
		return
	}
	s.tasks.planBook.Republish(ctx, s.store(), p.ID, func(row db.TaskPlanRow) { s.publishTaskPlan(ctx, planFromRow(row)) })
}

func (s *Service) planWithSpace(ctx context.Context, p *TaskPlan) *TaskPlan {
	return s.planPresentation(ctx, p, true)
}

func (s *Service) planPresentation(ctx context.Context, p *TaskPlan, live bool) *TaskPlan {
	if p == nil {
		return nil
	}
	cp := *p
	copied := false
	irreversible := p.State == planOpen && planOwnerStep(p.Tasks) == ownerStepIrreversible
	s.todos.mu.RLock()
	for i, task := range p.Tasks {
		changed := false
		if irreversible && task.Schedule != "" {
			// Pending cards read Schedule as an offer to grant future runs. Keep the stored attribution.
			task.Schedule, task.ScheduleTitle = "", ""
			changed = true
		}
		if task.Placement != nil {
			norm := task.Placement.normalizedForView()
			if norm.Status != task.Placement.Status || norm.Choice != task.Placement.Choice || norm.Target != task.Placement.Target {
				task.Placement = norm
				changed = true
			}
		}
		if task.TodoID != "" && (task.Error != "" || task.ErrorCode != "" || task.WorkspaceError != nil || task.Start != nil) {
			if todo := s.todos.todos[task.TodoID]; todo != nil {
				closedClean := todo.DoneAt != nil && !todo.failedStart()
				openClean := todo.DoneAt == nil && todo.StartError == "" && (todoHasStartedAgent(*todo) || todo.Supervision.state(*todo) == reviewParked || todo.Supervision.state(*todo) == reviewNeedsUser)
				if closedClean || openClean {
					task.Error, task.ErrorCode, task.ErrorArgs = "", "", nil
					task.WorkspaceError, task.RetryWith, task.Start = nil, nil, nil
					changed = true
				}
			}
		}
		if !changed {
			continue
		}
		if !copied {
			cp.Tasks = slices.Clone(p.Tasks)
			copied = true
		}
		cp.Tasks[i] = task
	}
	s.todos.mu.RUnlock()
	s.populatePlanPrerequisites(ctx, &cp, &copied)
	if space, known := s.conversationSpace(ctx, p.Conversation); known {
		cp.Space = space
	}
	cp.Resolution = planResolution(&cp)
	cp.Start = nil
	if live {
		cp.Start = s.planStartPresentation(ctx, &cp)
	}
	return &cp
}

// planStartPresentation keeps Start These Directly tied to a rule Start can actually remember. The start authorization
// itself stays in taskPlanFrom/startPlan: this read-time projection only explains their outcome to the clients.
func (s *Service) planStartPresentation(ctx context.Context, p *TaskPlan) *assistantwire.PlanStartView {
	if p == nil || p.State != planOpen || p.directWorkerPlan() {
		return nil
	}
	overlaps := s.planOverlaps(ctx, p)
	orchestrates := s.planSupervisorOrchestrates(ctx, "", p.Conversation, p.Tasks)
	tasks := make([]cardpolicy.PlanStartTask, len(p.Tasks))
	for i, task := range p.Tasks {
		tasks[i] = cardpolicy.NewPlanStartTask(task.Skipped, task.Readonly, task.ConfirmOutbound, task.MemoryTopic,
			task.OwnerStep, task.RequestGate, task.continuationNeedsOwner(orchestrates))
	}
	start := cardpolicy.PlanStartView(tasks, overlaps, s.trackPolicy(ctx, p.Space).ConfirmsOutbound())
	if start != nil && len(start.Remember) != 0 {
		covered := s.trustCover(ctx)
		start.Remember = slices.DeleteFunc(start.Remember, func(i int) bool { return trustedTask(covered, p.Tasks[i]) })
	}
	return start
}

func (s *Service) retireOpenPlans(ctx context.Context, rotation string) {
	rows, err := s.tasks.planBook.RetireOpen(ctx, s.store(), rotation)
	if err != nil {
		s.logf("idle plan retirement unavailable")
		return
	}
	if len(rows) > 0 {
		s.snapshotStale()
	}
	for _, row := range rows {
		s.logf("event=%s reason=%s plan=%s", taskPlanWithdrawnEvent, db.PlanRetirementReason(rotation), row.ID)
		s.resolveCard(row.ID)
		s.publishTaskPlan(ctx, planFromRow(row))
	}
}
