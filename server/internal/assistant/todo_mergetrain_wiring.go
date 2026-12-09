package assistant

import (
	"context"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/todo/mergetrain"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type mergeTrainTiming struct {
	QueuedAt time.Time `json:"queued_at"`
	LeftAt   time.Time `json:"left_at,omitzero"`
}

// noteMergeTrainObservation keeps first-observed and terminal times for the legacy read endpoint.
func (st *todoStage) noteMergeTrainObservation(status TodoPRStatus, previous *TodoPRStatus, now time.Time) {
	_, _, prURL, ok := mergetrain.ParsePRURL(status.URL)
	if !ok {
		return
	}
	timing := st.MergeTrain[prURL]
	switch status.State {
	case "open":
		if !timing.QueuedAt.IsZero() && timing.LeftAt.IsZero() {
			return
		}
		timing = mergeTrainTiming{QueuedAt: now}
		if previous != nil && previous.State == "open" && !previous.CheckedAt.IsZero() {
			timing.QueuedAt = previous.CheckedAt
		}
	case "merged", "closed":
		if timing.QueuedAt.IsZero() && previous != nil && previous.State == "open" {
			timing.QueuedAt = previous.CheckedAt
		}
		if timing.QueuedAt.IsZero() || !timing.LeftAt.IsZero() {
			return
		}
		timing.LeftAt = now
	default:
		return
	}
	st.MergeTrain = maps.Clone(st.MergeTrain)
	if st.MergeTrain == nil {
		st.MergeTrain = make(map[string]mergeTrainTiming)
	}
	st.MergeTrain[prURL] = timing
}

func (st *todoStage) pruneMergeTrain() {
	if len(st.MergeTrain) == 0 {
		return
	}
	kept := make(map[string]bool, len(st.PRs)+1)
	for _, ref := range append([]string{st.PR}, st.PRs...) {
		if _, _, url, ok := mergetrain.ParsePRURL(ref); ok {
			kept[url] = true
		}
	}
	st.MergeTrain = maps.Clone(st.MergeTrain)
	maps.DeleteFunc(st.MergeTrain, func(url string, _ mergeTrainTiming) bool { return !kept[url] })
}

func (s *Service) readMergeTrain(ctx context.Context) (mergetrain.Snapshot, error) {
	return s.projectMergeTrain(ctx)
}

func (s *Service) projectMergeTrain(ctx context.Context) (mergetrain.Snapshot, error) {
	if _, err := s.loadTodoInventory(ctx); err != nil {
		return mergetrain.Snapshot{}, err
	}

	s.todos.mu.RLock()
	var todos []Todo
	for _, todo := range s.todos.todos {
		if todo.DoneAt == nil && !todo.Cancelled() && (todo.PRStatus != nil || len(todo.OtherPRs) > 0) {
			todos = append(todos, copyTodoLocked(todo))
		}
	}
	s.todos.mu.RUnlock()

	exclusions, err := s.mergeTrainPRExclusions(ctx, todos)
	if err != nil {
		return mergetrain.Snapshot{}, err
	}
	var entries []mergetrain.Entry
	for _, todo := range todos {
		entries = append(entries, mergeTrainTaskEntries(todo, exclusions[todo.ID])...)
	}
	return mergetrain.Project(entries), nil
}

func (s *Service) mergeTrainPRExclusions(ctx context.Context, todos []Todo) (map[string]map[string]bool, error) {
	out := make(map[string]map[string]bool)
	if len(todos) == 0 {
		return out, nil
	}
	if batch, ok := s.store().(todoRepositoryBatchStore); ok {
		ids := make([]string, 0, len(todos))
		for _, t := range todos {
			ids = append(ids, t.ID)
		}
		bindings, err := batch.ListTodoRepositories(ctx, ids)
		if err != nil {
			return nil, err
		}
		for id, rows := range bindings {
			out[id] = nonDeliveryPRKeys(rows)
		}
		return out, nil
	}
	if _, ok := s.store().(todoRepositoryStore); ok {
		for _, t := range todos {
			rows, err := s.todoRepositoryBindings(ctx, t.ID)
			if err != nil {
				return nil, err
			}
			out[t.ID] = nonDeliveryPRKeys(rows)
		}
	}
	return out, nil
}

