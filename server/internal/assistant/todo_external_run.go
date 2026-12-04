package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/externalbinding/externalbindingadapt"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

var (
	errTodoExternalRunLinked    = errors.New("the to-do is linked to a different external run; unlink it first")
	errTodoExternalRunNotLinked = errors.New("the to-do is not linked to this external run")
	errTodoExternalRunStale     = errors.New("a newer external-run update is already stored")
	errTodoExternalRunConflict  = errors.New("the same external-run timestamp carries different fields")
	errTodoExternalRunTerminal  = errors.New("the external run is terminal; use a new run_id for a later attempt")
)

const (
	externalRunUpsert = "upsert"
	externalRunLink   = "link"
	externalRunUpdate = "update"
)

type externalRunInputError struct{ err error }

func (e externalRunInputError) Error() string { return e.err.Error() }
func (e externalRunInputError) Unwrap() error { return e.err }

func cloneExternalRun(run *assistantwire.TodoExternalRun) *assistantwire.TodoExternalRun {
	if run == nil {
		return nil
	}
	out := *run
	return &out
}

func externalRunActive(run *assistantwire.TodoExternalRun) bool {
	return run != nil && (run.Status == assistantwire.TodoExternalRunStatusRunning || run.Status == assistantwire.TodoExternalRunStatusWaiting)
}

func externalRunTerminal(run *assistantwire.TodoExternalRun) bool {
	return run != nil && (run.Status == assistantwire.TodoExternalRunStatusDone || run.Status == assistantwire.TodoExternalRunStatusFailed ||
		run.Status == assistantwire.TodoExternalRunStatusCancelled)
}

func sameExternalRun(a, b *assistantwire.TodoExternalRun) bool {
	return a != nil && b != nil && a.Source == b.Source && a.RunID == b.RunID
}

// externalRunChange decides whether next changes the stored binding. A repeated exact update is a no-op; an older
// timestamp and a terminal run never move backwards.
func externalRunChange(current *assistantwire.TodoExternalRun, next assistantwire.TodoExternalRun) (bool, error) {
	if current == nil {
		return true, nil
	}
	if current.Source != next.Source || current.RunID != next.RunID {
		return false, errTodoExternalRunLinked
	}
	switch {
	case next.UpdatedAt.Before(current.UpdatedAt):
		return false, errTodoExternalRunStale
	case next.UpdatedAt.Equal(current.UpdatedAt):
		if *current == next {
			return false, nil
		}
		return false, errTodoExternalRunConflict
	case externalRunTerminal(current):
		return false, errTodoExternalRunTerminal
	default:
		return true, nil
	}
}

func (s *Service) externalRunSupervisionEnabled(ctx context.Context) bool {
	cfg := s.settings(ctx)
	return cfg.todosV2On() || cfg.tasksKernelOn()
}

