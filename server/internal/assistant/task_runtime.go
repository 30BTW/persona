package assistant

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

var errRuntimeDeliveryAssociation = taskapp.ErrDeliveryAssociation

func waitsForSupervisor(t Todo, w *assistantwire.TaskWaitState) bool {
	sup := ""
	if t.Supervision != nil {
		sup = t.Supervision.Supervisor
	}
	return taskapp.WaitsForSupervisor(sup, w, schedule.ParkPathSegments)
}

func runtimeWaitPR(ref string) (string, bool) { return taskapp.RuntimeWaitPR(ref) }

// Bound PRs and GitHub issues have an existing provider observation path.
func runtimeWaitSource(t Todo, w *assistantwire.TaskWaitState) string {
	ref, _ := runtimeWaitPR(w.Target.Ref)
	for _, u := range polledPRs(t) {
		if sameReplyPR(u, ref) {
			return u
		}
	}
	return githubIssueURL(w.Target.Ref)
}

func (t Todo) hasTaskRuntime() bool { return t.Phase != "" || t.WaitState != nil }

func isObservedRuntimeWait(t Todo, wait *assistantwire.TaskWaitState, observedFlag bool) bool {
	return observedFlag || wait != nil && wait.WaitingOn == assistantwire.WaitExternal &&
		(runtimeWaitSource(t, wait) != "" || runtimeDeploymentWait(wait) != nil)
}

func applyRuntime(st stages.TodoStage, t *Todo) {
	t.Phase, t.WaitState, t.runtimeAt = st.Phase, st.WaitState, st.RuntimeAt
	t.runtimeObservedWait, t.runtimeBlock = st.ObservedWait, st.BlockedReport
	t.mergeTrain = st.MergeTrain
}

func sameTaskRuntime(a, b Todo) bool {
	return a.Phase == b.Phase && a.runtimeObservedWait == b.runtimeObservedWait &&
		a.runtimeAt.Equal(b.runtimeAt) && taskapp.SameTaskWait(a.WaitState, b.WaitState) && stages.SameBlock(a.runtimeBlock, b.runtimeBlock)
}

func taskRuntimeWork(t Todo, lang i18n.Lang) *proto.WorkState {
	return taskapp.TaskRuntimeWork(t.Phase, t.WaitState, lang)
}

func (s *Service) recordTaskRuntimeReport(ctx context.Context, t Todo, machine, session, kind string,
	phase assistantwire.TaskPhase, wait *assistantwire.TaskWaitState, deliveryPR string, block *stages.TaskRuntimeBlock, at time.Time) error {
	// Goal continuations can keep a wait at turn start. A primary agent reporting
	// resumed or finished work supersedes its declaration, not a provider's wait.
	if phase == "" && wait == nil && t.Phase == assistantwire.TaskPhaseWaiting &&
		!isObservedRuntimeWait(t, t.WaitState, t.runtimeObservedWait) && !s.isSpawnedSubagentWithActivePrimary(t, machine, session) {
		switch kind {
		case upReportProgress:
			phase = assistantwire.TaskPhaseWorking
		case upReportDone:
			phase = assistantwire.TaskPhaseDone
		}
	}
	if phase == "" && deliveryPR == "" && block == nil && t.hasTaskRuntime() {
		return nil
	}
	var initial assistantwire.TaskPhase
	if phase == "" {
		brief, _ := s.tbriefs.CommittedOfTodo(s, t.ID)
		if deliveryPR != "" || brief.WorkModeNow.Valid() {
			switch kind {
			case upReportProgress, upReportQuestion, upReportBlocked:
				initial = assistantwire.TaskPhaseWorking
			case upReportDone:
				initial = assistantwire.TaskPhaseDone
			}
		}
		if initial == "" && block == nil {
			return nil
		}
	}
	var pr string
	if deliveryPR != "" {
		var err error
		pr, err = s.reportedRuntimeDeliveryPR(ctx, t, machine, session, deliveryPR)
		if err != nil {
			return err
		}
	}
	in, err := s.runtimeInputs(ctx, t.ID)
	if err != nil {
		return err
	}
	report := stages.NewReport(phase, initial, wait, block, pr, at)
	changed, err := s.changeTaskRuntime(ctx, t.ID, func(current *Todo, f stages.Follower) (bool, error) {
		return s.stages().RecordReport(ctx, t.ID, report, in, func() (unobserved bool, err error) {
			if linked := taskRepositoryAgentLinkedAt(t, machine, session); linked.IsZero() ||
				!taskRepositoryAgentLinkedAt(*current, machine, session).Equal(linked) ||
				current.ReopenedAt != nil && at.Before(*current.ReopenedAt) {
				return false, errors.New("the task changed while recording the report")
			}
			return wait != nil && runtimeWaitSource(*current, wait) == "" && runtimeDeploymentWait(wait) == nil && !sameReplyPR(pr, wait.Target.Ref), nil
		}, f)
	})
	if err == nil && changed && wait != nil && (wait.WaitingOn == assistantwire.WaitExternal || wait.WaitingOn == assistantwire.WaitDate) {
		s.retryCloseoutBackfill(t.ID)
	}
	return err
}

