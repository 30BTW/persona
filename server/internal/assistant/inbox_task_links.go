package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxfollow/inboxfollowadapt"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/inboxlink"
	"github.com/nwverse/persona/server/internal/assistant/task/links"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (s *Service) inboxTodoLinkReader() func(context.Context, []string) ([]db.InboxTodoLink, error) {
	if store, ok := s.store().(inboxview.TodoLinkStore); ok {
		return store.InboxTodoLinks
	}
	s.todos.mu.RLock()
	hasTodos := len(s.todos.todos) > 0 || !s.todos.loaded && s.todoDB() != nil
	s.todos.mu.RUnlock()
	if hasTodos {
		return s.inboxTodoBacklinks
	}
	return nil
}

func (s *Service) inboxTodoBacklinks(ctx context.Context, ids []string) ([]db.InboxTodoLink, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return nil, err
	}
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	return taskapp.BuildInboxBacklinks(ids, slices.Collect(maps.Values(s.todos.todos)), func(t *Todo) (string, string) { return t.ID, t.InboxItem }), nil
}

func (s *Service) inboxTodoSummaries(ctx context.Context, ids, backlinks map[string]bool) (inboxview.TaskBatch, error) {
	ctx = s.moduleRuntime.Capture(ctx)
	cfg, _ := s.settingsLastGood(ctx)
	rows, err := s.collectTodoReadRows(ctx, false, false, ids, cfg.Zone.Location())
	if err != nil {
		return inboxview.TaskBatch{}, err
	}
	views := s.projectTodoReads(ctx, rows, s.viewBook.Now(), nil, cfg, false, false)
	if views.err != nil || views.taskListErr != nil {
		return inboxview.TaskBatch{}, errors.Join(views.err, views.taskListErr)
	}
	tasks, personal, hints := make(map[string]assistantwire.TaskSummary), make(map[string]assistantwire.InboxLinkedPersonalTodo), make(map[string]inboxview.TaskOwnerHints)
	// Without the personal checklist, Tasks lists every owner to-do (#26743): each linked one is a task, shown once.
	modules := s.moduleKernel(ctx)
	checklist, listedIDs := modules.Loaded(modapi.PersonalTodosModule), []string(nil)
	for i, row := range rows {
		view := views.tasks[i]
		if view.listed {
			tasks[row.ID] = view.summary
			listedIDs = append(listedIDs, row.ID)
			agentMID, agentSID := activeTaskAgent(row.Agents)
			hints[row.ID] = inboxview.TaskHintsFromFacts(row.DirectionID, agentMID, agentSID, &views.facts[i], view.view, view.wait, view.summary)
		}
		if captured, ok := backlinks[row.ID]; ok && checklist && !isAskTodo(row.ID) && !row.IsConcern() && personalTodoMember(row.Todo, view.listed, captured) {
			personal[row.ID] = assistantwire.InboxLinkedPersonalTodo{ID: wireids.TodoID(row.ID), Title: row.Title, Done: row.DoneAt != nil}
		}
	}
	if len(listedIDs) == 0 {
		return inboxview.NewTaskBatch(tasks, personal), nil
	}
	var wsStore inboxview.TaskWorkspaceProgressStore
	if modules.Loaded("task-workspace") {
		wsStore, _ = s.store().(inboxview.TaskWorkspaceProgressStore)
	}
	return inboxview.AttachWorkspaceProgress(ctx, wsStore, inboxview.NewTaskBatch(tasks, personal), listedIDs, hints, s.inboxOwnerDirectory(ctx, cfg), s.logf), nil
}

func activeTaskAgent(agents []TodoAgent) (wireids.MachineID, wireids.SessionID) {
	return taskapp.SelectPrimaryActiveAgent(agents, func(a TodoAgent) (bool, bool, time.Time, string, string) {
		return a.Active() && a.StartError == "", a.Source == sourceLeader, a.LinkedAt, a.MachineID, a.SessionID
	})
}