func (s *Service) putTodoExternalRun(ctx context.Context, id string, run assistantwire.TodoExternalRun, mode string) (Todo, bool, error) {
	normalized, err := externalbindingadapt.ExternalRun(run)
	if err != nil {
		return Todo{}, false, externalRunInputError{err: err}
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return Todo{}, false, err
	}
	s.todos.writing.Lock()
	s.todos.mu.RLock()
	current := s.todos.todos[id]
	if current == nil {
		s.todos.mu.RUnlock()
		s.todos.writing.Unlock()
		return Todo{}, false, db.ErrTodoNotFound
	}
	if current.DoneAt != nil {
		s.todos.mu.RUnlock()
		s.todos.writing.Unlock()
		return Todo{}, false, db.ErrTodoCompleted
	}
	switch mode {
	case externalRunLink:
		if current.ExternalRun != nil && !sameExternalRun(current.ExternalRun, &normalized) {
			s.todos.mu.RUnlock()
			s.todos.writing.Unlock()
			return Todo{}, false, errTodoExternalRunLinked
		}
	case externalRunUpdate:
		if !sameExternalRun(current.ExternalRun, &normalized) {
			s.todos.mu.RUnlock()
			s.todos.writing.Unlock()
			return Todo{}, false, errTodoExternalRunNotLinked
		}
	}
	for otherID, other := range s.todos.todos {
		if otherID != id && sameExternalRun(other.ExternalRun, &normalized) {
			s.todos.mu.RUnlock()
			s.todos.writing.Unlock()
			return Todo{}, false, errTodoExternalRunLinked
		}
	}
	before := cloneExternalRun(current.ExternalRun)
	changed, err := externalRunChange(before, normalized)
	if err != nil || !changed {
		out := copyTodoLocked(current)
		s.todos.mu.RUnlock()
		s.todos.writing.Unlock()
		return formatTodo(out), false, err
	}
	var followUpTodo Todo
	if externalRunTerminal(&normalized) && normalized.Status != assistantwire.TodoExternalRunStatusDone {
		followUpTodo = copyTodoLocked(current)
	}
	s.todos.mu.RUnlock()
	now := time.Now().UTC()
	if normalized.Status == assistantwire.TodoExternalRunStatusDone && s.externalRunSupervisionEnabled(ctx) {
		reviewed, err := s.finishExternalRunForReview(ctx, id, before, normalized, now)
		if err != nil {
			return s.externalRunWriteFailed(ctx, id, err)
		}
		if reviewed {
			out, _ := s.todoNow(id)
			s.todos.writing.Unlock()
			s.externalRunTerminalNotice(ctx, out, before, normalized)
			return formatTodo(out), true, nil
		}
	}
	var out Todo
	var doneKeys [][2]string
	var signal superviseSignal
	st := s.todoDB()
	if st != nil {
		var row *db.TodoRow
		if externalRunTerminal(&normalized) {
			var wake *db.TodoExternalRunFollowUp
			signal, wake, err = s.prepareExternalRunFollowUp(ctx, followUpTodo, normalized, now)
			if err != nil {
				return s.externalRunWriteFailed(ctx, id, err)
			}
			row, err = st.CompareAndSetTodoExternalRun(ctx, id, db.TodoExternalRunReview{Prior: before, Next: normalized}, now, wake)
		} else {
			row, err = st.SetTodoExternalRun(ctx, id, normalized, now)
		}
		if err != nil {
			return s.externalRunWriteFailed(ctx, id, err)
		}
		out, doneKeys, _ = s.setTodoRow(id, *row, nil)
	} else {
		s.todos.mu.Lock()
		current = s.todos.todos[id]
		if current == nil {
			s.todos.mu.Unlock()
			s.todos.writing.Unlock()
			return Todo{}, false, db.ErrTodoNotFound
		}
		current.ExternalRun = cloneExternalRun(&normalized)
		current.UpdatedAt = now
		out = formatOwnedTodo(copyTodoLocked(current))
		s.todos.mu.Unlock()
	}
	s.todos.writing.Unlock()
	s.todoRowSet(ctx, doneKeys)
	if signal.Key != "" && s.externalRunFollowUpCurrent(signal) && !s.externalRunFollowUpPaused(ctx, signal) {
		s.signal(signal)
	}
	if st == nil || normalized.Status == assistantwire.TodoExternalRunStatusDone {
		s.externalRunTerminalNotice(ctx, out, before, normalized)
	}
	s.externalRunWaitingNotice(ctx, out.ID, before, normalized)
	return out, true, nil
}

// externalRunWaitingNotice wakes the supervisor once when a run starts waiting on a confirmation: the run moved into
// waiting with this update, the to-do still carries exactly it, and the stretch's key (its timestamp) was not told.
func (s *Service) externalRunWaitingNotice(ctx context.Context, id string, before *assistantwire.TodoExternalRun, after assistantwire.TodoExternalRun) {
	if after.Status != assistantwire.TodoExternalRunStatusWaiting || before != nil && sameExternalRun(before, &after) &&
		before.Status == assistantwire.TodoExternalRunStatusWaiting || !s.externalRunSupervisionEnabled(ctx) {
		return
	}
	current, ok := s.todoNow(id)
	if !ok || current.ExternalRun == nil || *current.ExternalRun != after {
		return
	}
	if g, ok := externalRunWaitingSignal(current, after); ok {
		s.signal(g)
	}
}