func (s *Service) reportedRuntimeDeliveryPR(ctx context.Context, t Todo, machine, session, raw string) (string, error) {
	rows, ok := s.replyRepositoryBindings(ctx, t.ID)
	return s.settings(ctx).PRValidation.ResolveDeliveryPR(raw, t.PRURL, rows, ok, sameReplyPR, func(pr string) (string, error) {
		links, err := s.importOwnedTaskRepositoryLinks(ctx, t, machine, session, []string{pr}, pr, "", time.Time{}, nil)
		if err != nil {
			return "", err
		}
		return taskReplyAcceptedPR(pr, links).canonical, nil
	})
}

func (s *Service) runtimeInputs(ctx context.Context, id string) (stages.RuntimeInputs, error) {
	if err := s.ensureSettingsReadable(ctx); err != nil {
		return stages.RuntimeInputs{}, err
	}
	bound, err := s.todoRepositoryBindings(ctx, id)
	if err != nil {
		return stages.RuntimeInputs{}, err
	}
	excluded, err := s.prExclusions(ctx, id, bound)
	missing := slices.ContainsFunc(linkedRepoGateInputs(bound, nil), func(repo repoGateRepo) bool {
		return repo.IsTarget && len(repo.PRs) == 0
	})
	return stages.NewRuntimeInputs(func() string {
		brief, _ := s.tbriefs.CommittedOfTodo(s, id)
		settings, _ := s.cachedSettingsRead()
		return taskapp.EffectiveDeliveryGate(settings.Delivery.Gate(), brief.CompletionModeNow)
	}, i18n.T(s.lang(ctx), "assistant-reports.pr_checks_pending"), missing, func(pr string, earlier []string) []string {
		return deliveryPRURLsExcept(Todo{PRURL: pr, PRs: earlier}, bound, excluded)
	}, excluded), err
}

func (s *Service) taskRuntimeWorking(ctx context.Context, t Todo, at time.Time, recoveryEnd ...time.Time) {
	if !t.hasTaskRuntime() && t.runtimeBlock == nil {
		return
	}
	if _, err := s.changeTaskRuntime(ctx, t.ID, func(_ *Todo, f stages.Follower) (bool, error) {
		return s.stages().Working(ctx, t.ID, at, recoveryEnd, f)
	}); err != nil {
		s.logf("task %s: runtime start: %v", t.ID, err)
	}
}

// changeTaskRuntime runs one runtime change of open to-do id and follows it: the to-do as shown, its Agents' work and
// what its Inbox item is told. current is the to-do as the change finds it, set once no other stage change can run.
func (s *Service) changeTaskRuntime(ctx context.Context, id string, change func(current *Todo, f stages.Follower) (bool, error)) (bool, error) {
	var current Todo
	var before, after stages.TodoStage
	changed, err := change(&current, stages.NewFollower(func() (err error) {
		var ok bool
		if current, ok = s.todoNow(id); !ok || current.DoneAt != nil {
			return errors.New("task is no longer open")
		}
		return nil
	}, func(was, is stages.TodoStage) {
		before, after = was, is
		s.publishRuntimeStage(id, is)
		s.todosChanged(ctx)
	}))
	if err != nil || !changed {
		return false, err
	}
	if !current.Cancelled() && current.ItemType != db.ItemTypePersonal && !current.isConcern() && !isAskTodo(current.ID) {
		if ev := runtimeProgress(current, before, after); ev.Valid() {
			defer s.notifyInboxTaskProgress(ev)
		}
	}
	s.syncTaskRuntimeWork(ctx, id, after)
	return true, nil
}

