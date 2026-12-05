package assistant

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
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
	cfg, _ := s.settingsLastGood(ctx)
	cfg.TodosV2 = nil // The module always uses the v2 buckets.
	cfg.TasksKernel = tasksKernelSetting{state: tasksKernelEnabled}
	rows, err := s.collectTodoReadRows(ctx, true, false, nil, zoneOf(cfg.Timezone))
	if err != nil {
		return workspaceRead{}, err
	}
	now := s.todoViewNow()
	p := s.viewedWithSettings(ctx, rows, now, cfg)
	if p.err != nil {
		return workspaceRead{}, p.err
	}
	directions := s.todoDirectionLabels(ctx, cfg)
	// Resolve inherited directions with the full hierarchy before applying filters.
	s.populateTodoEffectiveDirections(rows, directions)
	for i, task := range p.tasks {
		applyWorkspaceTerminalSection(&rows[i], task.summary.Phase)
	}
	return workspaceRead{rows, p, directions, now, cfg.todosV2FoldChildrenOn()}, nil
}

func applyWorkspaceTerminalSection(row *listedTodo, phase assistantwire.CoreTaskPhase) {
	if terminal := assistantwire.TodoBoardSectionKey(phase); isBoardClosedSection(terminal) {
		// Keep the v2 sort order for rows already in the correct terminal bucket.
		if section, _ := classifyBoardSection(*row); section != terminal {
			row.stateSection = string(terminal)
		}
	}
}

func (port briefTodoPort) WorkspaceBoard(ctx context.Context, query modapi.WorkspaceBoardQuery) (*modapi.WorkspaceBoard, error) {
	read, err := port.readWorkspaceRows(ctx)
	if err != nil {
		return nil, err
	}
	selectedRepos := taskapp.WorkspaceRepositorySet(query.Repository, query.Repositories)
	matched := read.rows[:0]
	filtered := todoProjection{repos: read.repos}
	for i, row := range read.rows {
		if !read.tasks[i].listed || (query.Direction != "" && row.EffectiveDirectionID != string(query.Direction)) ||
			!taskapp.WorkspaceRepositoryMatches(read.repos[row.ID], selectedRepos) {
			continue
		}
		if query.StaleAfter != 0 {
			section, _ := classifyBoardSection(row)
			if !isBoardOpenSection(section) || !workspaceBoardProgressAt(row.Todo, read.facts[i].Sessions).Before(read.now.Add(-query.StaleAfter)) {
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

func (port briefTodoPort) WorkspaceHistory(ctx context.Context, query modapi.WorkspaceHistoryQuery) (modapi.WorkspaceHistoryPage, bool, error) {
	read, err := port.readWorkspaceRows(ctx)
	if err != nil {
		return modapi.WorkspaceHistoryPage{}, false, err
	}
	populateTodoParentTitles(read.rows)
	page, more := taskapp.PageWorkspaceHistory(query, func(yield func(modapi.WorkspaceHistoryItem, []repository.TaskRepository) bool) {
		for i, row := range read.rows {
			section, _ := classifyBoardSection(row)
			if !read.tasks[i].listed || !isBoardClosedSection(section) {
				continue
			}
			if !yield(modapi.WorkspaceHistoryItem{
				ID: modapi.WorkspaceTaskID(row.ID), Title: assistantwire.TaskTitle(row.Title), Phase: modapi.WorkspaceHistoryPhase(section),
				UpdatedAt: cmp.Or(row.UpdatedAt.UTC(), row.CreatedAt.UTC()), DirectionID: modapi.WorkspaceDirectionID(row.EffectiveDirectionID),
				DirectionLabel: row.EffectiveDirectionName, PartOf: modapi.WorkspaceTaskID(row.PartOf), ParentTitle: row.ParentTitle,
			}, read.repos[row.ID]) {
				return
			}
		}
	})
	return page, more, nil
}

func workspaceBoardProgressAt(task Todo, sessions []proto.Session) time.Time {
	var last time.Time
	if sv := task.Supervision; sv != nil && sv.Progress != nil &&
		cmp.Or(strings.TrimSpace(sv.Progress.Line), strings.TrimSpace(sv.Progress.Text)) != "" {
		last = sv.Progress.At
	}
	last = taskapp.WorkspaceAgentProgressAt(last, sessions, func(session proto.Session) bool {
		return slices.ContainsFunc(task.Agents, func(agent TodoAgent) bool {
			return agent.MachineID == session.MachineID && agent.SessionID == session.SessionID && agent.ReleasedAt == nil
		})
	})
	if last.IsZero() && task.Responsible != nil && strings.TrimSpace(task.Notes) != "" {
		last = task.UpdatedAt
	}
	return cmp.Or(last, task.CreatedAt)
}