func (s *Service) inboxOwnerDirectory(ctx context.Context, cfg Settings) inboxview.OwnerDirectory {
	_, leaderNames := s.currentLeaders(ctx, cfg)
	mainMachine, defaultMachine := wireids.MachineID(cfg.mainRouteMachine()), wireids.MachineID(cmp.Or(cfg.MachineID, cfg.mainRouteMachine()))
	archived, _ := s.archive().Snapshot(ctx)
	deleted, _ := s.deletedConversationsSnapshot(ctx)
	delPairs := taskapp.CollectMapValues(deleted, func(_ string, row deletedConversation) ([2]string, bool) {
		return [2]string{row.ID, row.Machine}, !row.Hidden
	})
	var refs []inboxview.DirectionRef
	if records, loaded := s.directions().All(ctx); loaded {
		refs = taskapp.CollectMapValues(records, func(id string, d directionowner.Direction) (inboxview.DirectionRef, bool) {
			return inboxview.NewDirectionRef(id, cmp.Or(leaderNames[id], d.Name), wireids.MachineID(cmp.Or(d.MachineID, string(defaultMachine))), wireids.SessionID(id), d.Outside != nil, d.EndedAt != nil), true
		})
	}
	return inboxview.PopulateOwnerDirectory(mainTitle, mainMachine, defaultMachine, wireids.SessionID(cfg.Main), slices.Collect(maps.Keys(archived.Machines())), delPairs, s.sameMachine, refs, leaderNames)
}

var inboxTaskURL = lazyre.New(`https?://[^\s<>"\x60]+`)

func inboxLinkRef(raw string) (string, string) { return taskapp.InboxLinkRef(raw) }
func taskText(t Todo) string {
	return t.PRURL + "\n" + strings.Join(t.PRs, "\n") + "\n" + t.Title + "\n" + t.Notes
}
func matchTaskOf(t Todo) taskapp.MatchTask {
	return taskapp.NewMatchTask(t.ID, t.PRURL, t.PRs, t.Title, t.Notes, func(repo string) bool { return taskOfRepo(t, repo) })
}

// inboxForeignPR says Inbox item `item`, about pull requests prs (inboxItemLinksNow), is a PR task t neither delivers (none
// of them) nor came from, or t's PR roles are unread (inboxForeignPRChecked tells which): another task's business.
func (s *Service) inboxForeignPR(ctx context.Context, t Todo, item string, prs []string) bool {
	foreign, err := s.inboxForeignPRChecked(ctx, t, item, prs)
	return foreign || err != nil
}
func (s *Service) inboxForeignPRChecked(ctx context.Context, t Todo, item string, prs []string) (bool, error) {
	if prs = taskapp.PRKeys(prs); t.InboxItem == item || len(prs) == 0 {
		return false, nil
	} else if cur, ok := s.todoNow(t.ID); ok {
		delivery, err := s.todoDeliveryPRs(ctx, cur)
		return !slices.ContainsFunc(delivery, func(raw string) bool { return slices.Contains(prs, taskapp.NormalizePRURL(raw)) }), err
	}
	return true, nil
}

func (s *Service) inboxTaskDeliversPR(ctx context.Context, id, pr string) bool {
	todo, ok := s.todoNow(id)
	if !ok {
		return false
	}
	delivery, err := s.todoDeliveryPRs(ctx, todo)
	return err == nil && slices.ContainsFunc(delivery, func(raw string) bool { return taskapp.NormalizePRURL(raw) == pr })
}

func (s *Service) inboxVisibilityProviders(visCfg *assistantwire.InboxVisibilityConfig) map[string]bool {
	if visCfg == nil || !visCfg.DirectChats && len(visCfg.Chats) == 0 {
		return nil
	}
	return inboxcontext.ResolveProviders(visCfg, s.inbox.NamedSources(), s.inboxVisibilityProviderAllowed)
}

// inboxSight is what visCfg leaves in sight of the items.
func (s *Service) inboxSight(visCfg *assistantwire.InboxVisibilityConfig) inboxlink.Sight {
	return inboxlink.NewSight(visCfg, s.inboxVisibilityProviders(visCfg))
}