// externalRunWaitingSignal is the wake for a run that waits on a confirmation; false when nobody supervises the to-do
// or its review is already decided or pending.
func externalRunWaitingSignal(t Todo, run assistantwire.TodoExternalRun) (superviseSignal, bool) {
	if run.Status != assistantwire.TodoExternalRunStatusWaiting || t.DoneAt != nil || t.Supervision == nil || t.Supervision.Supervisor == "" {
		return superviseSignal{}, false
	}
	switch t.Supervision.state(t) {
	case reviewAccepted, reviewCancelled, reviewNeedsUser, reviewUserCheck, reviewPending:
		return superviseSignal{}, false
	}
	return superviseSignal{
		Todo: t.ID, Kind: sigIdle,
		Key:    fmt.Sprintf("external-run:%s/%s@%s:%s", run.Source, run.RunID, run.Status, run.UpdatedAt.UTC().Format(time.RFC3339Nano)),
		Detail: externalRunNotice(run),
	}, true
}

// prepareExternalRunFollowUp builds the delivery edit before the external binding is committed.
func (s *Service) prepareExternalRunFollowUp(ctx context.Context, t Todo, run assistantwire.TodoExternalRun, at time.Time) (superviseSignal, *db.TodoExternalRunFollowUp, error) {
	g, ok := externalRunFailureSignal(t, run)
	if !ok || !s.externalRunSupervisionEnabled(ctx) || !s.supervisionAllowed(ctx, g) || s.reporterStopped(ctx, t.Origin) {
		return superviseSignal{}, nil, nil
	}
	key := todoruntime.NewKey(t.ID, g.Key, todoruntime.ExternalRunFollowUp())
	g.At = at
	g.Deliveries = []todoruntime.Key{key}
	setting, edit, err := todoruntime.PrepareEnqueue(key, g)
	if err != nil {
		return superviseSignal{}, nil, err
	}
	return g, &db.TodoExternalRunFollowUp{SettingKey: setting, Edit: edit}, nil
}

// externalRunWriteFailed refreshes a rejected snapshot while the caller still holds todos.writing.
func (s *Service) externalRunWriteFailed(ctx context.Context, id string, err error) (Todo, bool, error) {
	var updated bool
	var doneKeys [][2]string
	if errors.Is(err, db.ErrTodoExternalRunChanged) || errors.Is(err, db.ErrTodoSupervisionChanged) {
		if st := s.todoDB(); st != nil {
			if row, readErr := st.GetTodo(ctx, id); readErr == nil {
				_, doneKeys, updated = s.setTodoRow(id, *row, nil)
			}
		}
	}
	s.todos.writing.Unlock()
	if updated {
		s.todoRowSet(ctx, doneKeys)
	}
	return Todo{}, false, err
}

// finishExternalRunForReview commits the changed run and review together. The caller holds todos.writing.
func (s *Service) finishExternalRunForReview(ctx context.Context, id string, before *assistantwire.TodoExternalRun, next assistantwire.TodoExternalRun, now time.Time) (bool, error) {
	s.supervise.writeMu.Lock()
	defer s.supervise.writeMu.Unlock()
	_, changed, err := s.updateSupervisionGuardedLockedAt(ctx, id, now, func(t Todo) bool {
		if t.DoneAt != nil || t.Supervision == nil || t.Supervision.Supervisor == "" {
			return false
		}
		switch t.Supervision.state(t) {
		case reviewAccepted, reviewCancelled, reviewNeedsUser, reviewUserCheck, reviewPending:
			return false
		}
		return true
	}, func(v *Supervision) bool {
		v.State, v.Waits = reviewPending, nil
		return true
	}, nil, db.TodoSupervisionGuard{ExternalRun: &db.TodoExternalRunReview{Prior: before, Next: next}})
	return changed, err
}

