package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

// todoRow is one row of GET /api/v1/todos: the SDK's fields and the provenance mark the hub
// sends that the SDK does not type yet.
type todoRow struct {
	ext.Todo
	// OwnerRequested is set by the hub alone, for a to-do the owner made in an app or asked for
	// in a message of theirs. An extension cannot set it.
	OwnerRequested bool `json:"owner_requested"`
	// StateRevision makes an edit conditional on nothing having changed.
	StateRevision int64 `json:"state_revision"`
}

// todoHub is what the sync needs of the hub. Its token holds todos.read and todos.write only.
type todoHub interface {
	List(ctx context.Context) (rows []todoRow, partial bool, err error)
	Get(ctx context.Context, id string) (todoRow, error)
	CreateFromIssue(ctx context.Context, issueID, title, notes string) (string, error)
	UpdatePersonal(ctx context.Context, row todoRow, title *string, done *bool) error
	// OpenWork reports whether a personal to-do has work handed to an Agent that is not over.
	OpenWork(ctx context.Context, id string) (bool, error)
	NoteLink(ctx context.Context, todoID, issueID, text string) error
	Directions(ctx context.Context) (map[string]syncDirection, error)
	CreateDirection(ctx context.Context, name, project string) (syncDirection, error)
	File(ctx context.Context, row todoRow, directionID string) error
}

// syncDirection is a Persona direction as extensions are shown it: none of a hidden space.
type syncDirection struct {
	ID, Name, Project string
	Ended, External   bool
}

var (
	errTodoGone    = errors.New("the to-do is gone")
	errTodoRefused = errors.New("Persona did not accept the change")
	errTodoChanged = errors.New("the to-do changed meanwhile")
	errTodoLater   = errors.New("Persona cannot answer about its to-dos now")
)

// personal reports a to-do of the owner's own checklist that no Agent works on. Anything else is
// a task: its title and state belong to Persona's own review, and Linear never changes them.
func (r todoRow) personal() bool {
	return r.ItemType == "personal" && r.Kind == "" && r.PlanID == "" && r.Origin == "" && r.PartOf == "" &&
		len(r.After) == 0 && len(r.Agents) == 0 && r.ExternalRun == nil
}

// ownersIdea reports an open, top-level to-do the hub verified the owner asked for: not a piece
// of another request, a routine's or an Agent's own to-do, or one another extension made.
// One made from an Inbox item carries someone else's words, and a concern is the main
// conversation's note of a request that has its own to-do: neither goes by itself.
// With checklist, a personal checklist item without that mark counts too.
func (r todoRow) ownersIdea(since time.Time, checklist bool) bool {
	return (r.OwnerRequested || checklist && r.personal()) && r.InboxItem == "" && r.Kind != "concern" && r.side().Status == statusOpen && !r.CreatedAt.Before(since) &&
		r.PartOf == "" && r.SplitFrom == "" && r.MergedInto == ""
}

func (r todoRow) side() syncSide {
	s := syncSide{Title: syncTitle(r.Title), Status: statusOpen, Version: r.UpdatedAt.UTC().Format(time.RFC3339Nano)}
	switch {
	case r.CancelledAt != nil || r.DoneBy == "cancelled":
		s.Status = statusCancelled
	case r.DoneAt != nil && r.StartError == "": // a task that failed to start is filed with done_at, too
		s.Status = statusDone
	}
	return s
}

var todoIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

type hubTodos struct {
	base, token string
	http        *http.Client
	sdk         *ext.HubHTTPClient
}