// linkInboxTaskURLs runs before the AI twin's switch: exact task links need neither triage nor a model. Keep
// existing links, leave ambiguous matches to the judge, and persist new links before notifying their supervisors. An
// existing automatic link to an open task is cleared when the item is a reference or no longer fits the task's
// repository scope (inbox_task_scope.go, #6424).
func (s *Service) linkInboxTaskURLs(ctx context.Context) {
	fullCfg, err := s.inboxConfigFresh(ctx)
	if err != nil || s.ensureTodosLoaded(ctx) != nil {
		return
	}
	followAcceptedPRs, sight, idx := s.inboxSignalsOn(ctx), s.inboxSight(fullCfg.Visibility), taskapp.NewInboxTaskIndex()
	tasks, err := s.todos.read(ctx, nil, func(t *Todo) bool {
		return !t.Cancelled() && !isAskTodo(t.ID) && (t.DoneAt == nil || followAcceptedPRs && taskAcceptedForFeedback(*t))
	})
	if err != nil {
		return
	}
	var ids []string
	indexed := map[string]Todo{}
	for _, t := range tasks {
		ids, indexed[t.ID] = append(ids, t.ID), t
	}
	if _, ok := s.store().(todoRepositoryStore); ok {
		for _, todo := range tasks {
			if todo.DoneAt != nil {
				continue
			}
			for _, agent := range todo.Agents {
				if agent.ReleasedAt == nil && agent.DismissedAt == nil {
					if e, found := s.workEntry([2]string{agent.MachineID, agent.SessionID}); found {
						if err := s.importTaskRepositoryArtifacts(ctx, e); err != nil {
							s.logf("task %s: artifact repository links not saved: %v", todo.ID, err)
						}
					}
				}
			}
		}
	}
	repositories, err := s.openTodoRepositories(ctx, ids)
	seen, seenErr := taskapp.LinkReceipts(ctx, s.store(), ids)
	if err = errors.Join(err, seenErr); err != nil {
		s.logf("inbox: task repository links could not be read: %v", err)
		return
	}
	excludedOf := map[string]map[string]bool{}
	acceptedPRs := idx.IndexLinkTasks(len(tasks), func(i int) (string, *time.Time, []string, taskapp.MatchTask) {
		t, excluded := tasks[i], repository.ExcludedPRKeys(repositories[tasks[i].ID], seen[tasks[i].ID], taskapp.NormalizePRURL)
		excludedOf[t.ID] = excluded
		t.PRURL, t.PRs = "", slices.DeleteFunc(append(slices.Clone(t.PRs), t.PRURL), func(u string) bool { return excluded[taskapp.NormalizePRURL(u)] })
		return t.ID, t.DoneAt, t.PRs, matchTaskOf(t) // without the PRs it references or removed: the delivering task's
	}, repositories, triageNormalizePRURL)
	pass := s.inboxLinks().URLs(sight, func(it inboxlink.Linked) bool {
		prs, _ := it.PRs()
		t, ok := indexed[it.Todo()]
		if !ok || t.InboxItem == it.ID() {
			return false
		}
		if sent, was := it.Forwarded(); was && sent.TodoID == it.Todo() {
			if wait, _ := todobook.InboxForwardWait(t); len(prs) == 0 || taskapp.WaitsOnPR(wait, it.Kind(), prs, excludedOf[t.ID]) {
				return false
			}
		}
		repo := it.Repo()
		return idx.OutsideTaskScope(t.ID, it.URL(), prs, repo, it.Number(), t.DoneAt != nil, repo != "" && taskOfRepo(t, repo), repositories[t.ID])
	}, func(entry *taskapp.InboxTaskLinkEntry, closes map[string][]uint64, openPR string) string {
		return idx.MatchWithAcceptedPR(entry, closes, openPR, func(u string) string { return acceptedPRs[u] })
	})
	admitted := taskapp.PersistURLCandidates(ctx, s.store(), s.logf, pass.Found(), time.Now().UTC())
	linked := s.inboxLinks().Admit(pass, admitted, sight)
	for _, u := range pass.Unlinked() {
		s.logf("inbox: unlinked %s: the item's repository link is outside the task's routing scope", u)
	}
	failed := s.inbox.SaveWrites(ctx, pass.Writes(), "its task URL link")
	kept := slices.DeleteFunc(pass.Linked(), func(r ledger.Ref) bool { return failed[r.ID()] })
	if len(admitted) > 0 && s.inboxTodoForwardOn(ctx) {
		s.forwardInboxSoon(ctx)
	}
	s.superviseInbox(ctx, kept, linked)
	s.fileTaskDone(ctx, kept)
	healFollowUpAskTasks(ctx, s, sight)
	s.followContinuations(ctx, pass.Done())
}

