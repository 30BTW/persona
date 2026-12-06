package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

type taskToolTarget struct {
	ID assistantwire.TaskID `json:"id"`
}

func (s *Service) toolKernelTask(ctx context.Context, machine, self, name string, args json.RawMessage) (string, error) {
	switch name {
	case "task_list":
		return s.toolTaskList(ctx, args)
	case "task_get":
		return s.toolTaskGet(ctx, args)
	case "task_create":
		return s.toolTaskCreate(ctx, machine, self, args)
	case "task_update":
		return s.toolTaskUpdate(ctx, machine, self, args)
	case "task_complete", "task_reopen":
		return s.toolTodo(ctx, machine, self, name, args)
	case "task_delete":
		return s.toolTodo(ctx, machine, self, "todo_delete", args)
	case "task_gates":
		return s.toolTaskGates(ctx, machine, self, args)
	case "task_links":
		return s.toolTaskLinks(ctx, machine, self, args)
	case "task_decisions":
		return s.toolTaskDecisions(ctx, machine, self, args)
	case "task_external_run":
		return s.toolTaskExternalRun(ctx, machine, self, args)
	default:
		return "", fmt.Errorf("unknown tool %s", name)
	}
}

func (s *Service) toolTaskList(ctx context.Context, args json.RawMessage) (string, error) {
	var in struct {
		Filter assistantwire.TaskListFilter  `json:"filter"`
		Query  string                        `json:"query"`
		Limit  *int                          `json:"limit"`
		Cursor *assistantwire.TaskPageCursor `json:"cursor"`
	}
	if err := decodeTaskToolArgs(args, &in); err != nil {
		return "", err
	}
	filter := in.Filter
	switch filter {
	case "":
		filter = assistantwire.TaskListFilterActive
	case "all":
		filter = assistantwire.TaskListFilterAll
	}
	q := url.Values{"filter": {string(filter)}}
	if in.Limit != nil {
		q.Set("limit", strconv.Itoa(*in.Limit))
	}
	if in.Cursor != nil {
		q.Set("cursor", in.Cursor.String())
	}
	page, err := assistantwire.ReadTaskPage(q)
	if err != nil {
		return "", fmt.Errorf("%s: %w", assistantwire.TaskPageErrorCode(err), err)
	}

	cfg, _ := s.settingsLastGood(ctx)
	rows, _, err := s.readTaskListProjection(ctx, cfg)
	if err != nil {
		return "", err
	}

	result := assistantwire.TaskList{Tasks: make([]assistantwire.TaskSummary, 0, len(rows))}
	query := strings.ToLower(strings.TrimSpace(in.Query))
	for _, row := range rows {
		summary := *row.taskSummary
		taskview.Count(&result.Counts, summary.Phase)
		if !page.Matches(summary.Phase) {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(row.Title), query) && !strings.Contains(strings.ToLower(row.Notes), query) {
			continue
		}
		result.Tasks = append(result.Tasks, summary)
	}
	result.Tasks, result.NextCursor = page.Slice(result.Tasks, false)
	return taskToolJSON(result, nil)
}

func (s *Service) toolTaskGet(ctx context.Context, args json.RawMessage) (string, error) {
	var in taskToolTarget
	if err := decodeTaskToolArgs(args, &in); err != nil {
		return "", err
	}
	t, _, found, err := s.viewedTodoRuns(ctx, strings.TrimSpace(in.ID.String()), false, false)
	if err != nil {
		return "", err
	}
	if !found {
		return "", db.ErrTodoNotFound
	}
	outward := isOutwardReader(ctx)
	detail := taskDetailOf(t, outward)
	var links []assistantwire.TaskLinkRecord
	if !outward {
		links, err = s.listTaskLinks(ctx, t.ID)
		if err != nil {
			return "", err
		}
		if t.failedStart() {
			if _, plan, i, err := s.remedyOf(ctx, t.ID); err == nil {
				detail.RetryWith = plan.Tasks[i].RetryWith
			}
		}
	}
	return taskToolJSON(struct {
		Task     taskDetailRow                  `json:"task"`
		Criteria []BriefCriterion               `json:"criteria"`
		Links    []assistantwire.TaskLinkRecord `json:"links,omitempty"`
	}{detail, taskCriteria(t.Todo), links}, nil)
}

func (s *Service) toolTaskCreate(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	var in struct {
		Title string `json:"title"`
		Notes string `json:"notes"`
	}
	if err := decodeTaskToolArgs(args, &in); err != nil {
		return "", err
	}
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return "", errors.New("title is required")
	}
	if ok, outcome, err := s.confirmOutbound(ctx, machine, self, "task_create", title+"\n"+in.Notes, title, args); err != nil || !ok {
		return todoNotAllowed(outcome, err)
	}
	row := s.newTaskTodoRow(ctx, "todo_"+randomHex(8), title, in.Notes, self, "", "", "", "", "")
	row.ItemType = db.ItemTypeTask
	task, err := s.insertTodo(ctx, row)
	if err != nil {
		return "", err
	}
	return taskToolJSON(assistantwire.TaskWriteReply{Task: s.taskWritten(task)}, nil)
}

func (s *Service) toolTaskUpdate(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	var in struct {
		taskToolTarget
		Title *string `json:"title"`
		Notes *string `json:"notes"`
		Quiet *bool   `json:"quiet"`
	}
	if err := decodeTaskToolArgs(args, &in); err != nil {
		return "", err
	}
	if in.Title == nil && in.Notes == nil && in.Quiet == nil {
		return "", errors.New("provide title, notes or quiet to update")
	}
	if in.Title != nil {
		title := strings.TrimSpace(*in.Title)
		if title == "" {
			return "", errors.New("title cannot be empty")
		}
		in.Title = &title
	}
	task, err := s.taskToolTodo(ctx, in.ID)
	if err != nil {
		return "", err
	}
	if ok, outcome, err := s.confirmOutbound(ctx, machine, self, "task_update", string(args), task.Title, args); err != nil || !ok {
		return todoNotAllowed(outcome, err)
	}
	task, err = s.editTodo(ctx, task.ID, db.TodoEdit{Title: in.Title, Notes: in.Notes, Quiet: in.Quiet})
	if err != nil {
		return "", err
	}
	return taskToolJSON(assistantwire.TaskWriteReply{Task: s.taskWritten(task)}, nil)
}

func (s *Service) taskToolTodo(ctx context.Context, id assistantwire.TaskID) (Todo, error) {
	task, found, err := s.todo(ctx, strings.TrimSpace(id.String()))
	if err == nil && !found {
		err = db.ErrTodoNotFound
	}
	return task, err
}

func decodeTaskToolArgs(args json.RawMessage, input any) error {
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(input); err != nil {
		return fmt.Errorf("arguments: %w", err)
	}
	return nil
}

func taskToolJSON(result any, err error) (string, error) {
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(result)
	return string(raw), err
}