func (s *Service) clearTodoExternalRun(ctx context.Context, id string) (Todo, bool, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return Todo{}, false, err
	}
	s.todos.writing.Lock()
	s.todos.mu.RLock()
	current := s.todos.todos[id]
	if current == nil {
		s.todos.mu.RUnlock()
		s.todos.writing.Unlock()
		return Todo{}, false, db.ErrTodoNotFound
	}
	if current.ExternalRun == nil {
		out := formatOwnedTodo(copyTodoLocked(current))
		s.todos.mu.RUnlock()
		s.todos.writing.Unlock()
		return out, false, nil
	}
	s.todos.mu.RUnlock()
	now := time.Now().UTC()
	var out Todo
	var doneKeys [][2]string
	if st := s.todoDB(); st != nil {
		row, err := st.ClearTodoExternalRun(ctx, id, now)
		if err != nil {
			s.todos.writing.Unlock()
			return Todo{}, false, err
		}
		out, doneKeys, _ = s.setTodoRow(id, *row, nil)
	} else {
		s.todos.mu.Lock()
		current = s.todos.todos[id]
		if current == nil {
			s.todos.mu.Unlock()
			s.todos.writing.Unlock()
			return Todo{}, false, db.ErrTodoNotFound
		}
		current.ExternalRun = nil
		if current.DoneAt == nil {
			current.UpdatedAt = now
		}
		out = formatOwnedTodo(copyTodoLocked(current))
		s.todos.mu.Unlock()
	}
	s.todos.writing.Unlock()
	s.todoRowSet(ctx, doneKeys)
	return out, true, nil
}

// externalRunTerminalNotice wakes the supervisor after the run and any new review have been committed.
func (s *Service) externalRunTerminalNotice(ctx context.Context, t Todo, before *assistantwire.TodoExternalRun, after assistantwire.TodoExternalRun) {
	if !externalRunTerminal(&after) || before != nil && before.Status == after.Status || t.DoneAt != nil || t.Supervision == nil ||
		t.Supervision.Supervisor == "" || !s.externalRunSupervisionEnabled(ctx) {
		return
	}
	current, ok := s.todoNow(t.ID)
	if !ok || current.DoneAt != nil || current.Supervision == nil || current.Supervision.Supervisor == "" ||
		current.ExternalRun == nil || *current.ExternalRun != after {
		return
	}
	if after.Status == assistantwire.TodoExternalRunStatusDone {
		if current.Supervision.State == reviewPending {
			s.signal(superviseSignal{Todo: t.ID, Kind: sigReview, Key: reviewKey(current.Supervision), Detail: externalRunNotice(after)})
		}
		return
	}
	if g, ok := externalRunFailureSignal(current, after); ok {
		s.signal(g)
	}
}

func externalRunFailureSignal(t Todo, run assistantwire.TodoExternalRun) (superviseSignal, bool) {
	if !externalRunTerminal(&run) || run.Status == assistantwire.TodoExternalRunStatusDone ||
		t.DoneAt != nil || t.Supervision == nil || t.Supervision.Supervisor == "" {
		return superviseSignal{}, false
	}
	switch t.Supervision.state(t) {
	case reviewAccepted, reviewCancelled, reviewNeedsUser, reviewUserCheck, reviewPending:
		return superviseSignal{}, false
	}
	return superviseSignal{
		Todo: t.ID, Kind: sigIdle,
		Key:    fmt.Sprintf("external-run:%s/%s@%s:%s", run.Source, run.RunID, run.Status, run.UpdatedAt.UTC().Format(time.RFC3339Nano)),
		Detail: externalRunNotice(run),
	}, true
}

func (s *Service) externalRunFollowUpCurrent(g superviseSignal) bool {
	t, ok := s.todoNow(g.Todo)
	if !ok || t.ExternalRun == nil {
		return false
	}
	run, ok := externalRunFailureSignal(t, *t.ExternalRun)
	return ok && g.Key == run.Key && g.Detail == run.Detail
}

func (s *Service) externalRunFollowUpPaused(ctx context.Context, g superviseSignal) bool {
	if !slices.ContainsFunc(g.Deliveries, func(key todoruntime.Key) bool {
		return key.Purpose() == todoruntime.ExternalRunFollowUp()
	}) {
		return false
	}
	t, ok := s.todoNow(g.Todo)
	return !s.externalRunSupervisionEnabled(ctx) || ok && s.reporterStopped(ctx, t.Origin)
}