func todoTerminalEvent(t Todo) taskapp.TerminalEvent {
	return taskapp.NewTodoTerminalEvent(t.ID, t.Title, t.InboxItem, t.DoneReason, t.CancelledReason, t.StartError, t.Cancelled(), t.DoneAt, t.CancelledAt, t.UpdatedAt).
		ForItemType(t.ItemType, t.DoneAt, t.Cancelled(), t.StartError, t.IsConcern(), isAskTodo(t.ID))
}

func (s *Service) validateFollowTaskTarget(ctx context.Context, itemID, currentTodoID, taskID string, tl *assistantwire.TwinTaskLinkInput) error {
	if s.ensureTodosLoaded(ctx) != nil {
		return errSuggestion{"tasks are unavailable; cannot validate follow.task_id"}
	}
	t, ok := s.todoNow(taskID)
	if err := taskapp.ValidateFollowTaskTarget(ctx, s.store(), taskID, itemID, currentTodoID, ok, !ok || t.ItemType == db.ItemTypePersonal || t.IsConcern() || isAskTodo(taskID), ok && (t.DoneAt != nil || t.Cancelled()), ok && t.InboxItem == itemID, tl); err != nil {
		return errSuggestion{err.Error()}
	}
	return nil
}

func (s *Service) waitInboxTaskTerminal() {
	s.inbox.deliveryWake.Stop()
	s.inbox.taskTerm.CloseAndWait()
}

func todoHandoffRef(t Todo) taskapp.HandoffTaskRef {
	sup := ""
	if t.Supervision != nil {
		sup = t.Supervision.Supervisor
	}
	eligible := !t.Cancelled() && t.ItemType != db.ItemTypePersonal && !t.IsConcern() && !isAskTodo(t.ID)
	return taskapp.NewHandoffTaskRef(t.ID, t.Title, t.DoneAt == nil, eligible, t.Origin, sup)
}

func (s *Service) resolveAndPersistHandoffTask(
	ctx context.Context, itemID, hintedTodoID string, isAgent bool, to SessionRef, sess *proto.Session,
	src, title, rawURL string, prov assistantwire.ExternalProvider, now time.Time,
) (string, string) {
	if s.ensureTodosLoaded(ctx) != nil {
		return "", ""
	}
	cfg, sid := s.settings(ctx), strings.TrimSpace(to.SessionID)
	shared := sid == "" || sid == cfg.Main || sid == cfg.BackgroundSupervisor || slices.Contains(cfg.Leaders, sid) ||
		!isAgent && sess != nil && (spaceOf(*sess) != "" || sess.Origin == conversationhistory.OriginInbox)
	var all []taskapp.HandoffTaskRef
	if !shared && hintedTodoID == "" && !isAgent {
		s.todos.mu.RLock()
		all = taskapp.CollectMapValues(s.todos.todos, func(_ string, t *Todo) (taskapp.HandoffTaskRef, bool) { return todoHandoffRef(*t), t.DoneAt == nil })
		s.todos.mu.RUnlock()
	}
	var checkLiveShared func() bool
	if !isAgent && hintedTodoID == "" && sess == nil {
		checkLiveShared = func() bool {
			live, ok := s.session(ctx, to.MachineID, sid)
			return ok && (spaceOf(live) != "" || live.Origin == conversationhistory.OriginInbox)
		}
	}
	lookupSession := func() (taskapp.HandoffTaskRef, bool) {
		for _, mid := range []string{to.MachineID, s.canonical(to.MachineID)} {
			if t, ok := s.taskOf(ctx, mid, sid); ok {
				return todoHandoffRef(t), true
			}
		}
		return taskapp.HandoffTaskRef{}, false
	}
	return taskapp.ResolveAndPersistHandoffTask(ctx, s.store(), s.logf, itemID, hintedTodoID, isAgent, sid, shared,
		func(id string) (taskapp.HandoffTaskRef, bool) { t, ok := s.todoNow(id); return todoHandoffRef(t), ok },
		lookupSession, all, checkLiveShared, src, title, rawURL, prov, now)
}

func (s *Service) notifyInboxTaskTerminal(ev taskapp.TerminalEvent) { s.notifyInboxTaskEvent(ev) }
func (s *Service) notifyInboxTaskProgress(ev taskapp.TerminalEvent) { s.notifyInboxTaskEvent(ev) }

