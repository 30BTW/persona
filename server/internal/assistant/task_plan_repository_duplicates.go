package assistant

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/custody"
	"github.com/nwverse/persona/server/internal/assistant/dispatchmatch"
	"github.com/nwverse/persona/server/internal/assistant/duphints"
	placementrank "github.com/nwverse/persona/server/internal/assistant/placement"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// TaskDistinctFrom explains why a new task is separate from an existing to-do
// whose repository links it references. The declaration stays in its brief.
type TaskDistinctFrom struct {
	TodoID string `json:"todo_id"`
	Reason string `json:"reason"`
}

func planRepositoryReferences(t PlanTask) (map[string]bool, error) {
	return repository.PlanReferences(t.Title + "\n" + t.Goal + "\n" + t.Prompt)
}

func (s *Service) previewPlanParents(ctx context.Context, machine, self string, tasks []PlanTask) (string, error) {
	return dispatchmatch.PreviewPlanParents(len(tasks),
		func(i int) (string, string, string) { return tasks[i].ReuseTodo, tasks[i].Continues, tasks[i].PartOf },
		func(i int) (map[string]bool, error) { return planRepositoryReferences(tasks[i]) },
		func(refs []map[string]bool, needsLinks bool, result []assistantwire.ParentPreview) error {
			return s.findPlanParents(ctx, machine, self, tasks, refs, needsLinks, result)
		})
}