func mergeTrainTaskEntries(todo Todo, excluded map[string]bool) []mergetrain.Entry {
	var entries []mergetrain.Entry
	add := func(status TodoPRStatus) {
		if status.State != "open" || excluded[normalizePRKey(status.URL)] {
			return
		}
		repo, number, pr, ok := mergetrain.ParsePRURL(status.URL)
		if !ok {
			return
		}
		queuedAt := todo.mergeTrain[pr].QueuedAt
		if queuedAt.IsZero() {
			queuedAt = status.CheckedAt
			if queuedAt.IsZero() {
				queuedAt = todo.CreatedAt
			}
		}
		entries = append(entries, mergetrain.Entry{TodoID: todo.ID, RepoKey: repo, PRNumber: number, PRURL: pr, QueuedAt: queuedAt,
			Approved:    strings.EqualFold(status.Review, "approved") && !status.Draft,
			ChecksGreen: strings.EqualFold(status.Checks, "success") && !status.Draft && !status.Conflicts,
			Conflicts:   status.Conflicts, HeadOID: status.HeadOID, CheckedAt: status.CheckedAt})
	}
	if todo.PRStatus != nil {
		add(*todo.PRStatus)
	}
	for _, status := range todo.OtherPRs {
		add(status)
	}
	return entries
}

func mergeTrainItemView(e mergetrain.Entry, pos int) assistantwire.MergeTrainQueueItem {
	policy := assistantwire.MergeTrainHumanReviewRequired
	if e.Approved {
		policy = assistantwire.MergeTrainApproved
	}
	return assistantwire.MergeTrainQueueItem{
		TodoID:    assistantwire.TaskID(e.TodoID),
		PRNumber:  e.PRNumber,
		PRURL:     e.PRURL,
		State:     assistantwire.MergeTrainState(e.State),
		Policy:    policy,
		Approved:  e.Approved,
		Position:  pos,
		Conflicts: e.Conflicts,
		HeadOID:   assistantwire.MergeTrainHeadOID(e.HeadOID),
		CheckedAt: e.CheckedAt,
	}
}

func buildMergeTrainSnapshotResponse(snap mergetrain.Snapshot, hidden map[string]bool) assistantwire.MergeTrainSnapshot {
	resp := assistantwire.MergeTrainSnapshot{
		Repos:  make([]assistantwire.MergeTrainRepoQueue, 0, len(snap.Repos)),
		ByTodo: make(map[assistantwire.TaskID]assistantwire.MergeTrainTodoBadge),
	}
	addBadge := func(todoID assistantwire.TaskID, next assistantwire.MergeTrainTodoBadge) {
		current, exists := resp.ByTodo[todoID]
		if !exists || next.Position < current.Position {
			resp.ByTodo[todoID] = next
		}
	}
	for _, rs := range snap.Repos {
		rv := assistantwire.MergeTrainRepoQueue{
			RepoKey: rs.RepoKey,
			Queue:   make([]assistantwire.MergeTrainQueueItem, 0, len(rs.Queue)),
		}
		if rs.Head != nil && !hidden[rs.Head.TodoID] {
			item := mergeTrainItemView(*rs.Head, 1)
			rv.Head = &item
			addBadge(item.TodoID, assistantwire.MergeTrainTodoBadge{
				RepoKey:  rs.RepoKey,
				Position: 1,
				State:    item.State,
			})
		}
		basePos := 1
		if rs.Head != nil {
			basePos = 2
		}
		for i, e := range rs.Queue {
			if hidden[e.TodoID] {
				continue
			}
			pos := basePos + i
			aheadURL := ""
			if i == 0 {
				if rs.Head != nil && !hidden[rs.Head.TodoID] {
					aheadURL = rs.Head.PRURL
				}
			} else if !hidden[rs.Queue[i-1].TodoID] {
				aheadURL = rs.Queue[i-1].PRURL
			}
			item := mergeTrainItemView(e, pos)
			rv.Queue = append(rv.Queue, item)
			addBadge(item.TodoID, assistantwire.MergeTrainTodoBadge{
				RepoKey:    rs.RepoKey,
				Position:   pos,
				AheadPRURL: aheadURL,
				State:      item.State,
			})
		}
		if rv.Head != nil || len(rv.Queue) > 0 {
			resp.Repos = append(resp.Repos, rv)
		}
	}
	return resp
}

// todoMergeTrainRoutes serves the legacy queue view using observed forge facts.
func (s *Service) todoMergeTrainRoutes() {
	s.handle("GET /api/v1/todos/mergetrain", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		snap, err := s.readMergeTrain(ctx)
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		var hidden map[string]bool
		if r.Header.Get(RoleHeader) == roleExtension {
			if err := s.ensureTodosLoaded(ctx); err != nil {
				apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
				return
			}
			var ids []string
			for _, rs := range snap.Repos {
				if rs.Head != nil {
					ids = append(ids, rs.Head.TodoID)
				}
				for _, e := range rs.Queue {
					ids = append(ids, e.TodoID)
				}
			}
			if len(ids) > 0 {
				hidden = s.todosHidden(ctx, ids, nil)
			}
		}
		apierr.WriteJSON(w, buildMergeTrainSnapshotResponse(snap, hidden))
	})
}