func (s *Service) notifyInboxTaskEvent(ev taskapp.TerminalEvent) {
	if s.stopping.Load() || !ev.Valid() {
		return
	}
	s.inbox.taskTerm.Enqueue(ev, func(next taskapp.TerminalEvent) {
		ctx, cancel := context.WithTimeout(s.runCtx(), 30*time.Second)
		defer cancel()
		switch {
		case next.IsProgress():
			s.reconcileInboxTaskProgress(ctx, next)
		case next.IsRecovery():
			reconcileInboxTaskRecovery(ctx, s, next)
		default:
			s.reconcileInboxTaskTerminal(ctx, next)
		}
	})
}

func taskFollowMeta(t Todo) (supState string, hasOwnerWait bool, waitOn assistantwire.WaitKind, eligible, observed bool) {
	if t.Supervision != nil {
		supState, hasOwnerWait = t.Supervision.State, t.Supervision.Waits != nil
	}
	if t.WaitState != nil {
		waitOn = t.WaitState.WaitingOn
	}
	return supState, hasOwnerWait, waitOn, !t.Cancelled() && t.ItemType != db.ItemTypePersonal && !t.IsConcern() && !isAskTodo(t.ID), isObservedRuntimeWait(t, t.WaitState, t.RuntimeObservedWait)
}

func loadTodoForTaskEvent(ctx context.Context, s *Service, taskID string) (Todo, bool) {
	if s.stopping.Load() || s.ensureTodosLoaded(ctx) != nil {
		return Todo{}, false
	}
	t, ok := s.todoNow(taskID)
	if !ok {
		return Todo{}, false
	}
	return t, s.inbox.Loaded() || s.inboxDB() == nil || s.inboxReady(ctx) == nil
}

func (s *Service) reconcileInboxTaskProgress(ctx context.Context, ev taskapp.TerminalEvent) {
	t, ok := loadTodoForTaskEvent(ctx, s, ev.TaskID())
	supState, _, waitOn, eligible, observed := taskFollowMeta(t)
	if !ok || !taskapp.TaskStillMatchesProgress(ev.ProgressKind(), t.DoneAt == nil, eligible, supState, t.RuntimeBlock != nil, waitOn, observed) {
		return
	}
	if extra := s.inboxLinks().Waiting(t.ID); len(extra) > 0 {
		taskapp.ReconcileTaskProgress(ctx, s.store(), s.logf, ev, extra, func(ev taskapp.TerminalEvent, san inboxfollowadapt.Record, ids []string) {
			s.applyInboxTaskEvent(ctx, ev, t, san, ids, nil, true)
		})
	}
}

func (s *Service) unresolvedTasksForTerminal(excludeTaskID string) (func(string) bool, map[string][]string) {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	return taskapp.IndexUnresolvedTasks(slices.Collect(maps.Values(s.todos.todos)), excludeTaskID, func(t *Todo) (string, string, bool) {
		return t.ID, t.InboxItem, t.ItemType != db.ItemTypePersonal && !t.IsConcern() && !isAskTodo(t.ID) && t.DoneAt == nil && !t.Cancelled()
	})
}

func (s *Service) reconcileInboxTaskTerminal(ctx context.Context, ev taskapp.TerminalEvent) {
	t, ok := loadTodoForTaskEvent(ctx, s, ev.TaskID())
	if ev = todoTerminalEvent(t); !ok || !ev.Valid() {
		return
	}
	if extra, open := s.inboxLinks().Following(t.ID); open {
		unresFn, backlinks := s.unresolvedTasksForTerminal(t.ID)
		taskapp.ReconcileTaskTerminal(ctx, s.store(), s.inboxTodoLinkReader(), s.logf, ev, extra, unresFn, backlinks, func(ev taskapp.TerminalEvent, san inboxfollowadapt.Record, ids []string, otherOpen map[string]bool) {
			s.applyInboxTaskEvent(ctx, ev, t, san, ids, otherOpen, true)
		})
	}
}