func runtimeProgress(t Todo, before, after stages.TodoStage) taskapp.TerminalEvent {
	type facts struct {
		blocked, observed       bool
		blockReason, waitReason string
		blockSince              time.Time
		waitingOn               assistantwire.WaitKind
	}
	read := func(st stages.TodoStage) (f facts) {
		t := t
		t.PRURL, t.PRs = st.PR, st.PRs
		f.observed = isObservedRuntimeWait(t, st.WaitState, st.ObservedWait)
		if b := st.BlockedReport; b != nil {
			f.blocked, f.blockReason, f.blockSince = true, b.Reason, b.Since
		}
		if w := st.WaitState; w != nil {
			f.waitingOn, f.waitReason = w.WaitingOn, w.Reason
		}
		return f
	}
	b, a := read(before), read(after)
	return taskapp.RuntimeProgressEvent(t.ID, t.Title, t.InboxItem,
		b.blocked, b.blockReason, b.waitingOn, b.waitReason, b.observed,
		a.blocked, a.blockReason, a.blockSince, a.waitingOn, a.waitReason, a.observed, after.RuntimeAt)
}

func (s *Service) publishRuntimeStage(id string, st stages.TodoStage) {
	s.todos.mu.Lock()
	defer s.todos.mu.Unlock()
	if t := s.todos.todos[id]; t != nil {
		s.todos.indexTodoLocked(t, false)
		applyRuntime(st, t)
		t.Stage, t.StageKind, t.Delivery, t.Check = st.Stage, st.Kind, st.Delivery, st.Check
		t.PRURL, t.PRs, t.PRStatus, t.OtherPRs = st.PR, st.PRs, st.PRStatus, st.OtherPRFacts()
		s.todos.indexTodoLocked(t, true)
	}
}

func (s *Service) syncTaskRuntimeWork(ctx context.Context, id string, st stages.TodoStage) {
	if st.Phase == assistantwire.TaskPhaseWaiting && st.WaitState != nil {
		return
	}
	var keys [][2]string
	s.todos.mu.RLock()
	if t := s.todos.todos[id]; t != nil {
		for _, a := range t.Agents {
			if a.ReleasedAt == nil && a.DismissedAt == nil && a.SessionID != "" {
				keys = append(keys, [2]string{a.MachineID, a.SessionID})
			}
		}
	}
	s.todos.mu.RUnlock()
	if len(keys) == 0 {
		return
	}
	var doneLine string
	if st.Phase == assistantwire.TaskPhaseDone {
		doneLine = i18n.T(s.lang(ctx), "assistant-agents_triage.done")
	}
	now := time.Now().UTC()
	var updated []db.SessionWork
	s.work.mu.Lock()
	for _, k := range keys {
		if e := s.work.entries[k]; agentdelivery.SyncRuntimeExternalWait(e, doneLine, now) {
			updated = append(updated, *e)
		}
	}
	s.work.mu.Unlock()
	for _, saved := range updated {
		s.saveWork(saved)
	}
	if len(updated) > 0 {
		s.publishSoon()
	}
}

func (s *Service) staleRuntimeExternalWork(machine, session string, w proto.WorkState) bool {
	if !agentdelivery.IsRuntimeExternalWait(w) || !w.WakeAt.IsZero() || w.CI != nil {
		return false
	}
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	if !s.todos.loaded {
		return false
	}
	id, open := s.todos.activeBySession[[2]string{machine, session}]
	if !open {
		return true
	}
	t := s.todos.todos[id]
	return agentdelivery.IsZombieRuntimeExternalWait(w, t != nil && t.DoneAt == nil && t.Phase == assistantwire.TaskPhaseWaiting && t.WaitState != nil)
}

func (t Todo) waitReportedInTurn(items []proto.Item) bool {
	_, last := splitLastTurn(items)
	reply := turnread.ReplyItem(last)
	return taskapp.WaitReportedInTurn(t.Phase, t.WaitState, t.runtimeAt, last, turnread.ReplyText(reply.Text, reply.FullSize > 0), reply.FullSize)
}