func newHubTodos(base, token string) (*hubTodos, error) {
	sdk, err := ext.NewHubHTTPClient(base, token)
	if err != nil {
		return nil, err
	}
	return &hubTodos{base: strings.TrimRight(base, "/"), token: token, sdk: sdk,
		http: &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func directionOf(l ext.Leader) syncDirection {
	return syncDirection{ID: l.ID, Name: cmpOr(l.Name, l.Title), Project: l.Project, Ended: l.Ended, External: l.External}
}

func hubLater(ctx context.Context) error {
	if ce := ctx.Err(); ce != nil {
		return fmt.Errorf("%w: %w", errTodoLater, ce)
	}
	return errTodoLater
}

func (h *hubTodos) Directions(ctx context.Context) (map[string]syncDirection, error) {
	list, err := h.sdk.ListLeaders(ctx)
	if err != nil {
		return nil, hubLater(ctx)
	}
	out := map[string]syncDirection{}
	for _, l := range list {
		out[l.ID] = directionOf(l)
	}
	return out, nil
}

// CreateDirection makes a direction without a conversation. The hub has no key to make it only
// once: a lost answer must be looked up.
func (h *hubTodos) CreateDirection(ctx context.Context, name, project string) (syncDirection, error) {
	l, err := h.sdk.CreateDirection(ctx, ext.CreateDirectionRequest{Name: name, Project: project})
	if err != nil {
		return syncDirection{}, hubWriteErrorCtx(ctx, err)
	}
	if l.ID == "" {
		return syncDirection{}, errTodoLater
	}
	return directionOf(l), nil
}

// File puts a checklist item under a direction, or under none, unless it changed since it was
// read. It is marked personal in the same edit: an item without a type would be the direction's
// lead to pull and hand to an Agent, and nobody asked for that.
func (h *hubTodos) File(ctx context.Context, row todoRow, directionID string) error {
	return h.edit(ctx, row, map[string]any{"direction_id": directionID, "item_type": "personal"})
}

// edit changes a to-do through the hub's own route, unless it changed since it was read.
func (h *hubTodos) edit(ctx context.Context, row todoRow, change map[string]any) error {
	change["expected_version"] = row.StateRevision
	body, err := json.Marshal(change)
	if err != nil || !todoIDPattern.MatchString(row.ID) {
		return errTodoRefused
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, h.base+"/api/v1/todos/"+row.ID, bytes.NewReader(body))
	if err != nil {
		return errTodoRefused
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	req.Header.Set("Content-Type", "application/json")
	res, err := h.http.Do(req)
	if err != nil {
		return hubLater(ctx)
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
	switch {
	case res.StatusCode == http.StatusOK:
		return nil
	case res.StatusCode == http.StatusConflict:
		return errTodoChanged
	}
	return hubWriteErrorCtx(ctx, &ext.HubHTTPError{StatusCode: res.StatusCode})
}

// closedRows is how many closed to-dos a list brings; a linked one past them is read by itself.
const closedRows = "200"

func (h *hubTodos) read(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.base+path, nil)
	if err != nil {
		return hubLater(ctx)
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	req.Header.Set("Accept", "application/json")
	res, err := h.http.Do(req)
	if err != nil {
		return hubLater(ctx) // the transport's words could name the hub's address
	}
	defer res.Body.Close()
	const most = 32 << 20
	body, err := io.ReadAll(io.LimitReader(res.Body, most+1))
	if err != nil || len(body) > most {
		return hubLater(ctx)
	}
	if res.StatusCode != http.StatusOK {
		var e struct{ Code, Error string }
		_ = json.Unmarshal(body, &e)
		if res.StatusCode == http.StatusNotFound && e.Code == "todo_not_found" {
			return errTodoGone
		}
		return fmt.Errorf("%w (HTTP %d)", errTodoLater, res.StatusCode)
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || json.Unmarshal(trimmed, out) != nil {
		return errTodoLater
	}
	return nil
}

func (h *hubTodos) List(ctx context.Context) ([]todoRow, bool, error) {
	var out struct {
		Todos   []todoRow `json:"todos"`
		Partial bool      `json:"partial"`
	}
	err := h.read(ctx, "/api/v1/todos?closed_limit="+closedRows, &out)
	return out.Todos, out.Partial, err
}

func (h *hubTodos) Get(ctx context.Context, id string) (todoRow, error) {
	if !todoIDPattern.MatchString(id) {
		return todoRow{}, errTodoGone
	}
	var out struct {
		Todo todoRow `json:"todo"`
	}
	if err := h.read(ctx, "/api/v1/todos/"+id, &out); err != nil {
		return todoRow{}, err
	}
	if out.Todo.ID != id {
		return todoRow{}, errTodoLater
	}
	return out.Todo, nil
}

// CreateFromIssue makes the to-do of a Linear issue. The hub keeps one to-do per source key,
// so repeating it after a lost answer returns the first one.
func (h *hubTodos) CreateFromIssue(ctx context.Context, issueID, title, notes string) (string, error) {
	res, err := h.sdk.CreateSourceTodo(ctx, ext.SourceTodoRequest{Source: "linear", SourceKey: issueID, Title: title, Notes: notes})
	if err != nil {
		return "", hubWriteErrorCtx(ctx, err)
	}
	if res.TodoID == "" {
		return "", errTodoLater
	}
	return res.TodoID, nil
}

// UpdatePersonal goes through the personal checklist's own route, which refuses a plain task. That
// route belongs to an optional module; on a hub without it the to-do itself is edited, which the
// caller has just read to be a personal one, and only if it is still as it was read.
func (h *hubTodos) UpdatePersonal(ctx context.Context, row todoRow, title *string, done *bool) error {
	_, err := h.sdk.UpdatePersonalTodoItem(ctx, row.ID, ext.UpdatePersonalTodoItemRequest{Title: title, Done: done})
	if !ext.IsExtensionRouteAbsent(err) {
		return hubWriteErrorCtx(ctx, err)
	}
	change := map[string]any{}
	if title != nil {
		change["title"] = *title
	}
	if done != nil {
		change["done"] = *done
	}
	return h.edit(ctx, row, change)
}

func (h *hubTodos) OpenWork(ctx context.Context, id string) (bool, error) {
	list, err := h.sdk.ListPersonalTodoItems(ctx)
	if ext.IsExtensionRouteAbsent(err) {
		return false, nil // the module that hands over from the checklist is off
	}
	if err != nil {
		return false, hubLater(ctx)
	}
	for _, item := range list.Items {
		if item.ID != id {
			continue
		}
		// What was handed to a conversation or an Agent has no end on record.
		var handed []json.RawMessage
		if len(item.Handoffs) > 0 && json.Unmarshal(item.Handoffs, &handed) != nil {
			return false, errTodoLater
		}
		if len(handed) > 0 {
			return true, nil
		}
		var linked []struct{ Phase string }
		if len(item.LinkedTasks) > 0 && json.Unmarshal(item.LinkedTasks, &linked) != nil {
			return false, errTodoLater
		}
		for _, task := range linked {
			if task.Phase != "done" && task.Phase != "cancelled" {
				return true, nil
			}
		}
		return false, nil
	}
	return true, nil // not on the checklist: leave it to Persona
}

// NoteLink records the issue on the to-do as an outcome, once per ref however often it runs.
func (h *hubTodos) NoteLink(ctx context.Context, todoID, issueID, text string) error {
	_, err := h.sdk.RecordTodoOutcome(ctx, todoID, ext.TodoOutcomeRequest{Question: "Linear", Choice: text, Ref: "linear-sync:" + issueID})
	return hubWriteErrorCtx(ctx, err)
}

func hubWriteErrorCtx(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	mapped := hubWriteError(err)
	if errors.Is(mapped, errTodoLater) {
		if ce := ctx.Err(); ce != nil {
			return fmt.Errorf("%w: %w", errTodoLater, ce)
		}
	}
	return mapped
}

// hubWriteError keeps apart what the hub refused (nothing changed) from what may have happened,
// and drops the transport's own words, which could name the hub's address.
func hubWriteError(err error) error {
	if err == nil {
		return nil
	}
	var he *ext.HubHTTPError
	if errors.As(err, &he) {
		switch {
		case he.StatusCode == http.StatusGone: // a source key whose to-do the owner deleted
			return errTodoGone
		case he.StatusCode == http.StatusUnauthorized || he.StatusCode == http.StatusForbidden || he.StatusCode == http.StatusRequestTimeout || he.StatusCode == http.StatusTooManyRequests:
			return errTodoLater // about the caller or a timeout, not a definite refusal
		case he.StatusCode >= 400 && he.StatusCode < 500:
			return fmt.Errorf("%w (HTTP %d)", errTodoRefused, he.StatusCode)
		}
	}
	return errTodoLater
}