// fileTaskDone reconciles open Inbox items confirmed to terminal tasks on every handPass.
func (s *Service) fileTaskDone(ctx context.Context, items []ledger.Ref) {
	s.inbox.taskTerm.Wait()
	openIDs, extraPairs := s.inboxLinks().Open(items)
	terminal, events := map[string]Todo{}, map[string]taskapp.TerminalEvent{}
	s.todos.mu.RLock()
	for _, task := range s.todos.todos {
		if ev := todoTerminalEvent(*task); ev.Valid() {
			terminal[task.ID], events[task.ID] = formatOwnedTodo(copyTodoLocked(task)), ev
		}
	}
	s.todos.mu.RUnlock()
	taskapp.ReconcileAllTerminalTasks(ctx, s.store(), s.inboxTodoLinkReader(), s.logf, openIDs, extraPairs, events, s.unresolvedTasksForTerminal,
		func(ev taskapp.TerminalEvent, san inboxfollowadapt.Record, ids []string, otherOpen map[string]bool) {
			s.applyInboxTaskEvent(ctx, ev, terminal[ev.TaskID()], san, ids, otherOpen, false)
		})
}

func (s *Service) applyInboxTaskEvent(ctx context.Context, ev taskapp.TerminalEvent, t Todo, san inboxfollowadapt.Record, candidateIDs []string, otherOpen map[string]bool, deliverNow bool) {
	fullCfg, cfgErr := s.inboxConfigFresh(ctx)
	if cfgErr != nil {
		return
	}
	followAcceptedPRs, sight := !ev.IsProgress() && s.inboxSignalsOn(ctx), s.inboxSight(fullCfg.Visibility)
	readable, unknown := map[string]bool{}, map[string]bool{}
	if fullCfg.Agent.Enabled {
		for _, id := range s.inboxLinks().Conversations(candidateIDs) {
			ok, err := s.inboxItemModelAllowed(ctx, id)
			readable[id], unknown[id] = ok && err == nil, err != nil
		}
	}
	writes, ready := s.inboxLinks().Happened(
		inboxlink.NewEvent(ev, t.ID, san, otherOpen, func(openPR string) bool { return followAcceptedPRs && acceptedPRFeedback(t, openPR) }),
		inboxlink.NewRules(sight, fullCfg.Agent, fullCfg.ReplyPolicy, readable, unknown), candidateIDs)
	if len(writes) > 0 {
		failed := s.inbox.SaveWrites(ctx, writes, "its linked task update")
		for _, rr := range ready {
			if deliverNow && !failed[rr.ID()] {
				s.deliverNotes(ctx, rr)
			}
		}
	}
}