func externalRunNotice(run assistantwire.TodoExternalRun) string {
	text := fmt.Sprintf("External run %s/%s is %s", run.Source, clip(oneLine(string(run.RunID)), 160), run.Status)
	if run.Summary != "" {
		text += ": " + clip(oneLine(run.Summary), 500)
	}
	if run.URL != "" {
		text += " (" + clip(oneLine(run.URL), 500) + ")"
	}
	if run.Status == assistantwire.TodoExternalRunStatusDone {
		return text + ". Review its result before accepting the to-do."
	}
	if run.Status == assistantwire.TodoExternalRunStatusWaiting {
		return text + ". It waits for a confirmation: check what it asks, then approve it or ask the owner."
	}
	return text + ". Follow up on why it stopped."
}

func externalRunRouteError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrTodoNotFound):
		apierr.Write(w, http.StatusNotFound, err)
	case errors.Is(err, db.ErrTodoCompleted):
		apierr.WriteCode(w, http.StatusConflict, "todo_closed", err)
	case errors.Is(err, db.ErrTodoExternalRunLinked):
		apierr.WriteCode(w, http.StatusConflict, "external_run_linked", err)
	case errors.Is(err, errTodoExternalRunLinked):
		apierr.WriteCode(w, http.StatusConflict, "external_run_linked", err)
	case errors.Is(err, errTodoExternalRunNotLinked):
		apierr.WriteCode(w, http.StatusConflict, "external_run_not_linked", err)
	case errors.Is(err, errTodoExternalRunStale):
		apierr.WriteCode(w, http.StatusConflict, "external_run_stale", err)
	case errors.Is(err, errTodoExternalRunConflict):
		apierr.WriteCode(w, http.StatusConflict, "external_run_conflict", err)
	case errors.Is(err, db.ErrTodoExternalRunChanged):
		apierr.WriteCode(w, http.StatusConflict, "external_run_conflict", err)
	case errors.Is(err, db.ErrTodoSupervisionChanged):
		apierr.WriteCode(w, http.StatusConflict, "external_run_conflict", err)
	case errors.Is(err, errTodoExternalRunTerminal):
		apierr.WriteCode(w, http.StatusConflict, "external_run_terminal", err)
	case errors.As(err, new(externalRunInputError)):
		apierr.Write(w, http.StatusBadRequest, err)
	default:
		apierr.Write(w, http.StatusInternalServerError, err)
	}
}