func (s *Service) findPlanParents(ctx context.Context, machine, self string, tasks []PlanTask, refs []map[string]bool, needsLinks bool, result []assistantwire.ParentPreview) error {
	if self == "" {
		return nil
	}
	now, wantParents := time.Now(), slices.ContainsFunc(refs, func(r map[string]bool) bool { return r != nil })
	current, _ := s.todoOfSession(ctx, machine, self)
	isHost, isLeader := s.hostDirs(ctx), s.supervisionRoleOf(ctx, self).IsLeader()
	book, parents, openAgents, latestDone := map[string]Todo{}, map[string]string{}, map[[2]string]bool{}, map[[2]string]time.Time{}
	var matchIDs []string
	var recentTodos []Todo
	s.todos.mu.RLock()
	for key, tid := range s.todos.activeBySession {
		if t := s.todos.todos[tid]; t != nil && (t.DoneAt == nil || t.followUpStartFailed()) {
			openAgents[key] = true
		}
	}
	for id, todo := range s.todos.todos {
		if todo.DoneAt != nil && !todo.failedStart() {
			for _, a := range todo.Agents {
				if a.DismissedAt == nil && a.StartError == "" && a.MachineID != "" && a.SessionID != "" {
					if key := [2]string{a.MachineID, a.SessionID}; todo.DoneAt.After(latestDone[key]) {
						latestDone[key] = *todo.DoneAt
					}
				}
			}
		}
		if todo.Cancelled() {
			continue
		}
		sup := supervisorOf(*todo)
		owned := id == current.ID || todo.Origin == self || sup == self || (sup == "" && todo.DirectionID == self && isLeader)
		if owned || (todo.Origin == "" && sup == "" && todo.DirectionID == "") {
			book[id], parents[id] = copyTodoLocked(todo), todo.PartOf
		}
		if owned {
			matchIDs = append(matchIDs, id)
			if todo.DoneAt != nil && !todo.failedStart() && todo.Supervision != nil && todo.Supervision.state(*todo) == reviewAccepted && now.Sub(*todo.DoneAt) <= dispatchRecentClose {
				recentTodos = append(recentTodos, book[id])
			}
		}
	}
	s.todos.mu.RUnlock()
	slices.Sort(matchIDs)
	var request *BriefRequest
	var selected map[string]bool
	var batch map[string]*taskBrief
	if wantParents {
		if request = s.briefOrigin(ctx, machine, self).Request; request != nil && request.MessageID != "" && request.Conversation != "" {
			links := s.briefLinksNow()
			selected = records.ConversationTodos(matchIDs, current.ID, request.Conversation, links.Of, links.Convs)
			var err error
			if batch, err = links.history.Batch(ctx, &s.tbriefs.mu, links.hot, links.Of, selected); err != nil {
				return err
			}
		}
	}
	var recList []dispatchmatch.RecentTodoRecord
	if len(recentTodos) > 0 {
		stages := s.todoStages(ctx)
		for _, todo := range recentTodos {
			var links []dispatchmatch.RecentAgentLink
			for _, a := range todo.Agents {
				if a.DismissedAt == nil && a.StartError == "" {
					links = append(links, dispatchmatch.NewRecentAgentLink(a.MachineID, a.SessionID, a.Cwd, a.LinkedAt))
				}
			}
			recList = append(recList, dispatchmatch.NewRecentTodoRecord(wireids.TodoID(todo.ID), todo.Title, *todo.DoneAt, stages[todo.ID].Readonly, links))
		}
	}
	return dispatchmatch.RunParentPreview(len(tasks), refs, dispatchmatch.NewParentPreviewHost(
		wantParents, needsLinks, current.ID, matchIDs, parents,
		func(id string) string { return book[id].Title },
		func(id string) bool { return book[id].DoneAt != nil },
		func(id string) []string { l, _ := s.savedPlanRepositoryLinks(ctx, id); return l },
		func(id string) string {
			if id == current.ID {
				return "Source session is bound to this open task."
			}
			if selected[id] {
				if brief, ok := s.briefFrom(id, batch); ok && brief.Request != nil && brief.Request.Conversation == request.Conversation && brief.Request.MessageID == request.MessageID {
					return "Task brief cites the same owner message."
				}
			}
			return ""
		},
		func(i int, root string) bool { return slices.Contains(cleanIDs(tasks[i].After), root) },
		func(i int, id string) (bool, bool) {
			t := book[id]
			return duphints.SimilarTodoTitle(dupTask(tasks[i]), dupTodo(&t), isHost)
		},
		recList,
		func(ids []string) (map[string]bool, error) {
			v, err := s.todoVerdictsReadFor(ctx, ids, nil, nil, func(p sceneuse.TrackPolicy) bool { return p.DeniesMainRead() })
			out := make(map[string]bool, len(v))
			for id, verdict := range v {
				out[id] = verdict == todoShown
			}
			return out, err
		},
		func() []dispatchmatch.RecentWorkerTask {
			out := make([]dispatchmatch.RecentWorkerTask, len(tasks))
			for i, t := range tasks {
				mode, dir := dispatchmatch.EffectiveWorkspaceDir(t.Cwd, t.Workspace)
				agy := ""
				if t.AgyMode != nil {
					agy = *t.AgyMode
				}
				bc, err := t.BoundaryConstraints.Normalize()
				if err != nil {
					continue
				}
				var tier *assistantwire.ModelTier
				if strings.TrimSpace(t.Tier) != "" {
					if _, rt, found, err := s.models().RolePolicy(ctx, t.Tier); err == nil && found {
						tier = &rt
					}
				}
				out[i] = dispatchmatch.NewRecentWorkerTask(placementrank.NormalizeAutoMachine(t.Machine), dir, mode, t.ReuseTodo, t.Continues).
					WithLifecycle(t.Role, t.TaskType, t.OwnerStep, t.Pool, agy, len(cleanIDs(t.After)), t.RolePipeline != nil && t.RolePipeline.Enabled, t.DelegatedReadScopes != nil).
					WithExecution(t.Readonly, t.Runtime, t.Launcher, t.Channel, t.Model, t.Host, t.Permission, t.Capability, bc).
					WithPlacement(t.PlacementConstraints).WithTier(t.Tier, tier)
			}
			return out
		},
		func() dispatchmatch.RecentWorkerProbe {
			devs, hubID, callerSpace := s.devices(ctx), s.settings(ctx).MachineID, s.agentCallerSpace(ctx, machine, self)
			return dispatchmatch.NewRecentWorkerProbe(openAgents, latestDone,
				func(mid string) (Device, bool) {
					if d, ok := machineNamed(devs, mid); ok {
						return d, true
					}
					return machineNamed(devs, s.canonical(mid))
				},
				func(d Device) bool { return d.Kind == "local" || d.ID == hubID },
				func(mid string) []proto.Session { l, _ := s.sessions(ctx, mid); return l }, sessionNamesID,
				func(d Device, sess proto.Session) bool {
					ts := runSpace(sess)
					if ts != "" && ts != callerSpace && s.trackPolicy(ctx, ts).DeniesMainRead() {
						return false
					}
					if ts != callerSpace && !s.custodyAuthorize(ctx, machine, self, d.ID, sess.SessionID, ts, custody.ActionSend()).Allows() {
						return false
					}
					return s.outboundGate().WorkspaceSend(ctx, machine, self, d.ID, sess.SessionID) &&
						s.externalSessionRefusal(ctx, self, d, sess) == nil && s.leadTakeAllowed(ctx, self, d, sess) == nil
				},
				func(mid, sid string) *proto.BoundaryConstraints { return s.sessionBoundaryConstraints(ctx, mid, sid) },
				contextFull, stoppedAgent, isHost, func(a, b string) bool { return s.samePlanScopeMachine(ctx, a, b) })
		},
		func() time.Time { return now }, dispatchRecentClose,
	), result)
}

// checkPlanRepositoryDuplicates uses saved associations only, never the legacy
// import-on-read path, title similarity, agent activity or bare issue numbers.
func (s *Service) checkPlanRepositoryDuplicates(ctx context.Context, tasks []PlanTask) error {
	_, err := s.checkPlanRepositoryDuplicatesForPolicy(ctx, tasks, false)
	return err
}

