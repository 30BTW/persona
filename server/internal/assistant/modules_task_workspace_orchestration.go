package assistant

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/todo/conflict"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

type workspaceOrchestrationPort struct{ s *Service }

func (p briefTodoPort) WorkspaceOrchestration() modapi.WorkspaceOrchestrationPort {
	return workspaceOrchestrationPort{s: p.s}
}

func (p workspaceOrchestrationPort) CheckTarget(w http.ResponseWriter, r *http.Request) bool {
	return p.s.settingsTarget(w, r, r.Method != http.MethodGet && r.Method != http.MethodHead)
}

func (p workspaceOrchestrationPort) WriteError(w http.ResponseWriter, err error) {
	var badReorganization reorganizeBadRequestError
	switch {
	case errors.Is(err, modapi.ErrWorkspaceParentRequired):
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-todos.workspace_parent_required"))
	case errors.As(err, &badReorganization):
		apierr.Write(w, http.StatusBadRequest, err)
	default:
		writeTopologyError(w, err)
	}
}

func (p workspaceOrchestrationPort) Hierarchy(ctx context.Context, task modapi.WorkspaceTaskID) (modapi.WorkspaceHierarchy, error) {
	s := p.s
	if _, err := s.loadTodoInventory(ctx); err != nil {
		return modapi.WorkspaceHierarchy{}, p.readError(err)
	}
	id := strings.TrimSpace(task.String())
	parent, rows, ids := s.todos.workspaceHierarchyRows(id)
	if ids == nil {
		return modapi.WorkspaceHierarchy{}, db.ErrTodoNotFound
	}
	out := modapi.WorkspaceHierarchy{
		WorkspaceHierarchyLink: workspaceHierarchyLink(id, parent),
		Children:               make([]modapi.WorkspaceTaskID, 0, len(rows)-1),
	}
	if len(rows) == 1 {
		return out, nil
	}
	cfg, _ := s.settingsLastGood(ctx)
	rows, err := s.hydrateTodoReadRows(ctx, rows, false, false, ids, zoneOf(cfg.Timezone))
	if err != nil {
		return modapi.WorkspaceHierarchy{}, p.readError(err)
	}
	// VisitReadRows clears Steps in visitOwn, so projecting the neighborhood gives projected.tasks
	// the same per-task Core summaries as GET /api/v1/tasks.
	projected := s.projectTodoReads(ctx, rows, s.todoViewNow(), s.todoSupersededFor(rows, s.todoViewNow()), cfg, true, false)
	if projected.err != nil {
		return modapi.WorkspaceHierarchy{}, p.readError(projected.err)
	}
	for i, row := range rows {
		summary := &projected.tasks[i].summary
		if row.ID == parent && row.ID != id {
			out.Parent = summary
		}
		if row.PartOf == id && row.ID != id {
			out.ChildItems = append(out.ChildItems, *summary)
		}
	}
	slices.SortFunc(out.ChildItems, func(a, b assistantwire.TaskSummary) int { return cmp.Compare(a.ID, b.ID) })
	for _, child := range out.ChildItems {
		out.Children = append(out.Children, child.ID)
	}
	return out, nil
}

func (b *todoBook) workspaceHierarchyRows(id string) (string, []listedTodo, map[string]bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	task := b.todos[id]
	if task == nil {
		return "", nil, nil
	}
	ids := b.todoNeighborIDsLocked(task)
	return task.PartOf, b.copyTodoReadRowsLocked(ids), ids
}

func (p workspaceOrchestrationPort) SetParent(ctx context.Context, task, parent modapi.WorkspaceTaskID) (modapi.WorkspaceHierarchyLink, error) {
	if err := p.s.ensureTodosLoaded(ctx); err != nil {
		return modapi.WorkspaceHierarchyLink{}, errTodosUnavailable
	}
	partOf := parent.String()
	out, err := p.s.reorganizeTodos(ctx, todoReorganizeRequest{IDs: []string{task.String()}, PartOf: &partOf})
	if err != nil {
		return modapi.WorkspaceHierarchyLink{}, err
	}
	updated := out.Updated[0]
	return workspaceHierarchyLink(updated.ID, updated.PartOf), nil
}

func workspaceHierarchyLink(task, parent string) modapi.WorkspaceHierarchyLink {
	return modapi.WorkspaceHierarchyLink{TaskID: modapi.WorkspaceTaskID(task), PartOf: modapi.WorkspaceTaskID(parent)}
}

