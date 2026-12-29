package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/workspace"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

type workspaceRead struct {
	rows []listedTodo
	todoProjection
	directions   map[string]string
	now          time.Time
	foldChildren bool
}

func (port briefTodoPort) readWorkspaceRows(ctx context.Context) (workspaceRead, error) {
	s := port.s
	cfg := s.todoListSettings(ctx)
	cfg.TasksKernel = labsPreference{state: labsOn}
	ctx = db.WithTerminalHeaders(records.WithHeaderOnly(ctx))
	rows, err := s.collectTodoReadRows(ctx, false, false, nil, zoneOf(cfg.Timezone))
	if err != nil {
		return workspaceRead{}, err
	}
	now := s.viewBook.Now()
	p := s.viewedWithSettings(ctx, rows, now, cfg)
	if p.err != nil {
		return workspaceRead{}, p.err
	}
	directions := s.todoDirectionLabels(ctx, cfg)
	observeTodoListInput(ctx, directions, func(ctx context.Context) map[string]string { return s.todoDirectionLabels(ctx, cfg) })
	s.observeTodoDirectionAliases(ctx, rows)
	// Resolve inherited directions with the full hierarchy before applying filters.
	s.populateTodoEffectiveDirections(rows, directions)
	for i, task := range p.tasks {
		if p.facts[i].Canonical == nil {
			applyWorkspaceTerminalSection(&rows[i], task.summary.Phase)
		}
	}
	return workspaceRead{rows, p, directions, now, cfg.todosV2FoldChildrenOn()}, nil
}

func applyWorkspaceTerminalSection(row *listedTodo, phase assistantwire.CoreTaskPhase) {
	terminal := assistantwire.TodoBoardSectionKey(phase)
	// Keep the v2 sort order for rows already in the correct terminal bucket.
	if section, _ := classifyBoardSection(*row); workspace.ClosedSection(terminal) && section != terminal {
		row.stateSection = string(terminal)
	}
}

// WorkspaceBoardRevision computes a lightweight revision key without building the board.
func (port briefTodoPort) WorkspaceBoardRevision(ctx context.Context, query modapi.WorkspaceBoardQuery) (string, error) {
	s := port.s
	views, known := s.viewBook.Views()
	_, _, stale := s.viewBook.TaskFingerprints(&s.revision, 0)
	if query.StaleAfter != 0 || !known || stale {
		return "", nil
	}
	cfg := s.todoListSettings(ctx)
	return workspace.BoardRevisionDigest(ctx, s.todoListSource(ctx).WithTaskChanges(s.revision.Writes(), s.viewBook.Moves()),
		s.revision.Instance(), s.viewBook.Now(), zoneOf(cfg.Timezone), todoRevisionPrefsOf(cfg), s.todoDirectionLabels(ctx, cfg), views)
}

func (port briefTodoPort) WorkspaceBoard(ctx context.Context, query modapi.WorkspaceBoardQuery) (*modapi.WorkspaceBoard, error) {
	key, _ := json.Marshal(query)
	return port.s.todoListResponses.board.Read(todolist.WithRunDeadline(ctx), port.s.todoListSource(ctx), string(key), func(ctx context.Context) (*modapi.WorkspaceBoard, error) {
		return port.buildWorkspaceBoard(ctx, query)
	})
}

func (port briefTodoPort) buildWorkspaceBoard(ctx context.Context, query modapi.WorkspaceBoardQuery) (*modapi.WorkspaceBoard, error) {
	read, err := port.readWorkspaceRows(ctx)
	if err != nil {
		return nil, err
	}
	matches := taskapp.WorkspaceBoardFilter(query)
	matched := read.rows[:0]
	filtered := todoProjection{repos: read.repos}
	for i, row := range read.rows {
		if !read.tasks[i].listed || !matches(modapi.WorkspaceDirectionID(row.EffectiveDirectionID), read.repos[row.ID]) {
			continue
		}
		if query.StaleAfter != 0 {
			var reportedAt time.Time
			var progressLine, progressText string
			if sv := row.Supervision; sv != nil && sv.Progress != nil {
				reportedAt, progressLine, progressText = sv.Progress.At, sv.Progress.Line, sv.Progress.Text
			}
			if section, _ := classifyBoardSection(row); !workspace.OpenSection(section) ||
				workspace.StaleBoardExcluded(ctx, &read.facts[i], reportedAt, progressLine, progressText, row.Responsible != nil, row.Notes, read.now, query.StaleAfter) {
				continue
			}
		}
		row.ChildSummary = nil
		matched = append(matched, row)
		filtered.facts = append(filtered.facts, read.facts[i])
	}
	populateTodoParentTitles(matched)
	return port.s.todoBoardOf(ctx, matched, filtered, read.directions, todoBoardOptions{
		foldChildren: read.foldChildren, includeOpenChildren: query.IncludeOpenChildren,
	}), nil
}

type workspaceHistoryRow struct {
	item  modapi.WorkspaceHistoryItem
	repos []repository.TaskRepository
}

// Keep the full hierarchy and canonical projection, including superseded
// starts. Live sessions can only change placement among open sections.
type workspaceHistoryKey struct{}

func (port briefTodoPort) workspaceHistoryRows(ctx context.Context) ([]workspaceHistoryRow, error) {
	read, err := port.readWorkspaceRows(context.WithValue(ctx, workspaceHistoryKey{}, true))
	if err != nil {
		return nil, err
	}
	populateTodoParentTitles(read.rows)
	var history []workspaceHistoryRow
	for i, row := range read.rows {
		section, _ := classifyBoardSection(row)
		if !read.tasks[i].listed || !workspace.ClosedSection(section) {
			continue
		}
		history = append(history, workspaceHistoryRow{item: modapi.WorkspaceHistoryItem{
			ID: modapi.WorkspaceTaskID(row.ID), Title: assistantwire.TaskTitle(row.Title), Phase: modapi.WorkspaceHistoryPhase(section),
			UpdatedAt: cmp.Or(row.UpdatedAt.UTC(), row.CreatedAt.UTC()), DirectionID: modapi.WorkspaceDirectionID(row.EffectiveDirectionID),
			DirectionLabel: row.EffectiveDirectionName, PartOf: modapi.WorkspaceTaskID(row.PartOf), ParentTitle: row.ParentTitle,
		}, repos: read.repos[row.ID]})
	}
	return history, nil
}

func (port briefTodoPort) WorkspaceHistory(ctx context.Context, query modapi.WorkspaceHistoryQuery) (modapi.WorkspaceHistoryPage, bool, error) {
	rows, err := port.s.todoListResponses.history.Read(ctx, port.s.todoListSource(ctx), "", port.workspaceHistoryRows)
	if err != nil {
		return modapi.WorkspaceHistoryPage{}, false, err
	}
	page, more := taskapp.PageWorkspaceHistory(query, func(yield func(modapi.WorkspaceHistoryItem, []repository.TaskRepository) bool) {
		for _, row := range rows {
			if !yield(row.item, row.repos) {
				return
			}
		}
	})
	return page, more, nil
}