func (s *Service) checkPlanRepositoryDuplicatesForPolicy(ctx context.Context, tasks []PlanTask, modelLed bool) ([]string, error) {
	warnings, conflicts, err := s.scanPlanRepositoryDuplicates(ctx, tasks, nil, modelLed, false)
	if err != nil {
		return nil, err
	}
	if len(conflicts) > 0 {
		return nil, conflicts[0].err
	}
	return warnings, nil
}

func (s *Service) checkPlanRepositoryDuplicatesAll(ctx context.Context, tasks []PlanTask, skip map[int]bool, modelLed bool) ([]planOverlapConflict, []string, error) {
	warnings, conflicts, err := s.scanPlanRepositoryDuplicates(ctx, tasks, skip, modelLed, true)
	return conflicts, warnings, err
}

func (s *Service) scanPlanRepositoryDuplicates(ctx context.Context, tasks []PlanTask, skip map[int]bool, modelLed, collectAll bool) ([]string, []planOverlapConflict, error) {
	var warnings []string
	var foundConflicts []planOverlapConflict
	var openTodos []Todo
	var linked []dispatchmatch.LinkedRepoTodo
	loaded := false
	for i := range tasks {
		t := &tasks[i]
		if (skip != nil && skip[i]) || t.Skipped {
			continue
		}
		refs, err := planRepositoryReferences(*t)
		if err != nil {
			return nil, nil, fmt.Errorf("task %d: %w", i+1, err)
		}
		if strings.TrimSpace(t.Continues) != "" || t.ReuseTodo != "" {
			if len(t.DistinctFrom) != 0 {
				return nil, nil, fmt.Errorf("task %d: distinct_from is only for new tasks without continues or todo_id", i+1)
			}
			continue
		}
		distinct, err := dispatchmatch.NormalizeDistinctReasons(i+1, len(t.DistinctFrom),
			func(j int) (string, string) { return t.DistinctFrom[j].TodoID, t.DistinctFrom[j].Reason },
			func(j int, id, reason string) { t.DistinctFrom[j].TodoID, t.DistinctFrom[j].Reason = id, reason })
		if err != nil {
			return nil, nil, err
		}
		if len(refs) == 0 {
			continue
		}
		if !loaded {
			s.todos.mu.RLock()
			for _, todo := range s.todos.todos {
				if todo.DoneAt == nil && !todo.Cancelled() {
					openTodos = append(openTodos, copyTodoLocked(todo))
				}
			}
			s.todos.mu.RUnlock()
			slices.SortFunc(openTodos, func(a, b Todo) int { return strings.Compare(a.ID, b.ID) })
			for _, todo := range openTodos {
				links, err := s.savedPlanRepositoryLinks(ctx, todo.ID)
				if err != nil {
					return nil, nil, fmt.Errorf("task %d: %w; nothing was dispatched", i+1, err)
				}
				linked = append(linked, dispatchmatch.NewLinkedRepoTodo(todo.ID, todo.Title, links))
			}
			loaded = true
		}
		conflicts, firstIdx, extraConflictIDs := dispatchmatch.MatchRepositoryDuplicates(linked, refs, distinct)
		if len(conflicts) == 0 {
			continue
		}
		if modelLed {
			for _, c := range conflicts {
				if !slices.Contains(t.RepositoryDuplicateWarnings, c) {
					t.RepositoryDuplicateWarnings = append(t.RepositoryDuplicateWarnings, c)
				}
			}
			warnings = append(warnings, dispatchmatch.FormatRepositoryDuplicateWarning(i+1, t.Title, conflicts))
			continue
		}
		firstConflict := openTodos[firstIdx]
		ovErr := dispatchOverlap{
			error: dispatchmatch.FormatRepositoryDuplicateRefusal(i+1, t.Title, conflicts), todoID: firstConflict.ID,
			todoTitle: firstConflict.Title, taskIndex: i, certainty: assistantwire.PlanOverlapCertaintySuspected, todoState: s.todoOverlapState(ctx, firstConflict),
		}
		conflict := planOverlapConflict{
			taskIndex: i, certainty: assistantwire.PlanOverlapCertaintySuspected, todo: wireids.TodoID(firstConflict.ID),
			extraTodos: extraConflictIDs, todoTitle: firstConflict.Title, todoURL: s.planOverlapTodoURL(ctx, firstConflict.ID),
			todoState: ovErr.todoState, err: ovErr,
		}
		if !collectAll {
			return nil, []planOverlapConflict{conflict}, nil
		}
		foundConflicts = append(foundConflicts, conflict)
	}
	return warnings, foundConflicts, nil
}

func (s *Service) savedPlanRepositoryLinks(ctx context.Context, id string) ([]string, error) {
	st, ok := s.store().(todoRepositoryStore)
	if !ok {
		return nil, errors.New("repository links are unavailable")
	}
	set, err := st.TodoRepositories(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("read repository links for to-do %s: %w", id, err)
	}
	var links []string
	for _, repo := range set.Repositories {
		for _, link := range repo.Links {
			links = append(links, link.CanonicalURL)
		}
	}
	return links, nil
}