func taskAgentsForRecovery(ctx context.Context, s *Service, t Todo, lists machineSessions) ([]proto.Session, bool) {
	agents := s.taskAgentsIn(ctx, t, lists)
	for _, a := range t.Agents {
		if a.Active() && lists[a.MachineID].err != nil {
			return agents, true
		}
		if a.Active() && s.devs != nil {
			if d, ok := s.devs.Summary(a.MachineID); !ok || !d.Reachable {
				return agents, true
			}
		}
	}
	return agents, false
}
func taskRecoverySnapshot(t Todo, agents []proto.Session, readFailed bool) taskapp.TaskRecoverySnapshot {
	supState, hasOwnerWait, waitOn, eligible, observed := taskFollowMeta(t)
	var delAt, extAt, progAt time.Time
	if t.Delivery != nil {
		delAt = t.Delivery.At
	}
	if t.ExternalRun != nil {
		extAt = t.ExternalRun.UpdatedAt
	}
	snap := taskapp.NewTaskRecoverySnapshot(t.DoneAt == nil && !t.Cancelled(), eligible, t.StartError, t.WaitingKind).
		WithRuntime(t.Phase, waitOn, observed, t.RuntimeBlock != nil, t.RuntimeAt).WithDurableTimes(t.ReopenedAt, t.RestoredAt, delAt, extAt)
	expect := 0
	if v := t.Supervision; v != nil {
		expect = v.ExpectMinutes
		if v.Progress != nil {
			progAt = v.Progress.At
		}
		snap = snap.WithSupervision(supState, hasOwnerWait, v.PendingSince, v.FollowedUpAt, progAt, taskapp.CollectMapped(v.Reviews, func(r TaskReview) (time.Time, bool) { return taskapp.MaxTime(r.At, r.OwnerResponseAt), true }))
	}
	return snap.WithAgents(taskapp.CollectMapped(t.Agents, func(a TodoAgent) (time.Time, bool) {
		return a.LinkedAt, a.Active() && a.StartError == ""
	}), agents, readFailed, stallAfter(expect))
}
func reconcileInboxTaskRecovery(ctx context.Context, s *Service, ev taskapp.TerminalEvent) {
	t, ok := loadTodoForTaskEvent(ctx, s, ev.TaskID())
	supState, hasOwnerWait, waitOn, eligible, observed := taskFollowMeta(t)
	if !ok || !taskapp.TaskIsHealthyForFollow(t.DoneAt == nil && !t.Cancelled(), eligible, t.StartError, supState, hasOwnerWait, t.RuntimeBlock != nil, t.WaitingKind, waitOn, observed) {
		return
	}
	cands := s.inboxLinks().Asking(t.ID)[t.ID]
	if len(cands) == 0 {
		return
	}
	if agents, readFailed := taskAgentsForRecovery(ctx, s, t, machineSessions{}); !taskapp.AgentsHealthyForRecovery(agents, readFailed, waitOn, observed) {
		return
	}
	if fullCfg, err := s.inboxConfigFresh(ctx); err == nil {
		sight := s.inboxSight(fullCfg.Visibility)
		taskapp.ReconcileTaskRecovery(ctx, s.store(), ev, true, cands, func(ev taskapp.TerminalEvent, san inboxfollowadapt.Record, ids []string) {
			applyInboxTaskRecovery(ctx, s, inboxlink.NewRecovery(t.ID, san, true, false, ev.EventAt()), sight, ids)
		})
	}
}
func healFollowUpAskTasks(ctx context.Context, s *Service, sight inboxlink.Sight) {
	byTask := s.inboxLinks().Asking("")
	if len(byTask) == 0 {
		return
	}
	now, sessions := time.Now().UTC(), machineSessions{}
	taskapp.ReconcileFollowUpAskTasks(ctx, s.store(), byTask, now, func(taskID string) (string, string, taskapp.TaskRecoverySnapshot, bool) {
		t, ok := s.todoNow(taskID)
		if !ok {
			return "", "", taskapp.TaskRecoverySnapshot{}, false
		}
		agents, readFailed := taskAgentsForRecovery(ctx, s, t, sessions)
		return t.Title, t.InboxItem, taskRecoverySnapshot(t, agents, readFailed), true
	}, func(taskID string, san inboxfollowadapt.Record, ids []string, active bool, progressAt time.Time) {
		applyInboxTaskRecovery(ctx, s, inboxlink.NewRecovery(taskID, san, false, active, progressAt), sight, ids)
	})
}
func applyInboxTaskRecovery(ctx context.Context, s *Service, r inboxlink.Recovery, sight inboxlink.Sight, ids []string) {
	s.inbox.SaveWrites(ctx, s.inboxLinks().Recovered(r, sight, ids), "its linked task recovery")
}

func (s *Service) linkPlannedInbox(ctx context.Context, conversation string, t PlanTask, todo Todo) (keep bool, err error) {
	if t.InboxItem == "" {
		return false, nil
	}
	if todo.InboxItem != "" && todo.InboxItem != t.InboxItem {
		return false, fmt.Errorf("todo %s already belongs to another Inbox item", todo.ID)
	}
	ref, err := s.inboxLinks().Checked(conversation, inboxPlanOf(t))
	if err != nil {
		return false, err
	}
	src, title, rawURL, prov := ref.Parts()
	auth := links.AuthorityExplicit()
	if t.InboxMatch != "" {
		auth = links.AuthorityAutomatic()
	}
	if _, blocked, _, pErr := taskapp.PersistGovernedInboxLink(ctx, s.store(), todo.ID, t.InboxItem, src, title, rawURL, prov,
		links.SourceKindPlan(), auth, links.ConfidenceNone(), time.Now().UTC()); pErr != nil {
		return false, pErr
	} else if blocked {
		return false, fmt.Errorf("inbox_item %q was previously rejected from task %s", t.InboxItem, todo.ID)
	}
	changed := todo.InboxItem != t.InboxItem
	if changed {
		if _, err := s.editTodo(ctx, todo.ID, db.TodoEdit{InboxItem: &t.InboxItem}); err != nil {
			return false, err
		}
	}
	writes, err := s.inboxLinks().Link(conversation, inboxPlanOf(t), todo.ID)
	if err == nil {
		for _, bad := range s.inbox.SaveWrites(ctx, writes, "its planned task link") {
			if bad {
				err = ledger.ErrNotPersisted
			}
		}
		if err != nil && s.inboxLinks().Holds(t.InboxItem, todo.ID) {
			return true, err
		}
	}
	if err != nil && changed {
		if _, undoErr := s.editTodo(ctx, todo.ID, db.TodoEdit{InboxItem: &todo.InboxItem}); undoErr != nil {
			return false, fmt.Errorf("%w (restoring the task source also failed: %v)", err, undoErr)
		}
	}
	return false, err
}

