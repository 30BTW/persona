package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/freshness"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

func (s *Service) toolTaskGates(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	var in struct {
		taskToolTarget
		Action string                      `json:"action"`
		GateID assistantwire.TodoBlockerID `json:"gate_id"`
		assistantwire.TaskGateInput
	}
	if err := decodeTaskToolArgs(args, &in); err != nil {
		return "", err
	}
	task, err := s.taskToolTodo(ctx, in.ID)
	if err != nil {
		return "", err
	}
	switch in.Action {
	case "list":
		gates, err := s.readTaskGates(ctx, task.ID)
		return taskToolJSON(assistantwire.TaskGatesReply{Gates: gates}, err)
	case "add":
		if task.DoneAt != nil || task.Cancelled() {
			return "", db.ErrTodoCompleted
		}
	case "remove", "satisfy":
		if strings.TrimSpace(string(in.GateID)) == "" {
			return "", errors.New("gate_id is required")
		}
	default:
		return "", errors.New("action must be list, add, remove or satisfy")
	}
	if ok, outcome, err := s.confirmOutbound(ctx, machine, self, "task_gates", string(args), task.Title, args); err != nil || !ok {
		return todoNotAllowed(outcome, err)
	}
	if in.Action == "add" {
		row, err := s.addTaskGate(ctx, task.ID, in.TaskGateInput)
		if err != nil {
			return "", err
		}
		if row == nil {
			return "", errTodosUnavailable
		}
		return taskToolJSON(assistantwire.TaskGateReply{Gate: taskGateRecord(*row)}, nil)
	}
	err = s.finishTodoBlocker(ctx, task.ID, strings.TrimSpace(string(in.GateID)), in.Action == "satisfy")
	return taskToolJSON(assistantwire.TaskWriteOK{OK: true}, err)
}

func (s *Service) toolTaskLinks(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	var in struct {
		taskToolTarget
		Action string                      `json:"action"`
		Link   assistantwire.TaskLinkInput `json:"link"`
	}
	if err := decodeTaskToolArgs(args, &in); err != nil {
		return "", err
	}
	task, err := s.taskToolTodo(ctx, in.ID)
	if err != nil {
		return "", err
	}
	switch in.Action {
	case "list":
		if isOutwardReader(ctx) {
			return "", i18n.Err("http-status.forbidden")
		}
		links, err := s.listTaskLinks(ctx, task.ID)
		return taskToolJSON(assistantwire.TaskLinksReply{Links: links}, err)
	case "add", "update", "remove":
	default:
		return "", errors.New("action must be list, add, update or remove")
	}
	if ok, outcome, err := s.confirmOutbound(ctx, machine, self, "task_links", string(args), task.Title, args); err != nil || !ok {
		return todoNotAllowed(outcome, err)
	}
	if in.Action == "remove" {
		err := s.deleteTaskLink(ctx, task.ID, string(in.Link.ID))
		return taskToolJSON(assistantwire.TaskWriteOK{OK: true}, err)
	}
	link, err := s.saveTaskLink(ctx, task.ID, in.Link, in.Action == "add")
	return taskToolJSON(assistantwire.TaskLinkReply{Link: link}, err)
}

func (s *Service) toolTaskDecisions(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	var in struct {
		taskToolTarget
		Action   string `json:"action"`
		All      bool   `json:"all"`
		Question string `json:"question"`
		Choice   string `json:"choice"`
		Reason   string `json:"reason"`
	}
	if err := decodeTaskToolArgs(args, &in); err != nil {
		return "", err
	}
	task, err := s.taskToolTodo(ctx, in.ID)
	if err != nil {
		return "", err
	}
	st := s.todoDB()
	if st == nil {
		return "", errNoDecisionStore
	}
	switch in.Action {
	case "list":
		rows, err := st.ListTodoDecisions(ctx, task.ID, in.All)
		return taskToolJSON(map[string]any{"decisions": nonNilSlice(rows)}, err)
	case "record":
	default:
		return "", errors.New("action must be list or record")
	}
	row := db.TodoDecisionRow{
		ID: "dec_" + randomHex(8), TodoID: task.ID, Question: decisionText(in.Question), Choice: decisionText(in.Choice),
		Reason: decisionText(in.Reason), Source: db.DecisionOutcome, SourceMachine: machine, SourceSession: self, CreatedAt: decisionNow(),
	}
	if row.Question == "" || row.Choice == "" {
		return "", errors.New("question and choice are required to record an outcome")
	}
	if ok, outcome, err := s.confirmOutbound(ctx, machine, self, "task_decisions", string(args), task.Title, args); err != nil || !ok {
		return todoNotAllowed(outcome, err)
	}
	inserted, err := s.saveTodoDecision(ctx, st, row)
	return taskToolJSON(map[string]any{"decision": row, "inserted": inserted}, err)
}

func (s *Service) toolTaskExternalRun(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	var in struct {
		taskToolTarget
		Action string                        `json:"action"`
		Run    assistantwire.TaskExternalRun `json:"run"`
	}
	if err := decodeTaskToolArgs(args, &in); err != nil {
		return "", err
	}
	switch in.Action {
	case externalRunLink, externalRunUpdate, "unlink":
	default:
		return "", errors.New("action must be link, update or unlink")
	}
	task, err := s.taskToolTodo(ctx, in.ID)
	if err != nil {
		return "", err
	}
	if ok, outcome, err := s.confirmOutbound(ctx, machine, self, "task_external_run", string(args), task.Title, args); err != nil || !ok {
		return todoNotAllowed(outcome, err)
	}
	var changed bool
	if in.Action == "unlink" {
		task, changed, err = s.clearTodoExternalRun(ctx, task.ID)
	} else {
		task, changed, err = s.putTodoExternalRun(ctx, task.ID, freshness.TodoExternalRunFromTask(in.Run), in.Action)
	}
	return taskToolJSON(assistantwire.TaskExternalRunReply{Task: s.taskWritten(task), Changed: changed}, err)
}