func (p workspaceOrchestrationPort) SplitTask(ctx context.Context, task modapi.WorkspaceTaskID, in modapi.WorkspaceSplitRequest) (modapi.WorkspaceSplitResult, error) {
	children := make([]todoSplitChildInput, len(in.Children))
	for i, child := range in.Children {
		children[i] = todoSplitChildInput{
			Title: string(child.Title), Notes: child.Notes, Priority: string(child.Priority), AfterIndices: child.AfterIndices,
			After: workspaceIDs[string](child.After), MoveBlockerIDs: workspaceIDs[string](child.MoveBlockerIDs), CopyRepoLinks: child.CopyRepoLinks,
		}
	}
	out, err := p.s.splitTodoTopology(ctx, task.String(), todoSplitRequest{Children: children})
	if err != nil {
		return modapi.WorkspaceSplitResult{}, err
	}
	result := modapi.WorkspaceSplitResult{
		SourceID: modapi.WorkspaceTaskID(out.SourceID), MovedBlockers: out.MovedBlockers,
		Children: make([]assistantwire.WorkspaceSplitChildResult, len(out.Children)),
	}
	for i, child := range out.Children {
		result.Children[i] = assistantwire.WorkspaceSplitChildResult{
			ID: modapi.WorkspaceTaskID(child.ID), Title: assistantwire.TaskTitle(child.Title),
			After: workspaceIDs[modapi.WorkspaceTaskID](child.After),
		}
	}
	return result, nil
}

func (p workspaceOrchestrationPort) MergeTasks(ctx context.Context, target modapi.WorkspaceTaskID, in modapi.WorkspaceMergeRequest) (modapi.WorkspaceMergeResult, error) {
	out, err := p.s.mergeTodoTopology(ctx, target.String(), todoMergeRequest{
		SourceID: in.SourceID.String(), ForceWithActiveAgent: in.ForceWithActiveAgent,
	})
	return modapi.WorkspaceMergeResult{
		TargetID: modapi.WorkspaceTaskID(out.TargetID), SourceID: modapi.WorkspaceTaskID(out.SourceID),
		ReparentedChildren:  workspaceIDs[modapi.WorkspaceTaskID](out.ReparentedChildren),
		TransferredBlockers: out.TransferredBlockers, TransferredLinks: out.TransferredLinks,
	}, err
}

func (p workspaceOrchestrationPort) WriteConflicts(ctx context.Context, task modapi.WorkspaceTaskID) (modapi.WorkspaceWriteConflicts, error) {
	if _, err := p.s.loadTodoInventory(ctx); err != nil {
		return modapi.WorkspaceWriteConflicts{}, p.readError(err)
	}
	open, err := p.s.readOpenWriteScopes(ctx)
	if err != nil {
		return modapi.WorkspaceWriteConflicts{}, p.readError(err)
	}
	scopes := make([]conflict.TaskScope, 0, len(open))
	for _, assignment := range open {
		scopes = append(scopes, assignment.scope)
	}
	id := strings.TrimSpace(task.String())
	pairs := conflict.Detect(scopes)
	out := modapi.WorkspaceWriteConflicts{Conflicts: make([]assistantwire.WorkspaceWriteConflict, 0, len(pairs))}
	for _, pair := range pairs {
		if id != "" && pair.TodoA != id && pair.TodoB != id {
			continue
		}
		out.Conflicts = append(out.Conflicts, assistantwire.WorkspaceWriteConflict{
			TaskA: modapi.WorkspaceTaskID(pair.TodoA), TaskB: modapi.WorkspaceTaskID(pair.TodoB), RepoKey: pair.RepoKey,
			Layer: assistantwire.WorkspaceConflictLayer(pair.Layer), Action: assistantwire.WorkspaceConflictAction(pair.Action),
			StaticOverlaps: pair.StaticOverlaps, RuntimeFiles: pair.RuntimeFiles,
		})
	}
	return out, nil
}

func (p workspaceOrchestrationPort) MergeTrain(ctx context.Context) (modapi.WorkspaceMergeTrain, error) {
	snapshot, err := p.s.projectMergeTrain(ctx)
	if err != nil {
		return modapi.WorkspaceMergeTrain{}, p.readError(err)
	}
	return buildMergeTrainSnapshotResponse(snapshot, nil), nil
}

func (p workspaceOrchestrationPort) readError(err error) error {
	p.s.logf("workspace orchestration read: %v", err)
	return errTodosUnavailable
}

func workspaceIDs[To, From ~string](ids []From) []To {
	out := make([]To, len(ids))
	for i, id := range ids {
		out[i] = To(id)
	}
	return out
}