func (s *Service) todoExternalRunRoute() {
	s.handleTodoAndTask("PUT /api/v1/todos/{id}/external-run", assistantwire.RouteTaskPutExternalRun, func(w http.ResponseWriter, r *http.Request) {
		if !todoWriter(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
			return
		}
		if !taskItemRequest(r) && !s.settings(r.Context()).todosV2On() {
			apierr.WriteCode(w, http.StatusConflict, "todos_v2_required", errors.New("external runs require todos_v2 to be enabled"))
			return
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
		dec.DisallowUnknownFields()
		in, err := readExternalRunWrite(dec, taskItemRequest(r))
		if err != nil {
			writeBodyErr(w, err, err)
			return
		}
		todo, changed, err := s.putTodoExternalRun(r.Context(), strings.TrimSpace(r.PathValue("id")), in, externalRunUpsert)
		if err != nil {
			externalRunRouteError(w, err)
			return
		}
		s.writeExternalRunReply(w, r, todo, changed)
	})

	s.handleTodoAndTask("DELETE /api/v1/todos/{id}/external-run", assistantwire.RouteTaskClearExternalRun, func(w http.ResponseWriter, r *http.Request) {
		if !todoWriter(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
			return
		}
		if !taskItemRequest(r) && !s.settings(r.Context()).todosV2On() {
			apierr.WriteCode(w, http.StatusConflict, "todos_v2_required", errors.New("external runs require todos_v2 to be enabled"))
			return
		}
		todo, changed, err := s.clearTodoExternalRun(r.Context(), strings.TrimSpace(r.PathValue("id")))
		if err != nil {
			externalRunRouteError(w, err)
			return
		}
		s.writeExternalRunReply(w, r, todo, changed)
	})
}

func readExternalRunWrite(dec *json.Decoder, core bool) (assistantwire.TodoExternalRun, error) {
	if !core {
		var run assistantwire.TodoExternalRun
		err := dec.Decode(&run)
		return run, err
	}
	var run assistantwire.TaskExternalRun
	if err := dec.Decode(&run); err != nil {
		return assistantwire.TodoExternalRun{}, err
	}
	return todoExternalRunFromTask(run), nil
}

func todoExternalRunFromTask(run assistantwire.TaskExternalRun) assistantwire.TodoExternalRun {
	return assistantwire.TodoExternalRun{
		Source: run.Source.String(), RunID: assistantwire.TodoExternalRunID(run.RunID), Status: assistantwire.TodoExternalRunStatus(run.Status),
		UpdatedAt: run.UpdatedAt, Summary: string(run.Summary), URL: string(run.URL),
	}
}

func (s *Service) writeExternalRunReply(w http.ResponseWriter, r *http.Request, todo Todo, changed bool) {
	if taskItemRequest(r) {
		apierr.WriteJSON(w, assistantwire.TaskExternalRunReply{Task: s.taskWritten(todo), Changed: changed})
		return
	}
	apierr.WriteJSON(w, map[string]any{"todo": todo, "changed": changed})
}

func (s *Service) toolTodoExternalRun(ctx context.Context, args json.RawMessage) (string, error) {
	var a struct {
		ID        string `json:"id"`
		Action    string `json:"action"`
		Source    string `json:"source"`
		RunID     string `json:"run_id"`
		Status    string `json:"status"`
		Summary   string `json:"summary"`
		URL       string `json:"url"`
		UpdatedAt string `json:"updated_at"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("arguments: %w", err)
	}
	if !s.settings(ctx).todosV2On() {
		return "", errors.New("todo_external_run requires todos_v2 to be enabled")
	}
	id := strings.TrimSpace(a.ID)
	if id == "" {
		return "", errors.New("id is required")
	}
	switch strings.ToLower(strings.TrimSpace(a.Action)) {
	case "unlink":
		todo, changed, err := s.clearTodoExternalRun(ctx, id)
		if err != nil {
			return "", err
		}
		if !changed {
			return "No external run was linked: " + todoLine(todo, time.Now(), s.location(ctx)), nil
		}
		return "Unlinked the external run; the to-do remains: " + todoLine(todo, time.Now(), s.location(ctx)), nil
	case "link", "update":
	default:
		return "", errors.New("action must be link, update or unlink")
	}
	updated, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(a.UpdatedAt))
	if err != nil {
		return "", fmt.Errorf("updated_at must be RFC 3339: %w", err)
	}
	in := assistantwire.TodoExternalRun{
		Source: a.Source, RunID: assistantwire.TodoExternalRunID(a.RunID), Status: assistantwire.TodoExternalRunStatus(a.Status),
		Summary: a.Summary, URL: a.URL, UpdatedAt: updated,
	}
	in, err = externalbindingadapt.ExternalRun(in)
	if err != nil {
		return "", err
	}
	_, ok := s.todoNow(id)
	if !ok {
		return "", fmt.Errorf("no to-do %q: todo_list has their ids", id)
	}
	action := strings.ToLower(strings.TrimSpace(a.Action))
	mode := externalRunUpsert
	if action == "link" {
		mode = externalRunLink
	} else if action == "update" {
		mode = externalRunUpdate
	}
	todo, changed, err := s.putTodoExternalRun(ctx, id, in, mode)
	if err != nil {
		if errors.Is(err, errTodoExternalRunNotLinked) {
			return "", fmt.Errorf("the to-do is not linked to %s/%s: %w", strings.TrimSpace(a.Source), strings.TrimSpace(a.RunID), err)
		}
		return "", err
	}
	verb := "Updated"
	if !changed {
		verb = "Already current:"
	}
	if todo.ExternalRun == nil {
		return verb + " the external run was unlinked: " + todoLine(todo, time.Now(), s.location(ctx)), nil
	}
	return verb + " external run " + todo.ExternalRun.Source + "/" + clip(oneLine(string(todo.ExternalRun.RunID)), 160) + " (" + string(todo.ExternalRun.Status) + "): " +
		todoLine(todo, time.Now(), s.location(ctx)), nil
}