func (s *Service) linkExistingTaskInbox(ctx context.Context, conversation string, source PlanTask, todoID, agentTodoID string, agents []SessionRef) error {
	todo, ok := s.todoNow(todoID)
	if !ok {
		return fmt.Errorf("task %s no longer exists", todoID)
	}
	if err := s.checkExistingTaskInbox(conversation, source, todo); err != nil {
		return err
	}
	agentTodo := todo
	if agentTodoID != todoID {
		agentTodo, ok = s.todoNow(agentTodoID)
		if !ok || !taskOpen(agentTodo) {
			return fmt.Errorf("the receiving task %s is no longer open; its Agent was not linked", agentTodoID)
		}
	}
	activeAgents := make([]SessionRef, 0, len(agents))
	for _, ref := range agents {
		for _, a := range agentTodo.Agents {
			if a.MachineID == ref.MachineID && a.SessionID == ref.SessionID && a.ReleasedAt == nil && a.DismissedAt == nil {
				activeAgents = append(activeAgents, ref)
				break
			}
		}
	}
	if len(agents) > 0 && len(activeAgents) == 0 {
		return fmt.Errorf("the Agent no longer works on task %s; its Inbox item was not linked", agentTodoID)
	}
	ref, err := s.inboxLinks().Free(conversation, inboxPlanOf(source), todo.ID, true)
	if err != nil {
		return err
	}
	src, title, rawURL, prov := ref.Parts()
	auth := links.AuthorityExplicit()
	if source.InboxMatch != "" {
		auth = links.AuthorityAutomatic()
	}
	if _, blocked, _, err := taskapp.PersistGovernedInboxLink(ctx, s.store(), todo.ID, source.InboxItem, src, title, rawURL, prov,
		links.SourceKindPlan(), auth, links.ConfidenceNone(), time.Now().UTC()); err != nil {
		return err
	} else if blocked {
		return fmt.Errorf("inbox_item %q was previously rejected from task %s", source.InboxItem, todo.ID)
	}
	w, err := s.inboxLinks().Join(conversation, inboxPlanOf(source), todo.ID, todo.Title, activeAgents)
	if w == nil || err != nil {
		return err
	}
	if s.inbox.SaveWrites(ctx, []*ledger.Write{w}, "its existing task and Agent links")[source.InboxItem] {
		return ledger.ErrNotPersisted
	}
	return nil
}

// matchInboxTaskURL finds a unique deterministic URL/repository task match for one open item.
func (s *Service) matchInboxTaskURL(ctx context.Context, target *record.InboxItem) string {
	s.todos.mu.RLock()
	tasks := taskapp.CollectMapValues(s.todos.todos, func(_ string, t *Todo) (Todo, bool) {
		if t.Cancelled() || t.DoneAt != nil || isAskTodo(t.ID) {
			return Todo{}, false
		}
		return copyTodoLocked(t), true
	})
	s.todos.mu.RUnlock()
	if len(tasks) == 0 {
		return ""
	}
	idx := taskapp.NewInboxTaskIndex()
	repos := s.loadOpenTodoRepositories(ctx, taskapp.CollectMapped(tasks, func(t Todo) (string, bool) { return t.ID, true }))
	for _, t := range tasks {
		idx.Add(matchTaskOf(t), repos[t.ID])
	}
	return idx.Match(s.inboxLinks().Matching(target))
}

func inboxTaskTermHandover(s *Service) (func(context.Context) (int, []byte, error), func(context.Context, int, []byte) error) {
	return s.inbox.taskTerm.HandoverSnapshot, s.inbox.taskTerm.HandoverRestore
}

func inboxReplayRestoredTaskEvents(s *Service) {
	s.inbox.taskTerm.ReplayRestored(s.notifyInboxTaskEvent)
}
