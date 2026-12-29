package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/task/lifecycleapi"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// recoveryTestStore wraps dispositionTestStore with an atomic in-memory RecoverTodoCancellation
// implementation so direct App/HTTP owner-cancellation recovery, rollback, restart, split
// supervision, and -race concurrency can be verified end-to-end without requiring PostgreSQL.
type recoveryTestStore struct {
	*dispositionTestStore
	failCommit error
}

func newRecoveryTestStore() *recoveryTestStore {
	return &recoveryTestStore{dispositionTestStore: newDispositionTestStore()}
}

func waitGroupBoundedIntegration(t *testing.T, wg *sync.WaitGroup, timeout time.Duration, label string) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		t.Fatalf("%s timed out after %v", label, timeout)
	}
}

func (s *recoveryTestStore) DeleteTodo(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, ok := s.todos[id]; !ok {
		return db.ErrTodoNotFound
	}
	delete(s.todos, id)
	delete(s.sups, id)
	return nil
}

func recoveryRowCompletedNonCancelled(cur db.TodoRow) bool {
	if cur.DoneAt == nil {
		return false
	}
	switch cur.DoneBy {
	case db.DoneByCancelled:
		return false
	case db.DoneByReview, db.DoneByAuto, db.DoneByReported:
		return true
	case "":
		return cur.StartError == ""
	default:
		return true
	}
}

func (s *recoveryTestStore) SetTodoDecisionSupersedes(ctx context.Context, todoID, id, supersedesID string, at time.Time) (*db.TodoDecisionRow, time.Time, error) {
	if err := ctx.Err(); err != nil {
		return nil, time.Time{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, time.Time{}, err
	}
	cur, ok := s.todos[todoID]
	if !ok {
		return nil, time.Time{}, db.ErrDecisionNotFound
	}
	idx := -1
	for i := range s.decisions {
		if s.decisions[i].TodoID == todoID && s.decisions[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, time.Time{}, db.ErrDecisionNotFound
	}
	if supersedesID != "" {
		if supersedesID == id {
			return nil, time.Time{}, db.ErrDecisionSupersede
		}
		targetIdx := -1
		for i := range s.decisions {
			if s.decisions[i].TodoID == todoID && s.decisions[i].ID == supersedesID {
				targetIdx = i
				break
			}
		}
		if targetIdx < 0 || s.decisions[targetIdx].CreatedAt.After(s.decisions[idx].CreatedAt) {
			return nil, time.Time{}, db.ErrDecisionSupersede
		}
	}
	s.decisions[idx].SupersedesID = supersedesID
	// Recompute SupersededBy across todoID.
	for i := range s.decisions {
		if s.decisions[i].TodoID == todoID {
			s.decisions[i].SupersededBy = ""
		}
	}
	for _, d := range s.decisions {
		if d.TodoID == todoID && d.SupersedesID != "" {
			for i := range s.decisions {
				if s.decisions[i].TodoID == todoID && s.decisions[i].ID == d.SupersedesID {
					s.decisions[i].SupersededBy = d.ID
				}
			}
		}
	}
	stamp := at.UTC().Truncate(time.Microsecond)
	if !stamp.After(cur.UpdatedAt.UTC().Truncate(time.Microsecond)) {
		stamp = cur.UpdatedAt.UTC().Truncate(time.Microsecond).Add(time.Microsecond)
	}
	cur.UpdatedAt = stamp
	s.todos[todoID] = cur
	cp := s.decisions[idx]
	return &cp, stamp, nil
}

func (s *recoveryTestStore) IssueOwnerCancelIntent(
	ctx context.Context,
	id string,
	version *int64,
	plan func(db.TodoRow, []db.TodoDecisionRow, []db.TodoSupervisionRow) (db.TodoDecisionRow, bool, error),
) (db.TodoDecisionRow, bool, error) {
	if err := ctx.Err(); err != nil {
		return db.TodoDecisionRow{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return db.TodoDecisionRow{}, false, err
	}

	cur, ok := s.todos[id]
	if !ok {
		return db.TodoDecisionRow{}, false, db.ErrTodoNotFound
	}
	if err := db.CheckExpectedVersion(version, cur.StateRevision); err != nil {
		return db.TodoDecisionRow{}, false, err
	}
	if cur.Kind == db.KindConcern {
		if cur.DoneAt == nil {
			return db.TodoDecisionRow{}, false, db.ErrConcernUnreported
		}
		return db.TodoDecisionRow{}, false, db.ErrTodoStateConflict
	}
	if recoveryRowCompletedNonCancelled(cur) {
		return db.TodoDecisionRow{}, false, db.ErrTodoStateConflict
	}
	allDecisions := s.allDecisionsLocked(id)
	sources := s.followUpSourcesLocked(id)
	decision, shouldInsert, err := plan(cur, allDecisions, sources)
	if err != nil {
		return db.TodoDecisionRow{}, false, err
	}
	if !shouldInsert {
		return decision, false, nil
	}
	if decision.TodoID != id || decision.ID == "" || decision.Source != db.DecisionManual {
		return db.TodoDecisionRow{}, false, db.ErrTodoStateConflict
	}
	decision.CreatedAt = db.MonotonicTodoRecoveryTimestamp(decision.CreatedAt, cur, allDecisions, db.TodoDecisionRow{})
	if decision.SupersedesID != "" {
		for i := range s.decisions {
			if s.decisions[i].TodoID == id && s.decisions[i].ID == decision.SupersedesID {
				s.decisions[i].SupersededBy = decision.ID
			}
		}
	}
	s.decisions = append(s.decisions, decision)
	cur.UpdatedAt = decision.CreatedAt
	s.todos[id] = cur
	return decision, true, nil
}

func (s *recoveryTestStore) allDecisionsLocked(id string) []db.TodoDecisionRow {
	supersededBy := map[string]string{}
	for _, d := range s.decisions {
		if d.TodoID == id && d.SupersedesID != "" {
			supersededBy[d.SupersedesID] = d.ID
		}
	}
	var out []db.TodoDecisionRow
	for _, d := range s.decisions {
		if d.TodoID != id {
			continue
		}
		if d.SupersededBy == "" {
			d.SupersededBy = supersededBy[d.ID]
		}
		out = append(out, d)
	}
	return out
}

func (s *recoveryTestStore) followUpSourcesLocked(id string) []db.TodoSupervisionRow {
	var sources []db.TodoSupervisionRow
	for _, sup := range s.sups {
		if len(sup.InvestigationFindings) == 0 {
			continue
		}
		var inv testInvestigationRecord
		if json.Unmarshal(sup.InvestigationFindings, &inv) != nil {
			continue
		}
		matched := false
		for _, item := range inv.Items {
			if fu, _ := item.Disposition["follow_up_todo_id"].(string); fu == id {
				matched = true
				break
			}
			if rawIDs, ok := item.Disposition["follow_up_todo_ids"].([]any); ok {
				for _, v := range rawIDs {
					if str, _ := v.(string); str == id {
						matched = true
						break
					}
				}
			}
		}
		if matched {
			sources = append(sources, sup)
		}
	}
	slices.SortFunc(sources, func(a, b db.TodoSupervisionRow) int { return strings.Compare(a.TodoID, b.TodoID) })
	return sources
}

func (s *recoveryTestStore) RecoverTodoCancellation(
	ctx context.Context,
	id, reason string,
	version *int64,
	at time.Time,
	remove bool,
	verify func(db.TodoRow, *db.TodoSupervisionRow, []db.TodoDecisionRow, json.RawMessage, []db.TodoSupervisionRow) (db.TodoDecisionRow, map[string][]int, error),
) (*db.TodoRow, []db.TodoSupervisionRow, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}

	cur, ok := s.todos[id]
	if !ok {
		return nil, nil, db.ErrTodoNotFound
	}
	if err := db.CheckExpectedVersion(version, cur.StateRevision); err != nil {
		return nil, nil, err
	}
	if cur.Kind == db.KindConcern {
		if cur.DoneAt == nil {
			return nil, nil, db.ErrConcernUnreported
		}
		return nil, nil, db.ErrTodoStateConflict
	}
	if recoveryRowCompletedNonCancelled(cur) {
		return nil, nil, db.ErrTodoStateConflict
	}
	var childSup *db.TodoSupervisionRow
	if sup, ok := s.sups[id]; ok {
		cp := sup
		childSup = &cp
	}
	allDecisions := s.allDecisionsLocked(id)
	activeDecisions := make([]db.TodoDecisionRow, 0, len(allDecisions))
	for _, d := range allDecisions {
		if d.SupersededBy == "" {
			activeDecisions = append(activeDecisions, d)
		}
	}
	var askRaw json.RawMessage
	if raw, ok := s.Raw("assistant.acceptance"); ok {
		var asks map[string]json.RawMessage
		if json.Unmarshal(raw, &asks) == nil {
			askRaw = asks[id]
		}
	}
	sources := s.followUpSourcesLocked(id)
	decision, items, err := verify(cur, childSup, activeDecisions, askRaw, sources)
	if err != nil {
		return nil, nil, err
	}
	if len(sources) == 0 || len(items) != len(sources) || decision.TodoID != id || decision.ID == "" {
		return nil, nil, db.ErrTodoStateConflict
	}
	if s.failCommit != nil {
		return nil, nil, s.failCommit
	}
	stamp := db.MonotonicTodoRecoveryTimestamp(at, cur, allDecisions, decision)
	updated := make([]db.TodoSupervisionRow, 0, len(sources))
	for _, src := range sources {
		patched, err := lifecycleapi.PatchSourceSupervisionForOwnerCancel(src, items[src.TodoID], id, decision, stamp, remove)
		if err != nil {
			return nil, nil, err
		}
		updated = append(updated, patched)
	}
	// Atomic apply in memory (equivalent to single SQL transaction commit).
	for _, src := range updated {
		s.sups[src.TodoID] = src
	}
	if remove {
		delete(s.todos, id)
		delete(s.sups, id)
		return &cur, updated, nil
	}
	if cur.DoneBy != db.DoneByCancelled {
		cur.ProjectCancelled(reason, stamp)
		s.todos[id] = cur
	}
	return &cur, updated, nil
}

func seedRecoveryAcceptanceAsk(t *testing.T, put func(context.Context, string, any) error, todoID string, askedAt, answeredAt time.Time, question, choice string) {
	t.Helper()
	askID := "todo:decision@" + askedAt.UTC().Format(time.RFC3339Nano)
	if err := put(t.Context(), "assistant.acceptance", map[string]any{
		todoID: map[string]any{
			"conclusion":    true,
			"outcome":       "decide",
			"asked_at":      askedAt.UTC(),
			"accepted_at":   answeredAt.UTC(),
			"reason":        question,
			"recommend":     "Continue",
			"chosen":        choice,
			"option_taken":  true,
			"text_delivery": "recorded_for_supervisor",
			"answer_receipt": map[string]any{
				"decision_asked_at": askedAt.UTC(),
				"choice":            choice,
				"answer":            choice,
				"source_message":    askID,
				"delivery":          "none",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
}

func ownerHTTPReq(method, target, body string, ownDevice bool) *http.Request {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set(assistantwire.RoleHeader, "full")
	if ownDevice {
		req.Header.Set(assistantwire.PersonHeader, "1")
	}
	return req
}

func seedInMemoryRecoveryFixture(t *testing.T, parentClosed bool, childSupervisor string) (*assistant.Service, *recoveryTestStore, db.TodoDecisionRow, time.Time) {
	t.Helper()
	store := newRecoveryTestStore()
	hub := &readonlyFollowupHub{
		cleanupTestHub: &cleanupTestHub{workspaceStartHub: newWorkspaceStartHub("/example/home", "/code/app")},
		items:          map[string][]proto.Item{},
	}
	hub.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant"},
		proto.Session{SessionID: "conv_other", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant"},
	)
	if err := store.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id": "server", "main": "conv1", "tasks_kernel": true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	const nextAction = "Inspect the synthetic retry logs"
	parentRow := db.TodoRow{
		ID: "todo_parent", Title: "Investigate retries", Origin: "conv1",
		ItemType: db.ItemTypeTask, CreatedAt: now, UpdatedAt: now,
	}
	state := "pending_review"
	if parentClosed {
		doneAt := now.Add(time.Second)
		parentRow.DoneAt = &doneAt
		parentRow.DoneBy = db.DoneByReview
		state = "accepted"
	}
	if err := store.CreateTodo(t.Context(), parentRow); err != nil {
		t.Fatal(err)
	}
	invRaw, _ := json.Marshal(testInvestigationRecord{
		Version: 1, Confirmed: 1, Round: 0, ReportedAt: now,
		Items: []testFindingRecord{{
			ID: "logs", Summary: "Retry logs missing", Next: nextAction, Source: "audit#1",
			Disposition: map[string]any{"id": "logs", "follow_up_todo_id": "todo_child"},
			ReportedAt:  now,
		}},
	})
	if err := store.PutTodoSupervision(t.Context(), db.TodoSupervisionRow{
		TodoID: "todo_parent", Supervisor: "conv1", State: state,
		DoneWhen: []string{}, Reviews: json.RawMessage(`[]`),
		InvestigationFindings: invRaw, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateTodo(t.Context(), db.TodoRow{
		ID: "todo_child", Title: nextAction, Origin: childSupervisor, PartOf: "todo_parent",
		ItemType: db.ItemTypeTask, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutTodoSupervision(t.Context(), db.TodoSupervisionRow{
		TodoID: "todo_child", Supervisor: childSupervisor, State: "needs_user",
		DoneWhen: []string{nextAction}, Reviews: json.RawMessage(`[{"verdict":"needs_user"}]`), UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	askedAt := now.Add(2 * time.Second)
	answeredAt := askedAt.Add(time.Second)
	askID := "todo:decision@" + askedAt.UTC().Format(time.RFC3339Nano)
	d := db.TodoDecisionRow{
		ID: "dec_stop", TodoID: "todo_child", Question: "Continue this follow-up?",
		Choice: "Stop work", Source: db.DecisionCard,
		SourceMessage: askID, AskID: askID, CreatedAt: answeredAt,
	}
	if _, err := store.InsertTodoDecision(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	seedRecoveryAcceptanceAsk(t, store.PutSetting, "todo_child", askedAt, answeredAt, d.Question, d.Choice)
	s := newService(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})
	return s, store, d, askedAt
}

func readMemInvestigation(t *testing.T, store *recoveryTestStore, parentID string) testInvestigationRecord {
	t.Helper()
	store.mu.Lock()
	sup := store.sups[parentID]
	store.mu.Unlock()
	var inv testInvestigationRecord
	if err := json.Unmarshal(sup.InvestigationFindings, &inv); err != nil {
		t.Fatalf("unmarshal %s findings: %v", parentID, err)
	}
	return inv
}

func TestDirectHTTPOwnerCancelRecoveryEndpoints(t *testing.T) {
	t.Run("post_cancel_requires_explicit_decision_and_owner_device", func(t *testing.T) {
		s, store, d, _ := seedInMemoryRecoveryFixture(t, false, "conv1")

		// Without owner_cancel_decision_id: MUST stay blocked 409 even though valid card exists.
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/cancel", `{"reason":"stop"}`, true))
		if rec.Code != http.StatusConflict {
			t.Fatalf("cancel without decision_id = %d %s, want 409", rec.Code, rec.Body.String())
		}

		// Non-owner device (missing PersonHeader) with decision_id: MUST fail 403.
		rec = httptest.NewRecorder()
		s.ServeHTTP(rec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/cancel", `{"owner_cancel_decision_id":"`+d.ID+`"}`, false))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("cancel from non-owner device = %d %s, want 403", rec.Code, rec.Body.String())
		}

		// Owner full device with exact decision_id: succeeds as cancelled and audits source.
		rec = httptest.NewRecorder()
		s.ServeHTTP(rec, ownerHTTPReq(http.MethodPost, "/api/v1/tasks/todo_child/cancel", `{"reason":"Owner stopped","owner_cancel_decision_id":"`+d.ID+`"}`, true))
		if rec.Code != http.StatusOK {
			t.Fatalf("cancel with explicit decision_id = %d %s, want 200", rec.Code, rec.Body.String())
		}
		store.mu.Lock()
		child := store.todos["todo_child"]
		store.mu.Unlock()
		if child.DoneAt == nil || child.DoneBy != db.DoneByCancelled {
			t.Fatalf("child not cancelled: %+v", child)
		}
		inv := readMemInvestigation(t, store, "todo_parent")
		if inv.Items[0].OwnerAbandonments["todo_child"].ID != d.ID || inv.Items[0].Disposition["follow_up_todo_id"] != "todo_child" {
			t.Fatalf("source audit missing or disposition mutated: %+v", inv)
		}
	})

	t.Run("patch_done_true_records_cancellation_and_preserves_close_guard", func(t *testing.T) {
		s, store, d, _ := seedInMemoryRecoveryFixture(t, false, "conv1")

		// Seed an active external wait so require_close_guard blocks without force.
		store.mu.Lock()
		c := store.todos["todo_child"]
		c.WaitingKind, c.WaitingOn = db.WaitingKindExternal, "ci run pending"
		store.todos["todo_child"] = c
		store.mu.Unlock()
		s = newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})

		// require_close_guard without force -> 409 todo_close_blocked, zero mutations.
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, ownerHTTPReq(http.MethodPatch, "/api/v1/todos/todo_child", `{"done":true,"require_close_guard":true,"owner_cancel_decision_id":"`+d.ID+`"}`, true))
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"todo_close_blocked"`) {
			t.Fatalf("guarded PATCH without force = %d %s, want 409 todo_close_blocked", rec.Code, rec.Body.String())
		}
		if inv := readMemInvestigation(t, store, "todo_parent"); len(inv.Items[0].OwnerAbandonments) != 0 {
			t.Fatalf("blocked PATCH mutated parent: %+v", inv)
		}

		// With force + force_reason -> succeeds as DoneByCancelled (NOT completed!).
		rec = httptest.NewRecorder()
		s.ServeHTTP(rec, ownerHTTPReq(http.MethodPatch, "/api/v1/todos/todo_child", `{"done":true,"require_close_guard":true,"force":true,"force_reason":"Owner abandoned","owner_cancel_decision_id":"`+d.ID+`"}`, true))
		if rec.Code != http.StatusOK {
			t.Fatalf("forced PATCH with decision_id = %d %s, want 200", rec.Code, rec.Body.String())
		}
		store.mu.Lock()
		child := store.todos["todo_child"]
		store.mu.Unlock()
		if child.DoneAt == nil || child.DoneBy != db.DoneByCancelled || child.DoneReason != "Owner abandoned" {
			t.Fatalf("PATCH done=true must record DoneByCancelled, got %+v", child)
		}
		inv := readMemInvestigation(t, store, "todo_parent")
		if inv.Items[0].OwnerAbandonments["todo_child"].ID != d.ID || inv.Items[0].Disposition["done"] != nil {
			t.Fatalf("PATCH recovery must audit abandonment without completion: %+v", inv)
		}
	})

	t.Run("delete_atomically_audits_and_survives_restart", func(t *testing.T) {
		for _, viaBody := range []bool{false, true} {
			name := "query_param"
			if viaBody {
				name = "json_body"
			}
			t.Run(name, func(t *testing.T) {
				s, store, d, _ := seedInMemoryRecoveryFixture(t, false, "conv1")
				target, body := "/api/v1/todos/todo_child?owner_cancel_decision_id="+d.ID, ""
				if viaBody {
					target, body = "/api/v1/todos/todo_child", `{"owner_cancel_decision_id":"`+d.ID+`"}`
				}
				rec := httptest.NewRecorder()
				s.ServeHTTP(rec, ownerHTTPReq(http.MethodDelete, target, body, true))
				if rec.Code != http.StatusOK {
					t.Fatalf("DELETE with decision_id = %d %s, want 200", rec.Code, rec.Body.String())
				}
				store.mu.Lock()
				_, exists := store.todos["todo_child"]
				store.mu.Unlock()
				if exists {
					t.Fatal("child still exists after DELETE recovery")
				}
				inv := readMemInvestigation(t, store, "todo_parent")
				if inv.Items[0].OwnerAbandonments["todo_child"].ID != d.ID || inv.Items[0].DeletedAbandonments["todo_child"] != d.ID {
					t.Fatalf("parent missing durable deleted abandonment: %+v", inv)
				}
				// Restart service against the same store and close parent.
				restarted := newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})
				raw, _ := json.Marshal(map[string]any{"todo_id": "todo_parent", "verdict": "accepted", "note": "Closed after owner abandonment.", "checks": []any{}})
				res := restarted.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: "server", SessionID: "conv1", Arguments: raw})
				if res.IsError {
					t.Fatalf("parent closeout after restart failed: %+v", res)
				}
			})
		}
	})
}

func TestDirectHTTPOwnerCancelRecoveryAfterRealCardAnswer(t *testing.T) {
	for _, tc := range []struct {
		name   string
		method string
		path   func(decisionID string) string
		body   func(decisionID string) string
		remove bool
	}{
		{
			name:   "post_cancel",
			method: http.MethodPost,
			path:   func(string) string { return "/api/v1/todos/todo_child/cancel" },
			body:   func(id string) string { return `{"reason":"Owner stopped","owner_cancel_decision_id":"` + id + `"}` },
		},
		{
			name:   "patch_done_as_cancel",
			method: http.MethodPatch,
			path:   func(string) string { return "/api/v1/todos/todo_child" },
			body:   func(id string) string { return `{"done":true,"owner_cancel_decision_id":"` + id + `"}` },
		},
		{
			name:   "delete",
			method: http.MethodDelete,
			path:   func(id string) string { return "/api/v1/todos/todo_child?owner_cancel_decision_id=" + id },
			body:   func(string) string { return "" },
			remove: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newRecoveryTestStore()
			hub := &readonlyFollowupHub{
				cleanupTestHub: &cleanupTestHub{workspaceStartHub: newWorkspaceStartHub("/example/home", "/code/app")},
				items:          map[string][]proto.Item{},
			}
			hub.setSessions("server",
				proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant"},
			)
			if err := store.PutSetting(t.Context(), "assistant", map[string]any{
				"machine_id": "server", "main": "conv1", "tasks_kernel": true,
			}); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
			const nextAction = "Inspect the synthetic retry logs"
			if err := store.CreateTodo(t.Context(), db.TodoRow{
				ID: "todo_parent", Title: "Investigate retries", Origin: "conv1",
				ItemType: db.ItemTypeTask, CreatedAt: now, UpdatedAt: now,
			}); err != nil {
				t.Fatal(err)
			}
			invRaw, _ := json.Marshal(testInvestigationRecord{
				Version: 1, Confirmed: 1, Round: 0, ReportedAt: now,
				Items: []testFindingRecord{{
					ID: "logs", Summary: "Retry logs missing", Next: nextAction, Source: "audit#1",
					Disposition: map[string]any{"id": "logs", "follow_up_todo_id": "todo_child"},
					ReportedAt:  now,
				}},
			})
			if err := store.PutTodoSupervision(t.Context(), db.TodoSupervisionRow{
				TodoID: "todo_parent", Supervisor: "conv1", State: "pending_review",
				DoneWhen: []string{}, Reviews: json.RawMessage(`[]`),
				InvestigationFindings: invRaw, UpdatedAt: now,
			}); err != nil {
				t.Fatal(err)
			}
			if err := store.CreateTodo(t.Context(), db.TodoRow{
				ID: "todo_child", Title: nextAction, Origin: "conv1", PartOf: "todo_parent",
				ItemType: db.ItemTypeTask, CreatedAt: now, UpdatedAt: now,
			}); err != nil {
				t.Fatal(err)
			}
			if err := store.PutTodoSupervision(t.Context(), db.TodoSupervisionRow{
				TodoID: "todo_child", Supervisor: "conv1", State: "needs_user",
				DoneWhen: []string{nextAction}, Reviews: json.RawMessage(`[{"verdict":"needs_user"}]`), UpdatedAt: now,
			}); err != nil {
				t.Fatal(err)
			}
			askedAt := now.Add(2 * time.Second)
			if err := store.PutSetting(t.Context(), "assistant.acceptance", map[string]any{
				"todo_child": map[string]any{
					"conclusion": true,
					"outcome":    "decide",
					"asked_at":   askedAt,
					"reason":     "Continue this follow-up?",
					"recommend":  "Continue",
					"options": []map[string]any{
						{"label": "Continue", "leads_to": "Keep working"},
						{"label": "Stop work", "leads_to": "Cancel this follow-up"},
					},
				},
			}); err != nil {
				t.Fatal(err)
			}

			s := newService(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})
			askID := "todo:decision@" + askedAt.UTC().Format(time.RFC3339Nano)
			ansRec := httptest.NewRecorder()
			s.ServeHTTP(ansRec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/asks/"+askID+"/answer", `{"option":"Stop work"}`, true))
			if ansRec.Code != http.StatusOK {
				t.Fatalf("real card answer route failed: %d %s", ansRec.Code, ansRec.Body.String())
			}

			// Verify the real answer path persisted a settled text_delivery marker in assistant.acceptance.
			rawAcc, ok := store.Raw("assistant.acceptance")
			if !ok {
				t.Fatal("assistant.acceptance missing after real card answer")
			}
			var asks map[string]struct {
				Chosen       string `json:"chosen"`
				TextDelivery string `json:"text_delivery"`
			}
			if err := json.Unmarshal(rawAcc, &asks); err != nil {
				t.Fatal(err)
			}
			if asks["todo_child"].Chosen != "Stop work" || asks["todo_child"].TextDelivery == "" {
				t.Fatalf("expected real card answer to settle chosen + non-empty text_delivery, got %+v", asks["todo_child"])
			}

			// Read the real recorded decision ID through GET /decisions.
			decRec := httptest.NewRecorder()
			s.ServeHTTP(decRec, ownerHTTPReq(http.MethodGet, "/api/v1/todos/todo_child/decisions", "", true))
			if decRec.Code != http.StatusOK {
				t.Fatalf("GET decisions = %d %s", decRec.Code, decRec.Body.String())
			}
			var decResp struct {
				Decisions []db.TodoDecisionRow `json:"decisions"`
			}
			if err := json.Unmarshal(decRec.Body.Bytes(), &decResp); err != nil || len(decResp.Decisions) != 1 {
				t.Fatalf("unexpected decisions response: err=%v body=%s", err, decRec.Body.String())
			}
			decisionID := decResp.Decisions[0].ID

			// Execute direct recovery through POST /cancel, PATCH {done: true}, or DELETE.
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, ownerHTTPReq(tc.method, tc.path(decisionID), tc.body(decisionID), true))
			if rec.Code != http.StatusOK {
				t.Fatalf("%s after real card answer = %d %s, want 200", tc.name, rec.Code, rec.Body.String())
			}
			inv := readMemInvestigation(t, store, "todo_parent")
			if inv.Items[0].OwnerAbandonments["todo_child"].ID != decisionID {
				t.Fatalf("%s: parent missing abandonment audit for %s: %+v", tc.name, decisionID, inv)
			}
			if tc.remove {
				if inv.Items[0].DeletedAbandonments["todo_child"] != decisionID {
					t.Fatalf("%s: parent missing deleted abandonment audit: %+v", tc.name, inv)
				}
			} else {
				store.mu.Lock()
				child := store.todos["todo_child"]
				store.mu.Unlock()
				if child.DoneAt == nil || child.DoneBy != db.DoneByCancelled {
					t.Fatalf("%s: child not cancelled: %+v", tc.name, child)
				}
			}
		})
	}
}

func TestDirectHTTPOwnerCancelRecoveryFailClosedAndRollback(t *testing.T) {
	t.Run("rejects_stale_round_and_forged_and_reopened_without_mutation", func(t *testing.T) {
		for _, mode := range []string{"older_ask_round", "newer_owner_decision", "agent_source", "reopened", "version_conflict"} {
			t.Run(mode, func(t *testing.T) {
				s, store, d, askedAt := seedInMemoryRecoveryFixture(t, false, "conv1")
				body := `{"owner_cancel_decision_id":"` + d.ID + `"}`
				switch mode {
				case "older_ask_round":
					seedRecoveryAcceptanceAsk(t, store.PutSetting, "todo_child", askedAt.Add(time.Minute), askedAt.Add(2*time.Minute), d.Question, d.Choice)
				case "newer_owner_decision":
					if _, err := store.InsertTodoDecision(t.Context(), db.TodoDecisionRow{
						ID: "dec_continue", TodoID: "todo_child", Question: d.Question,
						Choice: "Continue", Source: db.DecisionManual, CreatedAt: d.CreatedAt.Add(time.Second),
					}); err != nil {
						t.Fatal(err)
					}
				case "agent_source":
					store.mu.Lock()
					store.decisions[0].Source = db.DecisionAgent
					store.mu.Unlock()
				case "reopened":
					store.mu.Lock()
					reopen := d.CreatedAt.Add(time.Second)
					c := store.todos["todo_child"]
					c.ReopenedAt = &reopen
					store.todos["todo_child"] = c
					store.mu.Unlock()
				case "version_conflict":
					body = `{"owner_cancel_decision_id":"` + d.ID + `","expected_version":99}`
				}
				s = newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})
				rec := httptest.NewRecorder()
				s.ServeHTTP(rec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/cancel", body, true))
				if rec.Code != http.StatusConflict {
					t.Fatalf("%s: status=%d %s, want 409", mode, rec.Code, rec.Body.String())
				}
				if inv := readMemInvestigation(t, store, "todo_parent"); len(inv.Items[0].OwnerAbandonments) != 0 {
					t.Fatalf("%s: rejected recovery mutated parent: %+v", mode, inv)
				}
			})
		}
	})

	t.Run("atomic_rollback_on_commit_error_leaves_zero_partial_audits", func(t *testing.T) {
		s, store, d, _ := seedInMemoryRecoveryFixture(t, false, "conv1")
		store.failCommit = errors.New("injected commit failure")
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, ownerHTTPReq(http.MethodDelete, "/api/v1/todos/todo_child?owner_cancel_decision_id="+d.ID, "", true))
		if rec.Code == http.StatusOK {
			t.Fatalf("expected error on injected commit failure, got 200")
		}
		store.mu.Lock()
		_, exists := store.todos["todo_child"]
		store.mu.Unlock()
		if !exists {
			t.Fatal("child deleted despite commit failure")
		}
		if inv := readMemInvestigation(t, store, "todo_parent"); len(inv.Items[0].OwnerAbandonments) != 0 || len(inv.Items[0].DeletedAbandonments) != 0 {
			t.Fatalf("parent mutated despite rollback: %+v", inv)
		}
	})

	t.Run("delete_recovery_still_protects_outward_investigation_handoff", func(t *testing.T) {
		s, store, d, _ := seedInMemoryRecoveryFixture(t, false, "conv1")
		now := time.Now().UTC().Truncate(time.Second)
		// Give todo_child its own open investigation finding bound to todo_grandchild.
		if err := store.CreateTodo(t.Context(), db.TodoRow{
			ID: "todo_grandchild", Title: "Grandchild work", Origin: "conv1", PartOf: "todo_child",
			ItemType: db.ItemTypeTask, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		childInv, _ := json.Marshal(testInvestigationRecord{
			Version: 1, Confirmed: 1, ReportedAt: now,
			Items: []testFindingRecord{{
				ID: "gc", Summary: "Open grandchild finding", Next: "Grandchild work", Source: "audit#2",
				Disposition: map[string]any{"id": "gc", "follow_up_todo_id": "todo_grandchild"},
				ReportedAt:  now,
			}},
		})
		store.mu.Lock()
		sup := store.sups["todo_child"]
		sup.InvestigationFindings = childInv
		store.sups["todo_child"] = sup
		store.mu.Unlock()
		s = newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})

		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, ownerHTTPReq(http.MethodDelete, "/api/v1/todos/todo_child?owner_cancel_decision_id="+d.ID, "", true))
		if rec.Code != http.StatusConflict {
			t.Fatalf("DELETE child with open grandchild finding = %d %s, want 409", rec.Code, rec.Body.String())
		}
		if inv := readMemInvestigation(t, store, "todo_parent"); len(inv.Items[0].OwnerAbandonments) != 0 || len(inv.Items[0].DeletedAbandonments) != 0 {
			t.Fatalf("parent mutated despite outward handoff refusal: %+v", inv)
		}
	})
}

func TestSplitSupervisionOpenSourceBoundaryAndOwnerRecovery(t *testing.T) {
	// Parent is OPEN under conv1; follow-up was transferred to conv_other (live distinct supervisor).
	s, store, d, _ := seedInMemoryRecoveryFixture(t, false, "conv_other")

	// 1) Child supervisor conv_other MUST NOT review parent's findings.
	findingsArgs, _ := json.Marshal(map[string]any{
		"todo_id": "todo_parent", "verdict": "findings",
		"findings_review": map[string]any{"version": 1, "dispositions": []any{}},
	})
	if res := s.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: "server", SessionID: "conv_other", Arguments: findingsArgs}); !res.IsError {
		t.Fatalf("child supervisor unexpectedly reviewed parent findings: %+v", res)
	}

	// 2) Child supervisor conv_other MUST NOT unilaterally audit an OPEN source via task_review.
	cancelArgs, _ := json.Marshal(map[string]any{
		"todo_id": "todo_child", "verdict": "cancelled",
		"owner_cancel_decision_id": d.ID, "note": "Owner stopped follow-up.",
	})
	if res := s.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: "server", SessionID: "conv_other", Arguments: cancelArgs}); !res.IsError {
		t.Fatalf("child supervisor unexpectedly mutated open source without source supervision: %+v", res)
	}

	// 3) Owner directly recovers from their own full device with explicit owner_cancel_decision_id.
	// Parent stays OPEN under conv1 with original disposition intact; only the follow-up's audit is recorded.
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, ownerHTTPReq(http.MethodDelete, "/api/v1/todos/todo_child?owner_cancel_decision_id="+d.ID, "", true))
	if rec.Code != http.StatusOK {
		t.Fatalf("owner direct DELETE recovery across split supervision = %d %s, want 200", rec.Code, rec.Body.String())
	}
	store.mu.Lock()
	parentRow := store.todos["todo_parent"]
	parentSup := store.sups["todo_parent"]
	store.mu.Unlock()
	if parentRow.DoneAt != nil || parentSup.Supervisor != "conv1" {
		t.Fatalf("owner recovery altered open source ownership or closed it: row=%+v sup=%+v", parentRow, parentSup)
	}
	inv := readMemInvestigation(t, store, "todo_parent")
	if inv.Items[0].OwnerAbandonments["todo_child"].ID != d.ID || inv.Items[0].DeletedAbandonments["todo_child"] != d.ID ||
		inv.Items[0].Disposition["follow_up_todo_id"] != "todo_child" || inv.Items[0].Disposition["done"] != nil {
		t.Fatalf("unexpected source finding state after split-supervision owner recovery: %+v", inv)
	}

	// 4) Original source supervisor conv1 retains authority and can now close out parent cleanly.
	closeArgs, _ := json.Marshal(map[string]any{"todo_id": "todo_parent", "verdict": "accepted", "note": "Owner abandoned follow-up.", "checks": []any{}})
	if res := s.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: "server", SessionID: "conv1", Arguments: closeArgs}); res.IsError {
		t.Fatalf("source supervisor conv1 could not close parent after owner recovery: %+v", res)
	}
}

func TestDirectHTTPOwnerCancelRecoveryConcurrentRace(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	s, store, d, _ := seedInMemoryRecoveryFixture(t, false, "conv1")
	var wg sync.WaitGroup
	var deleteOK int
	var mu sync.Mutex

	for i := range 12 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			rec := httptest.NewRecorder()
			switch idx % 4 {
			case 0:
				s.ServeHTTP(rec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/cancel", `{"owner_cancel_decision_id":"`+d.ID+`"}`, true).WithContext(ctx))
				if rec.Code != http.StatusOK && rec.Code != http.StatusNotFound && rec.Code != http.StatusConflict {
					t.Errorf("cancel idx=%d unexpected status=%d body=%s", idx, rec.Code, rec.Body.String())
				}
			case 1:
				s.ServeHTTP(rec, ownerHTTPReq(http.MethodPatch, "/api/v1/todos/todo_child", `{"done":true,"owner_cancel_decision_id":"`+d.ID+`"}`, true).WithContext(ctx))
				if rec.Code != http.StatusOK && rec.Code != http.StatusNotFound && rec.Code != http.StatusConflict {
					t.Errorf("patch idx=%d unexpected status=%d body=%s", idx, rec.Code, rec.Body.String())
				}
			case 2:
				s.ServeHTTP(rec, ownerHTTPReq(http.MethodDelete, "/api/v1/todos/todo_child?owner_cancel_decision_id="+d.ID, "", true).WithContext(ctx))
				if rec.Code == http.StatusOK {
					mu.Lock()
					deleteOK++
					mu.Unlock()
				} else if rec.Code != http.StatusNotFound && rec.Code != http.StatusConflict {
					t.Errorf("delete idx=%d unexpected status=%d body=%s", idx, rec.Code, rec.Body.String())
				}
			case 3:
				s.ServeHTTP(rec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/cancel", `{"owner_cancel_decision_id":"dec_forged"}`, true).WithContext(ctx))
				if rec.Code != http.StatusConflict && rec.Code != http.StatusNotFound {
					t.Errorf("forged idx=%d status=%d body=%s, want 409 or 404", idx, rec.Code, rec.Body.String())
				}
			}
		}(i)
	}
	waitGroupBoundedIntegration(t, &wg, 10*time.Second, "concurrent direct HTTP owner cancel recovery")

	if deleteOK != 1 {
		t.Fatalf("expected exactly 1 winning DELETE, got %d", deleteOK)
	}
	inv := readMemInvestigation(t, store, "todo_parent")
	if inv.Items[0].OwnerAbandonments["todo_child"].ID != d.ID || inv.Items[0].DeletedAbandonments["todo_child"] != d.ID {
		t.Fatalf("concurrent race left inconsistent parent audit: %+v", inv)
	}
}

// TestDirectHTTPOwnerCancelRecoveryPostgresAtomicMultiParentAndRestart verifies the real
// PostgreSQL RecoverTodoCancellation transaction across multi-parent open/closed split
// supervision, direct cancel/patch/delete, restart persistence, and atomic rollback.
func TestDirectHTTPOwnerCancelRecoveryPostgresAtomicMultiParentAndRestart(t *testing.T) {
	t.Run("multi_parent_delete_atomic_and_survives_restart", func(t *testing.T) {
		database, store := openTerminalTestDB(t)
		now := time.Now().UTC().Truncate(time.Second)
		seedInvestigationParentAndFollowUps(t, database, store, "todo_p1", "f1", []string{"todo_shared"}, false, now)
		seedInvestigationParentAndFollowUps(t, database, store, "todo_p2", "f2", []string{"todo_shared"}, true, now)
		// Transfer child supervision to a different supervisor to cover split supervision too.
		if err := database.PutTodoSupervision(t.Context(), db.TodoSupervisionRow{
			TodoID: "todo_shared", Supervisor: "other-lead", State: "needs_user",
			DoneWhen: []string{"Inspect the failing webhook retry logs"}, Reviews: json.RawMessage(`[{"verdict":"needs_user"}]`), UpdatedAt: now.Add(time.Second),
		}); err != nil {
			t.Fatal(err)
		}
		askedAt := now.Add(2 * time.Second)
		d := insertOwnerCancelDecision(t, database, "todo_shared", "dec_shared", askedAt)
		seedRecoveryAcceptanceAsk(t, store.PutSetting, "todo_shared", askedAt, d.CreatedAt, d.Question, d.Choice)

		s := newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }})

		// Direct DELETE without decision_id fails 409.
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, ownerHTTPReq(http.MethodDelete, "/api/v1/todos/todo_shared", "", true))
		if rec.Code != http.StatusConflict {
			t.Fatalf("DELETE without decision_id = %d %s, want 409", rec.Code, rec.Body.String())
		}

		// Direct DELETE with explicit owner_cancel_decision_id from owner full device succeeds atomically.
		rec = httptest.NewRecorder()
		s.ServeHTTP(rec, ownerHTTPReq(http.MethodDelete, "/api/v1/todos/todo_shared?owner_cancel_decision_id="+d.ID, "", true))
		if rec.Code != http.StatusOK {
			t.Fatalf("DELETE with explicit decision_id = %d %s, want 200", rec.Code, rec.Body.String())
		}
		if _, err := database.GetTodo(t.Context(), "todo_shared"); !errors.Is(err, db.ErrTodoNotFound) {
			t.Fatalf("todo_shared still exists after atomic DELETE: %v", err)
		}
		for _, pid := range []string{"todo_p1", "todo_p2"} {
			inv := readPersistedInvestigation(t, database, pid)
			if inv.Items[0].OwnerAbandonments["todo_shared"].ID != d.ID || inv.Items[0].DeletedAbandonments["todo_shared"] != d.ID {
				t.Fatalf("%s missing durable atomic abandonment: %+v", pid, inv)
			}
		}

		// Restart service and verify open parent closes out and both parents delete cleanly.
		restarted := newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }})
		if res := reviewTaskTool(t, restarted, map[string]any{
			"todo_id": "todo_p1", "verdict": "accepted", "note": "Closed after owner abandonment.", "checks": []any{},
		}); res.IsError {
			t.Fatalf("p1 closeout after restart failed: %+v", res)
		}
		for _, pid := range []string{"todo_p1", "todo_p2"} {
			if rec := deleteTodoHTTP(restarted, pid); rec.Code != http.StatusOK {
				t.Fatalf("DELETE %s after restart = %d %s, want 200", pid, rec.Code, rec.Body.String())
			}
		}
	})

	t.Run("patch_done_true_cancels_atomically_and_rejects_second_parent_predating_decision", func(t *testing.T) {
		database, store := openTerminalTestDB(t)
		now := time.Now().UTC().Truncate(time.Second)
		seedInvestigationParentAndFollowUps(t, database, store, "todo_p1", "f1", []string{"todo_shared"}, false, now)
		// p2 finding reported AFTER the owner decision -> entire transaction must fail closed with zero mutations on p1!
		seedInvestigationParentAndFollowUps(t, database, store, "todo_p2", "f2", []string{"todo_shared"}, false, now.Add(10*time.Second))
		askedAt := now.Add(2 * time.Second)
		d := insertOwnerCancelDecision(t, database, "todo_shared", "dec_early", askedAt)
		seedRecoveryAcceptanceAsk(t, store.PutSetting, "todo_shared", askedAt, d.CreatedAt, d.Question, d.Choice)

		s := newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }})
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, ownerHTTPReq(http.MethodPatch, "/api/v1/todos/todo_shared", `{"done":true,"owner_cancel_decision_id":"`+d.ID+`"}`, true))
		if rec.Code != http.StatusConflict {
			t.Fatalf("PATCH with decision predating p2 = %d %s, want 409", rec.Code, rec.Body.String())
		}
		if inv1 := readPersistedInvestigation(t, database, "todo_p1"); len(inv1.Items[0].OwnerAbandonments) != 0 {
			t.Fatalf("p1 mutated despite p2 rejection: %+v", inv1)
		}
		if row, err := database.GetTodo(t.Context(), "todo_shared"); err != nil || row.DoneAt != nil {
			t.Fatalf("todo_shared closed despite rejection: %+v %v", row, err)
		}
	})

	t.Run("cardless_issue_owner_cancel_intent_then_delete_postgres", func(t *testing.T) {
		database, store := openTerminalTestDB(t)
		now := time.Now().UTC().Truncate(time.Second)
		seedInvestigationParentAndFollowUps(t, database, store, "todo_p1", "f1", []string{"todo_cardless"}, true, now)
		s := newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }})

		before, err := database.GetTodo(t.Context(), "todo_cardless")
		if err != nil {
			t.Fatalf("GetTodo before issue: %v", err)
		}

		// Stale expected_version fails with 409 version_conflict before mutating decisions.
		staleRec := httptest.NewRecorder()
		s.ServeHTTP(staleRec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_cardless/decisions",
			fmt.Sprintf(`{"owner_cancel_intent":true,"expected_version":%d,"reason":"Stale"}`, before.StateRevision+1), true))
		if staleRec.Code != http.StatusConflict || !strings.Contains(staleRec.Body.String(), `"version_conflict"`) {
			t.Fatalf("stale expected_version = %d %s, want 409 version_conflict", staleRec.Code, staleRec.Body.String())
		}

		issueRec := httptest.NewRecorder()
		s.ServeHTTP(issueRec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_cardless/decisions",
			fmt.Sprintf(`{"owner_cancel_intent":true,"expected_version":%d,"reason":"No longer needed"}`, before.StateRevision), true))
		if issueRec.Code != http.StatusOK {
			t.Fatalf("issue owner_cancel_intent = %d %s, want 200", issueRec.Code, issueRec.Body.String())
		}
		var issued struct {
			Decision db.TodoDecisionRow `json:"decision"`
			Inserted bool               `json:"inserted"`
		}
		if err := json.Unmarshal(issueRec.Body.Bytes(), &issued); err != nil || !issued.Inserted || issued.Decision.ID == "" {
			t.Fatalf("unexpected issued payload: err=%v body=%s", err, issueRec.Body.String())
		}

		// Verify issuance did not advance StateRevision and strictly advanced UpdatedAt.
		afterIssue, err := database.GetTodo(t.Context(), "todo_cardless")
		if err != nil {
			t.Fatalf("GetTodo after issue: %v", err)
		}
		if afterIssue.StateRevision != before.StateRevision {
			t.Fatalf("owner_cancel_intent advanced state_revision from %d to %d", before.StateRevision, afterIssue.StateRevision)
		}
		if !afterIssue.UpdatedAt.After(before.UpdatedAt) {
			t.Fatalf("owner_cancel_intent did not advance updated_at: before=%v after=%v", before.UpdatedAt, afterIssue.UpdatedAt)
		}

		delRec := httptest.NewRecorder()
		s.ServeHTTP(delRec, ownerHTTPReq(http.MethodDelete,
			fmt.Sprintf("/api/v1/todos/todo_cardless?owner_cancel_decision_id=%s&expected_version=%d", issued.Decision.ID, before.StateRevision), "", true))
		if delRec.Code != http.StatusOK {
			t.Fatalf("cardless DELETE with minted decision = %d %s, want 200", delRec.Code, delRec.Body.String())
		}
		if _, err := database.GetTodo(t.Context(), "todo_cardless"); !errors.Is(err, db.ErrTodoNotFound) {
			t.Fatalf("todo_cardless still exists after cardless DELETE: %v", err)
		}
		inv := readPersistedInvestigation(t, database, "todo_p1")
		if inv.Items[0].OwnerAbandonments["todo_cardless"].ID != issued.Decision.ID || inv.Items[0].DeletedAbandonments["todo_cardless"] != issued.Decision.ID {
			t.Fatalf("parent missing cardless abandonment audit: %+v", inv)
		}
	})

	t.Run("cardless_issue_owner_cancel_intent_then_cancel_postgres", func(t *testing.T) {
		database, store := openTerminalTestDB(t)
		now := time.Now().UTC().Truncate(time.Second)
		seedInvestigationParentAndFollowUps(t, database, store, "todo_p_cancel", "f1", []string{"todo_cardless_cancel"}, false, now)
		s := newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }})

		before, err := database.GetTodo(t.Context(), "todo_cardless_cancel")
		if err != nil {
			t.Fatalf("GetTodo before issue: %v", err)
		}
		issueRec := httptest.NewRecorder()
		s.ServeHTTP(issueRec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_cardless_cancel/decisions",
			fmt.Sprintf(`{"owner_cancel_intent":true,"expected_version":%d,"reason":"Stop via PG"}`, before.StateRevision), true))
		if issueRec.Code != http.StatusOK {
			t.Fatalf("issue intent = %d %s, want 200", issueRec.Code, issueRec.Body.String())
		}
		var issued struct {
			Decision db.TodoDecisionRow `json:"decision"`
			Inserted bool               `json:"inserted"`
		}
		if err := json.Unmarshal(issueRec.Body.Bytes(), &issued); err != nil || !issued.Inserted || issued.Decision.ID == "" {
			t.Fatalf("unexpected issued payload: err=%v body=%s", err, issueRec.Body.String())
		}
		afterIssue, err := database.GetTodo(t.Context(), "todo_cardless_cancel")
		if err != nil {
			t.Fatal(err)
		}
		if afterIssue.StateRevision != before.StateRevision || !afterIssue.UpdatedAt.After(before.UpdatedAt) {
			t.Fatalf("after issue rev=%d updated=%v, before rev=%d updated=%v", afterIssue.StateRevision, afterIssue.UpdatedAt, before.StateRevision, before.UpdatedAt)
		}

		cancelRec := httptest.NewRecorder()
		s.ServeHTTP(cancelRec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_cardless_cancel/cancel",
			fmt.Sprintf(`{"owner_cancel_decision_id":%q,"expected_version":%d,"reason":"Stop via PG"}`, issued.Decision.ID, before.StateRevision), true))
		if cancelRec.Code != http.StatusOK {
			t.Fatalf("cardless POST cancel = %d %s, want 200", cancelRec.Code, cancelRec.Body.String())
		}
		afterCancel, err := database.GetTodo(t.Context(), "todo_cardless_cancel")
		if err != nil {
			t.Fatal(err)
		}
		if afterCancel.DoneAt == nil || afterCancel.DoneBy != db.DoneByCancelled ||
			afterCancel.StateRevision != before.StateRevision+1 ||
			!afterCancel.DoneAt.After(issued.Decision.CreatedAt) ||
			!afterCancel.UpdatedAt.After(afterIssue.UpdatedAt) {
			t.Fatalf("post-cancel monotonic state mismatch: after=%+v decision=%v afterIssue=%v", afterCancel, issued.Decision.CreatedAt, afterIssue.UpdatedAt)
		}
		inv := readPersistedInvestigation(t, database, "todo_p_cancel")
		if inv.Items[0].OwnerAbandonments["todo_cardless_cancel"].ID != issued.Decision.ID {
			t.Fatalf("parent missing cardless cancel audit: %+v", inv)
		}
	})
}

const testCardlessMachine = "origin-primary"

func seedCardlessFollowUpFixture(t *testing.T, parentClosed bool, withChildSup bool) (*assistant.Service, *recoveryTestStore) {
	t.Helper()
	store := newRecoveryTestStore()
	wsHub := newWorkspaceStartHub("/workspace/home", "/workspace/app")
	wsHub.hello.Assistant.MachineID = testCardlessMachine
	wsHub.devices = []assistant.Device{
		{ID: testCardlessMachine, Name: "Primary", Home: "/workspace/home", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
	}
	wsHub.sessions = map[string][]proto.Session{
		testCardlessMachine: {{
			SessionID: "conv1", MachineID: testCardlessMachine, Assistant: true, Status: proto.StatusIdle, Cwd: "/workspace/persona/assistant",
		}},
	}
	hub := &readonlyFollowupHub{
		cleanupTestHub: &cleanupTestHub{workspaceStartHub: wsHub},
		items:          map[string][]proto.Item{},
	}
	if err := store.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id": testCardlessMachine, "main": "conv1", "tasks_kernel": true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	const nextAction = "Inspect the synthetic retry logs"
	parentRow := db.TodoRow{
		ID: "todo_parent", Title: "Investigate retries", Origin: "conv1",
		ItemType: db.ItemTypeTask, CreatedAt: now, UpdatedAt: now,
	}
	state := "pending_review"
	if parentClosed {
		doneAt := now.Add(time.Second)
		parentRow.DoneAt = &doneAt
		parentRow.DoneBy = db.DoneByReview
		state = "accepted"
	}
	if err := store.CreateTodo(t.Context(), parentRow); err != nil {
		t.Fatal(err)
	}
	invRaw, _ := json.Marshal(testInvestigationRecord{
		Version: 1, Confirmed: 1, Round: 0, ReportedAt: now,
		Items: []testFindingRecord{{
			ID: "logs", Summary: "Retry logs missing", Next: nextAction, Source: "audit#1",
			Disposition: map[string]any{"id": "logs", "follow_up_todo_id": "todo_child"},
			ReportedAt:  now,
		}},
	})
	if err := store.PutTodoSupervision(t.Context(), db.TodoSupervisionRow{
		TodoID: "todo_parent", Supervisor: "conv1", State: state,
		DoneWhen: []string{}, Reviews: json.RawMessage(`[]`),
		InvestigationFindings: invRaw, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateTodo(t.Context(), db.TodoRow{
		ID: "todo_child", Title: nextAction, Origin: "conv1", PartOf: "todo_parent",
		ItemType: db.ItemTypeTask, StateRevision: 2, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if withChildSup {
		if err := store.PutTodoSupervision(t.Context(), db.TodoSupervisionRow{
			TodoID: "todo_child", Supervisor: "conv1", State: "in_progress",
			DoneWhen: []string{nextAction}, Reviews: json.RawMessage(`[]`), UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	s := newService(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})
	return s, store
}

func TestOwnerCancelIntentCardlessDirectLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name         string
		parentClosed bool
		withChildSup bool
		issuePath    string
		actionMethod string
		actionPath   func(id string) string
		actionBody   func(id string) string
		remove       bool
	}{
		{
			name:         "closed_parent_agentless_post_cancel",
			parentClosed: true,
			withChildSup: false,
			issuePath:    "/api/v1/todos/todo_child/decisions",
			actionMethod: http.MethodPost,
			actionPath:   func(string) string { return "/api/v1/todos/todo_child/cancel" },
			actionBody: func(id string) string {
				return `{"reason":"Owner stopped","expected_version":2,"owner_cancel_decision_id":"` + id + `"}`
			},
		},
		{
			name:         "open_parent_tasks_alias_patch_done_as_cancel",
			parentClosed: false,
			withChildSup: true,
			issuePath:    "/api/v1/tasks/todo_child/decisions",
			actionMethod: http.MethodPatch,
			actionPath:   func(string) string { return "/api/v1/tasks/todo_child" },
			actionBody: func(id string) string {
				return `{"done":true,"expected_version":2,"owner_cancel_decision_id":"` + id + `"}`
			},
		},
		{
			name:         "closed_parent_agentless_delete",
			parentClosed: true,
			withChildSup: false,
			issuePath:    "/api/v1/todos/todo_child/decisions",
			actionMethod: http.MethodDelete,
			actionPath: func(id string) string {
				return "/api/v1/todos/todo_child?owner_cancel_decision_id=" + id + "&expected_version=2"
			},
			actionBody: func(string) string { return "" },
			remove:     true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, store := seedCardlessFollowUpFixture(t, tc.parentClosed, tc.withChildSup)

			// Minting owner_cancel_intent with matching expected_version succeeds without any cancellation card.
			issueRec := httptest.NewRecorder()
			s.ServeHTTP(issueRec, ownerHTTPReq(http.MethodPost, tc.issuePath, `{"owner_cancel_intent":true,"expected_version":2,"reason":"No longer needed"}`, true))
			if issueRec.Code != http.StatusOK {
				t.Fatalf("issue intent = %d %s, want 200", issueRec.Code, issueRec.Body.String())
			}
			var issued struct {
				Decision db.TodoDecisionRow `json:"decision"`
				Inserted bool               `json:"inserted"`
			}
			if err := json.Unmarshal(issueRec.Body.Bytes(), &issued); err != nil || !issued.Inserted || issued.Decision.ID == "" {
				t.Fatalf("unexpected issue response: err=%v body=%s", err, issueRec.Body.String())
			}
			if issued.Decision.Source != db.DecisionManual ||
				!taskapp.OwnerCancelIntentDecision(issued.Decision) ||
				!strings.HasPrefix(issued.Decision.SourceMessage, taskapp.OwnerCancelIntentPrefix+issued.Decision.ID+":scope:") ||
				issued.Decision.Question != taskapp.DefaultOwnerCancelIntentQuestion ||
				issued.Decision.Choice != taskapp.DefaultOwnerCancelIntentChoice {
				t.Fatalf("unexpected server-minted provenance or audit tokens: %+v", issued.Decision)
			}

			// Direct cancel without owner_cancel_decision_id STILL stays blocked 409 even after intent issuance.
			unlinkedRec := httptest.NewRecorder()
			s.ServeHTTP(unlinkedRec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/cancel", `{"reason":"no id"}`, true))
			if unlinkedRec.Code != http.StatusConflict {
				t.Fatalf("cancel without decision_id = %d %s, want 409", unlinkedRec.Code, unlinkedRec.Body.String())
			}

			// Open parent STILL cannot be deleted before the follow-up is actually cancelled or deleted.
			if !tc.parentClosed {
				parentDelBlocked := httptest.NewRecorder()
				s.ServeHTTP(parentDelBlocked, ownerHTTPReq(http.MethodDelete, "/api/v1/todos/todo_parent", "", true))
				if parentDelBlocked.Code != http.StatusConflict {
					t.Fatalf("open parent deleted before follow-up was cancelled: %d %s, want 409", parentDelBlocked.Code, parentDelBlocked.Body.String())
				}
			}

			// Execute cancel, done-as-cancel, or delete with the minted ID and unchanged expected_version=2.
			actRec := httptest.NewRecorder()
			s.ServeHTTP(actRec, ownerHTTPReq(tc.actionMethod, tc.actionPath(issued.Decision.ID), tc.actionBody(issued.Decision.ID), true))
			if actRec.Code != http.StatusOK {
				t.Fatalf("%s with minted decision = %d %s, want 200", tc.name, actRec.Code, actRec.Body.String())
			}
			inv := readMemInvestigation(t, store, "todo_parent")
			if inv.Items[0].OwnerAbandonments["todo_child"].ID != issued.Decision.ID {
				t.Fatalf("parent missing abandonment audit: %+v", inv)
			}
			if tc.remove {
				if inv.Items[0].DeletedAbandonments["todo_child"] != issued.Decision.ID {
					t.Fatalf("parent missing deleted abandonment audit: %+v", inv)
				}
			} else {
				store.mu.Lock()
				child := store.todos["todo_child"]
				store.mu.Unlock()
				if child.DoneAt == nil || child.DoneBy != db.DoneByCancelled {
					t.Fatalf("child not cancelled: %+v", child)
				}
			}
			if !tc.parentClosed {
				restarted := newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})
				closeArgs, _ := json.Marshal(map[string]any{"todo_id": "todo_parent", "verdict": "accepted", "note": "Closed after owner abandonment", "checks": []any{}})
				if res := restarted.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: testCardlessMachine, SessionID: "conv1", Arguments: closeArgs}); res.IsError {
					t.Fatalf("open parent closeout after restart failed: %+v", res)
				}
			}
		})
	}
}

func TestOwnerCancelIntentSecurityBoundariesAndParentDropGuard(t *testing.T) {
	t.Run("non_full_devices_agent_and_anonymous_rejected", func(t *testing.T) {
		s, store := seedCardlessFollowUpFixture(t, true, true)

		for _, tc := range []struct {
			name     string
			hdrs     map[string]string
			wantCode int
		}{
			{name: "anonymous", hdrs: map[string]string{}, wantCode: http.StatusForbidden},
			{name: "hub_master_no_person", hdrs: map[string]string{assistantwire.RoleHeader: "full"}, wantCode: http.StatusForbidden},
			{name: "readonly", hdrs: map[string]string{assistantwire.RoleHeader: "readonly", assistantwire.PersonHeader: "1"}, wantCode: http.StatusForbidden},
			{name: "answer_only", hdrs: map[string]string{assistantwire.RoleHeader: "answer", assistantwire.PersonHeader: "1"}, wantCode: http.StatusForbidden},
			{name: "spoofed_extension_with_full", hdrs: map[string]string{assistantwire.RoleHeader: "full", assistantwire.PersonHeader: "1", assistantwire.ExtensionHeader: "ext-a"}, wantCode: http.StatusForbidden},
		} {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/todo_child/decisions", strings.NewReader(`{"owner_cancel_intent":true,"expected_version":2}`))
			for k, v := range tc.hdrs {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, req)
			if rec.Code != tc.wantCode {
				t.Fatalf("%s: status=%d body=%s, want %d", tc.name, rec.Code, rec.Body.String(), tc.wantCode)
			}
		}

		// Extension caller is refused fail-closed (scope middleware or 403 owner-device gate) and writes zero rows.
		extReq := httptest.NewRequest(http.MethodPost, "/api/v1/todos/todo_child/decisions", strings.NewReader(`{"owner_cancel_intent":true,"expected_version":2}`))
		extReq.Header.Set(assistantwire.RoleHeader, "extension")
		extReq.Header.Set(assistantwire.ExtensionHeader, "ext-a")
		extReq.Header.Set(assistantwire.PersonHeader, "1")
		extRec := httptest.NewRecorder()
		s.ServeHTTP(extRec, extReq)
		if extRec.Code == http.StatusOK || len(store.decisions) != 0 {
			t.Fatalf("extension unexpectedly succeeded or mutated decisions: status=%d body=%s decisions=%d", extRec.Code, extRec.Body.String(), len(store.decisions))
		}

		// Plain manual decision (even from owner full device with spoofed source_message JSON field)
		// cannot forge owner_cancel_intent provenance and is rejected by cancel/delete.
		manualRec := httptest.NewRecorder()
		s.ServeHTTP(manualRec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/decisions",
			`{"question":"Cancel this received investigation follow-up?","choice":"Cancel follow-up","source_message":"owner-cancel-intent:dec_fake"}`, true))
		if manualRec.Code != http.StatusOK {
			t.Fatalf("plain manual decision = %d %s", manualRec.Code, manualRec.Body.String())
		}
		var manualOut struct {
			Decision db.TodoDecisionRow `json:"decision"`
		}
		if err := json.Unmarshal(manualRec.Body.Bytes(), &manualOut); err != nil {
			t.Fatal(err)
		}
		if manualOut.Decision.SourceMessage != "" {
			t.Fatalf("client smuggled source_message: %+v", manualOut.Decision)
		}
		cancelRec := httptest.NewRecorder()
		s.ServeHTTP(cancelRec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/cancel", `{"owner_cancel_decision_id":"`+manualOut.Decision.ID+`"}`, true))
		if cancelRec.Code != http.StatusConflict {
			t.Fatalf("plain manual decision accepted for cancel: %d %s", cancelRec.Code, cancelRec.Body.String())
		}

		// Agent-authored decision (DecisionAgent) is also rejected by cancel/delete.
		if _, err := store.InsertTodoDecision(t.Context(), db.TodoDecisionRow{
			ID: "dec_agent_try", TodoID: "todo_child", Question: "Cancel?", Choice: "Cancel follow-up",
			Source: db.DecisionAgent, SourceMachine: testCardlessMachine, SourceSession: "session-agent", CreatedAt: time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
		agentCancelRec := httptest.NewRecorder()
		s.ServeHTTP(agentCancelRec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/cancel", `{"owner_cancel_decision_id":"dec_agent_try"}`, true))
		if agentCancelRec.Code != http.StatusConflict {
			t.Fatalf("agent decision accepted for cancel: %d %s", agentCancelRec.Code, agentCancelRec.Body.String())
		}
	})

	t.Run("expected_version_conflict_and_parent_drop_guard_intact", func(t *testing.T) {
		s, store := seedCardlessFollowUpFixture(t, false, true)

		// Wrong expected_version returns 409 version_conflict and writes no decision row.
		staleRec := httptest.NewRecorder()
		s.ServeHTTP(staleRec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/decisions", `{"owner_cancel_intent":true,"expected_version":1}`, true))
		if staleRec.Code != http.StatusConflict || !strings.Contains(staleRec.Body.String(), `"version_conflict"`) || !strings.Contains(staleRec.Body.String(), `"current_version":2`) {
			t.Fatalf("stale expected_version = %d %s, want 409 version_conflict current_version=2", staleRec.Code, staleRec.Body.String())
		}

		// Parent task itself is NOT a received investigation follow-up: owner_cancel_intent rejected 409.
		parentRec := httptest.NewRecorder()
		s.ServeHTTP(parentRec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_parent/decisions", `{"owner_cancel_intent":true,"expected_version":0,"question":"Drop investigation finding logs?","choice":"Drop","reason":"Try bypass"}`, true))
		if parentRec.Code != http.StatusConflict {
			t.Fatalf("owner_cancel_intent on parent = %d %s, want 409", parentRec.Code, parentRec.Body.String())
		}

		// Issuing owner_cancel_intent on follow-up with finding-drop wording still mints cancel-intent provenance
		// and CANNOT be used as owner_drop_decision_id on the parent task.
		issueRec := httptest.NewRecorder()
		s.ServeHTTP(issueRec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/decisions", `{"owner_cancel_intent":true,"expected_version":2,"question":"Drop investigation finding logs?","choice":"Drop","reason":"No longer needed"}`, true))
		if issueRec.Code != http.StatusOK {
			t.Fatalf("issue intent = %d %s", issueRec.Code, issueRec.Body.String())
		}
		var issued struct {
			Decision db.TodoDecisionRow `json:"decision"`
		}
		if err := json.Unmarshal(issueRec.Body.Bytes(), &issued); err != nil {
			t.Fatal(err)
		}
		dropArgs, _ := json.Marshal(map[string]any{
			"todo_id": "todo_parent",
			"verdict": "findings",
			"findings_review": map[string]any{
				"version": 1,
				"dispositions": []map[string]any{{
					"id":                     "logs",
					"owner_drop_decision_id": issued.Decision.ID,
				}},
			},
		})
		if res := s.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: testCardlessMachine, SessionID: "conv1", Arguments: dropArgs}); !res.IsError {
			t.Fatalf("cancel-intent decision unexpectedly bypassed parent owner_drop_decision_id guard: %+v", res)
		}

		// Supervisor task_review(verdict="cancelled", owner_cancel_decision_id=...) CAN consume the minted intent on todo_child.
		revCancelArgs, _ := json.Marshal(map[string]any{
			"todo_id":                  "todo_child",
			"verdict":                  "cancelled",
			"owner_cancel_decision_id": issued.Decision.ID,
			"note":                     "Owner confirmed follow-up cancellation.",
		})
		if res := s.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: testCardlessMachine, SessionID: "conv1", Arguments: revCancelArgs}); res.IsError {
			t.Fatalf("supervisor task_review cancel with minted intent failed: %+v", res)
		}
		inv := readMemInvestigation(t, store, "todo_parent")
		if inv.Items[0].OwnerAbandonments["todo_child"].ID != issued.Decision.ID {
			t.Fatalf("parent missing abandonment audit after supervisor cancel: %+v", inv)
		}
	})

	t.Run("minted_intent_preserves_outward_parent_delete_and_close_guards", func(t *testing.T) {
		s, store := seedCardlessFollowUpFixture(t, false, true)
		now := time.Now().UTC().Truncate(time.Second)

		// Add an active external wait and an outward open grandchild finding on todo_child.
		if err := store.CreateTodo(t.Context(), db.TodoRow{
			ID: "todo_grandchild", Title: "Grandchild work", Origin: "conv1", PartOf: "todo_child",
			ItemType: db.ItemTypeTask, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		childInv, _ := json.Marshal(testInvestigationRecord{
			Version: 1, Confirmed: 1, ReportedAt: now,
			Items: []testFindingRecord{{
				ID: "gc", Summary: "Open grandchild finding", Next: "Grandchild work", Source: "audit#2",
				Disposition: map[string]any{"id": "gc", "follow_up_todo_id": "todo_grandchild"},
				ReportedAt:  now,
			}},
		})
		store.mu.Lock()
		c := store.todos["todo_child"]
		c.WaitingKind, c.WaitingOn = db.WaitingKindExternal, "ci run pending"
		store.todos["todo_child"] = c
		sup := store.sups["todo_child"]
		sup.InvestigationFindings = childInv
		store.sups["todo_child"] = sup
		store.mu.Unlock()
		s = newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})

		issueRec := httptest.NewRecorder()
		s.ServeHTTP(issueRec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/decisions", `{"owner_cancel_intent":true,"expected_version":2}`, true))
		if issueRec.Code != http.StatusOK {
			t.Fatalf("issue intent = %d %s", issueRec.Code, issueRec.Body.String())
		}
		var issued struct {
			Decision db.TodoDecisionRow `json:"decision"`
		}
		if err := json.Unmarshal(issueRec.Body.Bytes(), &issued); err != nil {
			t.Fatal(err)
		}

		// DELETE with minted intent MUST stay blocked 409 because todo_child owns open grandchild finding.
		delRec := httptest.NewRecorder()
		s.ServeHTTP(delRec, ownerHTTPReq(http.MethodDelete, "/api/v1/todos/todo_child?owner_cancel_decision_id="+issued.Decision.ID+"&expected_version=2", "", true))
		if delRec.Code != http.StatusConflict {
			t.Fatalf("DELETE child with open grandchild = %d %s, want 409", delRec.Code, delRec.Body.String())
		}
		if inv := readMemInvestigation(t, store, "todo_parent"); len(inv.Items[0].OwnerAbandonments) != 0 {
			t.Fatalf("blocked DELETE mutated parent: %+v", inv)
		}

		// PATCH {done:true, require_close_guard:true} without force MUST stay blocked 409 todo_close_blocked.
		patchBlocked := httptest.NewRecorder()
		s.ServeHTTP(patchBlocked, ownerHTTPReq(http.MethodPatch, "/api/v1/todos/todo_child", `{"done":true,"require_close_guard":true,"expected_version":2,"owner_cancel_decision_id":"`+issued.Decision.ID+`"}`, true))
		if patchBlocked.Code != http.StatusConflict || !strings.Contains(patchBlocked.Body.String(), `"todo_close_blocked"`) {
			t.Fatalf("guarded PATCH without force = %d %s, want 409 todo_close_blocked", patchBlocked.Code, patchBlocked.Body.String())
		}
		if inv := readMemInvestigation(t, store, "todo_parent"); len(inv.Items[0].OwnerAbandonments) != 0 {
			t.Fatalf("blocked PATCH mutated parent: %+v", inv)
		}
	})

	t.Run("interaction_with_existing_valid_cancellation_card", func(t *testing.T) {
		s, store, card, _ := seedInMemoryRecoveryFixture(t, false, "conv1")

		// Issuing owner_cancel_intent when a valid card exists mints a newer intent decision.
		issueRec := httptest.NewRecorder()
		s.ServeHTTP(issueRec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/decisions", `{"owner_cancel_intent":true,"reason":"Confirm cancel directly"}`, true))
		if issueRec.Code != http.StatusOK {
			t.Fatalf("issue intent with existing card = %d %s", issueRec.Code, issueRec.Body.String())
		}
		var issued struct {
			Decision db.TodoDecisionRow `json:"decision"`
			Inserted bool               `json:"inserted"`
		}
		if err := json.Unmarshal(issueRec.Body.Bytes(), &issued); err != nil || !issued.Inserted || issued.Decision.ID == card.ID {
			t.Fatalf("unexpected intent after card: err=%v out=%+v", err, issued)
		}

		// Replaying the older card fails closed consistently on BOTH HTTP cancel AND supervisor task_review.
		staleCardRec := httptest.NewRecorder()
		s.ServeHTTP(staleCardRec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/cancel", `{"owner_cancel_decision_id":"`+card.ID+`"}`, true))
		if staleCardRec.Code != http.StatusConflict {
			t.Fatalf("HTTP older card after intent = %d %s, want 409", staleCardRec.Code, staleCardRec.Body.String())
		}
		staleCardReviewArgs, _ := json.Marshal(map[string]any{
			"todo_id":                  "todo_child",
			"verdict":                  "cancelled",
			"owner_cancel_decision_id": card.ID,
			"note":                     "Try stale card via task_review",
		})
		if res := s.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: "server", SessionID: "conv1", Arguments: staleCardReviewArgs}); !res.IsError {
			t.Fatalf("task_review accepted older card after newer owner_cancel_intent: %+v", res)
		}

		// Cancelling with the newly minted intent succeeds and audits parent cleanly.
		okRec := httptest.NewRecorder()
		s.ServeHTTP(okRec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/cancel", `{"owner_cancel_decision_id":"`+issued.Decision.ID+`"}`, true))
		if okRec.Code != http.StatusOK {
			t.Fatalf("cancel with intent after card = %d %s, want 200", okRec.Code, okRec.Body.String())
		}
		inv := readMemInvestigation(t, store, "todo_parent")
		if inv.Items[0].OwnerAbandonments["todo_child"].ID != issued.Decision.ID {
			t.Fatalf("parent audit mismatch: %+v", inv)
		}
	})

	t.Run("scope_change_late_bound_older_finding_rejected_by_http_and_task_review", func(t *testing.T) {
		s, store := seedCardlessFollowUpFixture(t, false, true)
		store.mu.Lock()
		baseTime := store.todos["todo_parent"].CreatedAt
		store.mu.Unlock()

		// Issue owner_cancel_intent while only todo_parent/logs is bound to todo_child.
		issueRec := httptest.NewRecorder()
		s.ServeHTTP(issueRec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/decisions", `{"owner_cancel_intent":true,"expected_version":2,"idempotency_key":"scope-k1"}`, true))
		if issueRec.Code != http.StatusOK {
			t.Fatalf("issue intent = %d %s", issueRec.Code, issueRec.Body.String())
		}
		var issued struct {
			Decision db.TodoDecisionRow `json:"decision"`
		}
		if err := json.Unmarshal(issueRec.Body.Bytes(), &issued); err != nil {
			t.Fatal(err)
		}

		// Now bind an OLDER finding (reported_at BEFORE issued.Decision.CreatedAt) from a second parent to todo_child.
		olderAt := baseTime.Add(-time.Second)
		if err := store.CreateTodo(t.Context(), db.TodoRow{
			ID: "todo_parent_2", Title: "Older investigation", Origin: "conv1",
			ItemType: db.ItemTypeTask, CreatedAt: olderAt, UpdatedAt: olderAt,
		}); err != nil {
			t.Fatal(err)
		}
		p2Inv, _ := json.Marshal(testInvestigationRecord{
			Version: 1, Confirmed: 1, Round: 0, ReportedAt: olderAt,
			Items: []testFindingRecord{{
				ID: "old_f2", Summary: "Older finding bound later", Next: "Inspect the synthetic retry logs", Source: "audit#old",
				Disposition: map[string]any{"id": "old_f2", "follow_up_todo_id": "todo_child"},
				ReportedAt:  olderAt,
			}},
		})
		if err := store.PutTodoSupervision(t.Context(), db.TodoSupervisionRow{
			TodoID: "todo_parent_2", Supervisor: "conv1", State: "pending_review",
			DoneWhen: []string{}, Reviews: json.RawMessage(`[]`), InvestigationFindings: p2Inv, UpdatedAt: time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
		s = newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})

		// HTTP direct cancel and delete MUST reject the old-scope intent with 409 and mutate zero parents.
		cancelRec := httptest.NewRecorder()
		s.ServeHTTP(cancelRec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/cancel", `{"owner_cancel_decision_id":"`+issued.Decision.ID+`"}`, true))
		if cancelRec.Code != http.StatusConflict {
			t.Fatalf("HTTP cancel with stale scope = %d %s, want 409", cancelRec.Code, cancelRec.Body.String())
		}
		delRec := httptest.NewRecorder()
		s.ServeHTTP(delRec, ownerHTTPReq(http.MethodDelete, "/api/v1/todos/todo_child?owner_cancel_decision_id="+issued.Decision.ID, "", true))
		if delRec.Code != http.StatusConflict {
			t.Fatalf("HTTP delete with stale scope = %d %s, want 409", delRec.Code, delRec.Body.String())
		}
		// Supervisor task_review(verdict="cancelled") MUST also reject the old-scope intent.
		revArgs, _ := json.Marshal(map[string]any{
			"todo_id":                  "todo_child",
			"verdict":                  "cancelled",
			"owner_cancel_decision_id": issued.Decision.ID,
			"note":                     "Try stale scope via task_review",
		})
		if res := s.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: testCardlessMachine, SessionID: "conv1", Arguments: revArgs}); !res.IsError {
			t.Fatalf("task_review accepted stale-scope intent after late-bound older finding: %+v", res)
		}
		if inv1 := readMemInvestigation(t, store, "todo_parent"); len(inv1.Items[0].OwnerAbandonments) != 0 {
			t.Fatalf("todo_parent mutated despite stale scope rejection: %+v", inv1)
		}
		if inv2 := readMemInvestigation(t, store, "todo_parent_2"); len(inv2.Items[0].OwnerAbandonments) != 0 {
			t.Fatalf("todo_parent_2 mutated despite stale scope rejection: %+v", inv2)
		}

		// Replaying stale idempotency_key on expanded scope is rejected 409; fresh confirmation succeeds for both parents.
		staleKeyRec := httptest.NewRecorder()
		s.ServeHTTP(staleKeyRec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/decisions", `{"owner_cancel_intent":true,"expected_version":2,"idempotency_key":"scope-k1"}`, true))
		if staleKeyRec.Code != http.StatusConflict {
			t.Fatalf("stale idempotency_key on expanded scope = %d %s, want 409", staleKeyRec.Code, staleKeyRec.Body.String())
		}
		freshRec := httptest.NewRecorder()
		s.ServeHTTP(freshRec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/decisions", `{"owner_cancel_intent":true,"expected_version":2,"idempotency_key":"scope-k2"}`, true))
		if freshRec.Code != http.StatusOK {
			t.Fatalf("fresh confirmation on expanded scope = %d %s, want 200", freshRec.Code, freshRec.Body.String())
		}
		var fresh struct {
			Decision db.TodoDecisionRow `json:"decision"`
		}
		if err := json.Unmarshal(freshRec.Body.Bytes(), &fresh); err != nil {
			t.Fatal(err)
		}
		okDel := httptest.NewRecorder()
		s.ServeHTTP(okDel, ownerHTTPReq(http.MethodDelete, "/api/v1/todos/todo_child?owner_cancel_decision_id="+fresh.Decision.ID+"&expected_version=2", "", true))
		if okDel.Code != http.StatusOK {
			t.Fatalf("DELETE with fresh expanded-scope intent = %d %s, want 200", okDel.Code, okDel.Body.String())
		}
		for _, pid := range []string{"todo_parent", "todo_parent_2"} {
			inv := readMemInvestigation(t, store, pid)
			if inv.Items[0].OwnerAbandonments["todo_child"].ID != fresh.Decision.ID || inv.Items[0].DeletedAbandonments["todo_child"] != fresh.Decision.ID {
				t.Fatalf("%s missing expanded-scope audit: %+v", pid, inv)
			}
		}
	})

	t.Run("recorded_abandonment_survives_ordinary_manual_decision_and_revokes_on_explicit_supersede", func(t *testing.T) {
		s, store := seedCardlessFollowUpFixture(t, false, true)

		issueRec := httptest.NewRecorder()
		s.ServeHTTP(issueRec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/decisions", `{"owner_cancel_intent":true,"expected_version":2}`, true))
		if issueRec.Code != http.StatusOK {
			t.Fatalf("issue intent = %d %s", issueRec.Code, issueRec.Body.String())
		}
		var issued struct {
			Decision db.TodoDecisionRow `json:"decision"`
		}
		if err := json.Unmarshal(issueRec.Body.Bytes(), &issued); err != nil {
			t.Fatal(err)
		}

		// Cancel child to commit the abandonment credential onto todo_parent.
		cancelRec := httptest.NewRecorder()
		s.ServeHTTP(cancelRec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/cancel", `{"owner_cancel_decision_id":"`+issued.Decision.ID+`","expected_version":2}`, true))
		if cancelRec.Code != http.StatusOK {
			t.Fatalf("cancel child = %d %s, want 200", cancelRec.Code, cancelRec.Body.String())
		}

		// Adding an ordinary non-superseding manual decision on the cancelled child does NOT revoke the recorded credential.
		noteRec := httptest.NewRecorder()
		s.ServeHTTP(noteRec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/decisions", `{"question":"Follow-up note","choice":"Tracked elsewhere"}`, true))
		if noteRec.Code != http.StatusOK {
			t.Fatalf("ordinary manual decision = %d %s, want 200", noteRec.Code, noteRec.Body.String())
		}
		var noteOut struct {
			Decision db.TodoDecisionRow `json:"decision"`
		}
		if err := json.Unmarshal(noteRec.Body.Bytes(), &noteOut); err != nil {
			t.Fatal(err)
		}

		// Parent closeout and child DELETE with the recorded decision ID both still succeed.
		closeArgs, _ := json.Marshal(map[string]any{"todo_id": "todo_parent", "verdict": "accepted", "note": "Closed after owner abandonment", "checks": []any{}})
		if res := s.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: testCardlessMachine, SessionID: "conv1", Arguments: closeArgs}); res.IsError {
			t.Fatalf("ordinary manual decision unexpectedly blocked parent closeout: %+v", res)
		}
		// Explicitly superseding the recorded cancel intent via PATCH revokes it fail-closed.
		patchRec := httptest.NewRecorder()
		s.ServeHTTP(patchRec, ownerHTTPReq(http.MethodPatch, "/api/v1/todos/todo_child/decisions/"+noteOut.Decision.ID, `{"supersedes_id":"`+issued.Decision.ID+`"}`, true))
		if patchRec.Code != http.StatusOK {
			t.Fatalf("PATCH supersedes_id = %d %s, want 200", patchRec.Code, patchRec.Body.String())
		}
		delRevoked := httptest.NewRecorder()
		s.ServeHTTP(delRevoked, ownerHTTPReq(http.MethodDelete, "/api/v1/todos/todo_child?owner_cancel_decision_id="+issued.Decision.ID, "", true))
		if delRevoked.Code != http.StatusConflict {
			t.Fatalf("DELETE after explicit supersession = %d %s, want 409", delRevoked.Code, delRevoked.Body.String())
		}
		// Clearing supersession restores the credential, allowing DELETE cleanly.
		clearRec := httptest.NewRecorder()
		s.ServeHTTP(clearRec, ownerHTTPReq(http.MethodPatch, "/api/v1/todos/todo_child/decisions/"+noteOut.Decision.ID, `{"supersedes_id":""}`, true))
		if clearRec.Code != http.StatusOK {
			t.Fatalf("PATCH clear supersedes_id = %d %s, want 200", clearRec.Code, clearRec.Body.String())
		}
		delOK := httptest.NewRecorder()
		s.ServeHTTP(delOK, ownerHTTPReq(http.MethodDelete, "/api/v1/todos/todo_child?owner_cancel_decision_id="+issued.Decision.ID, "", true))
		if delOK.Code != http.StatusOK {
			t.Fatalf("DELETE with restored recorded credential = %d %s, want 200", delOK.Code, delOK.Body.String())
		}
		if inv := readMemInvestigation(t, store, "todo_parent"); inv.Items[0].DeletedAbandonments["todo_child"] != issued.Decision.ID {
			t.Fatalf("parent missing deleted abandonment audit: %+v", inv)
		}
	})

	t.Run("accepted_todo_with_leftover_start_error_rejected_on_issue_and_execute", func(t *testing.T) {
		s, store := seedCardlessFollowUpFixture(t, true, false)
		doneAt := time.Now().UTC().Truncate(time.Second)
		store.mu.Lock()
		c := store.todos["todo_child"]
		c.DoneAt, c.DoneBy, c.StartError = &doneAt, db.DoneByReview, "stale launch error"
		store.todos["todo_child"] = c
		store.mu.Unlock()
		s = newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})

		issueRec := httptest.NewRecorder()
		s.ServeHTTP(issueRec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/decisions", `{"owner_cancel_intent":true,"expected_version":2}`, true))
		if issueRec.Code != http.StatusConflict {
			t.Fatalf("issue on reviewed+start_error todo = %d %s, want 409", issueRec.Code, issueRec.Body.String())
		}
	})

	t.Run("concurrent_issue_idempotency_supersede_and_cancel_delete_race", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		s, store := seedCardlessFollowUpFixture(t, true, false)

		const issuers = 12
		var wg sync.WaitGroup
		var insertedCount atomic.Int64
		ids := make([]string, issuers)
		for i := range issuers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				rec := httptest.NewRecorder()
				req := ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/decisions", `{"owner_cancel_intent":true,"expected_version":2,"idempotency_key":"race-k1"}`, true).WithContext(ctx)
				s.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Errorf("issuer %d: status=%d body=%s", idx, rec.Code, rec.Body.String())
					return
				}
				var out struct {
					Decision db.TodoDecisionRow `json:"decision"`
					Inserted bool               `json:"inserted"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
					t.Errorf("issuer %d decode: %v", idx, err)
					return
				}
				ids[idx] = out.Decision.ID
				if out.Inserted {
					insertedCount.Add(1)
				}
			}(i)
		}
		waitGroupBoundedIntegration(t, &wg, 10*time.Second, "concurrent duplicate intent issuance")

		if insertedCount.Load() != 1 || ids[0] == "" {
			t.Fatalf("concurrent issue: inserted=%d id0=%q", insertedCount.Load(), ids[0])
		}
		for i := range issuers {
			if ids[i] != ids[0] {
				t.Fatalf("issuer %d got %q, want %q", i, ids[i], ids[0])
			}
		}

		// Race concurrent cancel, done-as-cancel, delete, forged ID, and late re-issue with strict per-lane assertions.
		mintedID := ids[0]
		var deleteOK atomic.Int64
		for i := range 15 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				rec := httptest.NewRecorder()
				switch idx % 5 {
				case 0:
					s.ServeHTTP(rec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/cancel", `{"owner_cancel_decision_id":"`+mintedID+`"}`, true).WithContext(ctx))
					if rec.Code != http.StatusOK && rec.Code != http.StatusNotFound && rec.Code != http.StatusConflict {
						t.Errorf("lane cancel idx=%d: unexpected status=%d body=%s", idx, rec.Code, rec.Body.String())
					}
				case 1:
					s.ServeHTTP(rec, ownerHTTPReq(http.MethodPatch, "/api/v1/todos/todo_child", `{"done":true,"owner_cancel_decision_id":"`+mintedID+`"}`, true).WithContext(ctx))
					if rec.Code != http.StatusOK && rec.Code != http.StatusNotFound && rec.Code != http.StatusConflict {
						t.Errorf("lane patch idx=%d: unexpected status=%d body=%s", idx, rec.Code, rec.Body.String())
					}
				case 2:
					s.ServeHTTP(rec, ownerHTTPReq(http.MethodDelete, "/api/v1/todos/todo_child?owner_cancel_decision_id="+mintedID, "", true).WithContext(ctx))
					if rec.Code == http.StatusOK {
						deleteOK.Add(1)
					} else if rec.Code != http.StatusNotFound && rec.Code != http.StatusConflict {
						t.Errorf("lane delete idx=%d: unexpected status=%d body=%s", idx, rec.Code, rec.Body.String())
					}
				case 3:
					s.ServeHTTP(rec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/cancel", `{"owner_cancel_decision_id":"dec_forged"}`, true).WithContext(ctx))
					if rec.Code != http.StatusConflict && rec.Code != http.StatusNotFound {
						t.Errorf("lane forged idx=%d: status=%d body=%s, want 409 or 404", idx, rec.Code, rec.Body.String())
					}
				case 4:
					s.ServeHTTP(rec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/decisions", `{"owner_cancel_intent":true,"expected_version":2,"idempotency_key":"race-k1"}`, true).WithContext(ctx))
					if rec.Code == http.StatusOK {
						var out struct {
							Decision db.TodoDecisionRow `json:"decision"`
							Inserted bool               `json:"inserted"`
						}
						if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Inserted || out.Decision.ID != mintedID {
							t.Errorf("lane late-issue idx=%d: unexpected 200 payload err=%v out=%+v", idx, err, out)
						}
					} else if rec.Code != http.StatusNotFound && rec.Code != http.StatusConflict {
						t.Errorf("lane late-issue idx=%d: unexpected status=%d body=%s", idx, rec.Code, rec.Body.String())
					}
				}
			}(i)
		}
		waitGroupBoundedIntegration(t, &wg, 10*time.Second, "concurrent cancel/patch/delete/late-issue race")

		if deleteOK.Load() != 1 {
			t.Fatalf("expected exactly 1 winning DELETE, got %d", deleteOK.Load())
		}
		// Post-delete late issuance deterministically returns 404.
		postDel := httptest.NewRecorder()
		s.ServeHTTP(postDel, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/decisions", `{"owner_cancel_intent":true,"expected_version":2}`, true).WithContext(ctx))
		if postDel.Code != http.StatusNotFound {
			t.Fatalf("post-delete late issue = %d %s, want 404", postDel.Code, postDel.Body.String())
		}
		inv := readMemInvestigation(t, store, "todo_parent")
		if inv.Items[0].OwnerAbandonments["todo_child"].ID != mintedID || inv.Items[0].DeletedAbandonments["todo_child"] != mintedID {
			t.Fatalf("concurrent race left inconsistent parent audit: %+v", inv)
		}
	})

	t.Run("same_parent_findings_review_rebind_and_concurrent_supersede_race", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		s, store := seedCardlessFollowUpFixture(t, false, true)
		now := time.Now().UTC().Truncate(time.Second)

		// Seed a second open follow-up and an older second finding on todo_parent initially bound to todo_other.
		if err := store.CreateTodo(ctx, db.TodoRow{
			ID: "todo_other", Title: "Other follow-up", Origin: "conv1", PartOf: "todo_parent",
			ItemType: db.ItemTypeTask, CreatedAt: now.Add(-2 * time.Minute), UpdatedAt: now.Add(-2 * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.PutTodoSupervision(ctx, db.TodoSupervisionRow{
			TodoID: "todo_other", Supervisor: "conv1", State: "in_progress",
			DoneWhen: []string{"Other follow-up"}, Reviews: json.RawMessage(`[]`), UpdatedAt: now.Add(-2 * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
		twoInv, _ := json.Marshal(testInvestigationRecord{
			Version: 1, Confirmed: 1, Round: 0, ReportedAt: now.Add(-2 * time.Minute),
			Items: []testFindingRecord{
				{
					ID: "logs", Summary: "Retry logs missing", Next: "Inspect the synthetic retry logs", Source: "audit#1",
					Disposition: map[string]any{"id": "logs", "follow_up_todo_id": "todo_child"},
					ReportedAt:  now.Add(-2 * time.Minute),
				},
				{
					ID: "alerts", Summary: "Alert rule missing", Next: "Other follow-up", Source: "audit#2",
					Disposition: map[string]any{"id": "alerts", "follow_up_todo_id": "todo_other"},
					ReportedAt:  now.Add(-2 * time.Minute),
				},
			},
		})
		store.mu.Lock()
		pSup := store.sups["todo_parent"]
		pSup.InvestigationFindings = twoInv
		store.sups["todo_parent"] = pSup
		store.mu.Unlock()
		s = newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})

		// Issue owner_cancel_intent when todo_child is bound only to "logs".
		issueRec := httptest.NewRecorder()
		s.ServeHTTP(issueRec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/decisions", `{"owner_cancel_intent":true,"expected_version":2}`, true).WithContext(ctx))
		if issueRec.Code != http.StatusOK {
			t.Fatalf("issue intent = %d %s", issueRec.Code, issueRec.Body.String())
		}
		var issued struct {
			Decision db.TodoDecisionRow `json:"decision"`
		}
		if err := json.Unmarshal(issueRec.Body.Bytes(), &issued); err != nil {
			t.Fatal(err)
		}

		// Via real task_review(verdict="findings"), unbind "logs" from todo_child then rebind "logs" back
		// (same Version=1 and same old ReportedAt, advancing BindingVersion).
		unbindArgs, _ := json.Marshal(map[string]any{
			"todo_id": "todo_parent", "verdict": "findings",
			"findings_review": map[string]any{
				"version": 1,
				"dispositions": []map[string]any{
					{"id": "logs", "follow_up_todo_id": "todo_other"},
					{"id": "alerts", "follow_up_todo_id": "todo_other"},
				},
			},
		})
		if res := s.Tool(ctx, assistant.ToolCall{Name: "task_review", MachineID: testCardlessMachine, SessionID: "conv1", Arguments: unbindArgs}); res.IsError {
			t.Fatalf("unbind findings review failed: %+v", res)
		}
		rebindArgs, _ := json.Marshal(map[string]any{
			"todo_id": "todo_parent", "verdict": "findings",
			"findings_review": map[string]any{
				"version": 1,
				"dispositions": []map[string]any{
					{"id": "logs", "follow_up_todo_id": "todo_child"},
					{"id": "alerts", "follow_up_todo_id": "todo_other"},
				},
			},
		})
		if res := s.Tool(ctx, assistant.ToolCall{Name: "task_review", MachineID: testCardlessMachine, SessionID: "conv1", Arguments: rebindArgs}); res.IsError {
			t.Fatalf("rebind findings review failed: %+v", res)
		}

		// Old intent must fail closed on BOTH HTTP cancel and task_review because BindingVersion changed.
		staleHTTP := httptest.NewRecorder()
		s.ServeHTTP(staleHTTP, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/cancel", `{"owner_cancel_decision_id":"`+issued.Decision.ID+`"}`, true).WithContext(ctx))
		if staleHTTP.Code != http.StatusConflict {
			t.Fatalf("HTTP cancel after unbind/rebind = %d %s, want 409", staleHTTP.Code, staleHTTP.Body.String())
		}
		staleRev, _ := json.Marshal(map[string]any{
			"todo_id": "todo_child", "verdict": "cancelled",
			"owner_cancel_decision_id": issued.Decision.ID, "note": "Try stale after rebind",
		})
		if res := s.Tool(ctx, assistant.ToolCall{Name: "task_review", MachineID: testCardlessMachine, SessionID: "conv1", Arguments: staleRev}); !res.IsError {
			t.Fatalf("task_review accepted intent after unbind/rebind: %+v", res)
		}

		// Concurrent PATCH /decisions/{did} (SetTodoDecisionSupersedes) and POST /decisions {owner_cancel_intent:true}.
		manualRec := httptest.NewRecorder()
		s.ServeHTTP(manualRec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/decisions", `{"question":"Context","choice":"Keep"}`, true).WithContext(ctx))
		if manualRec.Code != http.StatusOK {
			t.Fatalf("manual seed = %d %s", manualRec.Code, manualRec.Body.String())
		}
		var manualOut struct {
			Decision db.TodoDecisionRow `json:"decision"`
		}
		if err := json.Unmarshal(manualRec.Body.Bytes(), &manualOut); err != nil {
			t.Fatal(err)
		}

		var wg sync.WaitGroup
		for i := range 10 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				rec := httptest.NewRecorder()
				if idx%2 == 0 {
					sup := issued.Decision.ID
					if idx%4 == 2 {
						sup = ""
					}
					s.ServeHTTP(rec, ownerHTTPReq(http.MethodPatch, "/api/v1/todos/todo_child/decisions/"+manualOut.Decision.ID, `{"supersedes_id":"`+sup+`"}`, true).WithContext(ctx))
					if rec.Code != http.StatusOK {
						t.Errorf("concurrent PATCH supersede idx=%d: status=%d body=%s", idx, rec.Code, rec.Body.String())
					}
				} else {
					s.ServeHTTP(rec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/decisions", `{"owner_cancel_intent":true,"expected_version":2,"reason":"Fresh rebind confirm"}`, true).WithContext(ctx))
					if rec.Code != http.StatusOK && rec.Code != http.StatusConflict {
						t.Errorf("concurrent POST intent idx=%d: status=%d body=%s", idx, rec.Code, rec.Body.String())
					}
				}
			}(i)
		}
		waitGroupBoundedIntegration(t, &wg, 10*time.Second, "concurrent supersede PATCH and POST intent")
	})

	t.Run("legacy_or_malformed_owner_cancel_intent_blocked_symmetrically_in_http_and_task_review", func(t *testing.T) {
		s, store := seedCardlessFollowUpFixture(t, false, true)
		now := time.Now().UTC().Truncate(time.Second)

		// Seed a matching acceptance ask so a buggy fallback into manual verifiedAsk would wrongly accept the row.
		askedAt := now.Add(time.Second)
		decAt := now.Add(2 * time.Second)
		seedRecoveryAcceptanceAsk(t, store.PutSetting, "todo_child", askedAt, decAt,
			taskapp.DefaultOwnerCancelIntentQuestion, taskapp.DefaultOwnerCancelIntentChoice)

		for _, tc := range []struct {
			name string
			id   string
			msg  string
		}{
			{name: "legacy_missing_scope", id: "dec_legacy_no_scope", msg: taskapp.OwnerCancelIntentPrefix + "dec_legacy_no_scope"},
			{name: "malformed_scope_hex", id: "dec_malformed_scope", msg: taskapp.OwnerCancelIntentPrefix + "dec_malformed_scope:scope:not-valid-hex"},
		} {
			row := db.TodoDecisionRow{
				ID: tc.id, TodoID: "todo_child",
				Question: taskapp.DefaultOwnerCancelIntentQuestion, Choice: taskapp.DefaultOwnerCancelIntentChoice,
				Source: db.DecisionManual, SourceMessage: tc.msg, CreatedAt: decAt,
			}
			if _, err := store.InsertTodoDecision(t.Context(), row); err != nil {
				t.Fatal(err)
			}
			// HTTP cancel and delete MUST fail closed with 409.
			httpCancel := httptest.NewRecorder()
			s.ServeHTTP(httpCancel, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/cancel", `{"owner_cancel_decision_id":"`+tc.id+`"}`, true))
			if httpCancel.Code != http.StatusConflict {
				t.Fatalf("%s: HTTP cancel = %d %s, want 409", tc.name, httpCancel.Code, httpCancel.Body.String())
			}
			httpDel := httptest.NewRecorder()
			s.ServeHTTP(httpDel, ownerHTTPReq(http.MethodDelete, "/api/v1/todos/todo_child?owner_cancel_decision_id="+tc.id, "", true))
			if httpDel.Code != http.StatusConflict {
				t.Fatalf("%s: HTTP delete = %d %s, want 409", tc.name, httpDel.Code, httpDel.Body.String())
			}
			// Supervisor task_review MUST also fail closed (never falling back to verifiedAsk manual branch).
			revArgs, _ := json.Marshal(map[string]any{
				"todo_id": "todo_child", "verdict": "cancelled",
				"owner_cancel_decision_id": tc.id, "note": "Attempt legacy fallback",
			})
			if res := s.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: testCardlessMachine, SessionID: "conv1", Arguments: revArgs}); !res.IsError {
				t.Fatalf("%s: task_review fell back to manual verifiedAsk and accepted malformed intent: %+v", tc.name, res)
			}
		}

		// Already-cancelled fast path in recordFollowUpAbandonment MUST also reject a recorded legacy intent (no :scope:).
		doneAt := decAt.Add(time.Second)
		legacyRecorded := db.TodoDecisionRow{
			ID: "dec_legacy_no_scope", TodoID: "todo_child",
			Question: taskapp.DefaultOwnerCancelIntentQuestion, Choice: taskapp.DefaultOwnerCancelIntentChoice,
			Source: db.DecisionManual, SourceMessage: taskapp.OwnerCancelIntentPrefix + "dec_legacy_no_scope", CreatedAt: decAt,
		}
		inv := readMemInvestigation(t, store, "todo_parent")
		inv.Items[0].OwnerAbandonments = map[string]db.TodoDecisionRow{"todo_child": legacyRecorded}
		invBytes, _ := json.Marshal(inv)
		store.mu.Lock()
		c := store.todos["todo_child"]
		c.DoneAt, c.DoneBy = &doneAt, db.DoneByCancelled
		store.todos["todo_child"] = c
		pSup := store.sups["todo_parent"]
		pSup.InvestigationFindings = invBytes
		store.sups["todo_parent"] = pSup
		store.mu.Unlock()
		s = newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})

		fastPathArgs, _ := json.Marshal(map[string]any{
			"todo_id": "todo_child", "verdict": "cancelled",
			"owner_cancel_decision_id": legacyRecorded.ID, "note": "Replay on cancelled fast path",
		})
		if res := s.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: testCardlessMachine, SessionID: "conv1", Arguments: fastPathArgs}); !res.IsError {
			t.Fatalf("cancelled fast path accepted legacy intent without :scope:: %+v", res)
		}
		// Parent closeout also refuses the legacy recorded abandonment.
		closeArgs, _ := json.Marshal(map[string]any{
			"todo_id": "todo_parent", "verdict": "accepted", "note": "Try close with legacy abandonment", "checks": []any{},
		})
		if res := s.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: testCardlessMachine, SessionID: "conv1", Arguments: closeArgs}); !res.IsError {
			t.Fatalf("parent closeout accepted legacy recorded abandonment: %+v", res)
		}

		// Symmetry on already-cancelled follow-up: a valid scoped intent recorded on todo_parent
		// must fail closed on BOTH HTTP delete and task_review fast path once a second parent
		// late-binds an older finding to todo_child.
		svcSecond, store2 := seedCardlessFollowUpFixture(t, false, true)
		issueRec2 := httptest.NewRecorder()
		svcSecond.ServeHTTP(issueRec2, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/decisions", `{"owner_cancel_intent":true,"expected_version":2}`, true))
		if issueRec2.Code != http.StatusOK {
			t.Fatalf("issue scoped intent = %d %s", issueRec2.Code, issueRec2.Body.String())
		}
		var issued2 struct {
			Decision db.TodoDecisionRow `json:"decision"`
		}
		if err := json.Unmarshal(issueRec2.Body.Bytes(), &issued2); err != nil {
			t.Fatal(err)
		}
		cancelRec2 := httptest.NewRecorder()
		svcSecond.ServeHTTP(cancelRec2, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/cancel", `{"owner_cancel_decision_id":"`+issued2.Decision.ID+`","expected_version":2}`, true))
		if cancelRec2.Code != http.StatusOK {
			t.Fatalf("cancel with scoped intent = %d %s", cancelRec2.Code, cancelRec2.Body.String())
		}
		// Late-bind an older finding from todo_parent_late onto the already-cancelled todo_child.
		olderAt := now.Add(-2 * time.Minute)
		if err := store2.CreateTodo(t.Context(), db.TodoRow{
			ID: "todo_parent_late", Title: "Late older parent", Origin: "conv1",
			ItemType: db.ItemTypeTask, CreatedAt: olderAt, UpdatedAt: olderAt,
		}); err != nil {
			t.Fatal(err)
		}
		lateInv, _ := json.Marshal(testInvestigationRecord{
			Version: 1, Confirmed: 1, ReportedAt: olderAt,
			Items: []testFindingRecord{{
				ID: "late_old", Summary: "Older finding", Next: "Inspect the synthetic retry logs", Source: "audit#late",
				Disposition: map[string]any{"id": "late_old", "follow_up_todo_id": "todo_child"},
				ReportedAt:  olderAt,
			}},
		})
		if err := store2.PutTodoSupervision(t.Context(), db.TodoSupervisionRow{
			TodoID: "todo_parent_late", Supervisor: "conv1", State: "pending_review",
			DoneWhen: []string{}, Reviews: json.RawMessage(`[]`), InvestigationFindings: lateInv, UpdatedAt: time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
		svcSecond = newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store2 }, Logf: func(string, ...any) {}})

		delDrift := httptest.NewRecorder()
		svcSecond.ServeHTTP(delDrift, ownerHTTPReq(http.MethodDelete, "/api/v1/todos/todo_child?owner_cancel_decision_id="+issued2.Decision.ID, "", true))
		if delDrift.Code != http.StatusConflict {
			t.Fatalf("HTTP delete on cancelled child after late-bound older finding = %d %s, want 409", delDrift.Code, delDrift.Body.String())
		}
		revDrift, _ := json.Marshal(map[string]any{
			"todo_id": "todo_child", "verdict": "cancelled",
			"owner_cancel_decision_id": issued2.Decision.ID, "note": "Replay after late bind",
		})
		if res := svcSecond.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: testCardlessMachine, SessionID: "conv1", Arguments: revDrift}); !res.IsError {
			t.Fatalf("task_review accepted recorded intent after late-bound older finding: %+v", res)
		}
	})

	t.Run("http_cancel_recovery_monotonic_on_clock_rollback_and_cancelled_ctx_mock", func(t *testing.T) {
		s, store := seedCardlessFollowUpFixture(t, false, true)
		// Move todo_child.UpdatedAt into the future to simulate wall-clock rollback during cancel recovery.
		future := time.Now().UTC().Truncate(time.Microsecond).Add(2 * time.Minute)
		store.mu.Lock()
		c := store.todos["todo_child"]
		c.UpdatedAt = future
		store.todos["todo_child"] = c
		store.mu.Unlock()
		s = newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})

		issueRec := httptest.NewRecorder()
		s.ServeHTTP(issueRec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/decisions", `{"owner_cancel_intent":true,"expected_version":2}`, true))
		if issueRec.Code != http.StatusOK {
			t.Fatalf("issue intent = %d %s", issueRec.Code, issueRec.Body.String())
		}
		var issued struct {
			Decision db.TodoDecisionRow `json:"decision"`
		}
		if err := json.Unmarshal(issueRec.Body.Bytes(), &issued); err != nil {
			t.Fatal(err)
		}
		if !issued.Decision.CreatedAt.After(future) {
			t.Fatalf("issued decision did not advance past future UpdatedAt: dec=%v future=%v", issued.Decision.CreatedAt, future)
		}

		cancelRec := httptest.NewRecorder()
		s.ServeHTTP(cancelRec, ownerHTTPReq(http.MethodPost, "/api/v1/todos/todo_child/cancel", `{"owner_cancel_decision_id":"`+issued.Decision.ID+`","expected_version":2,"reason":"Rollback check"}`, true))
		if cancelRec.Code != http.StatusOK {
			t.Fatalf("cancel recovery = %d %s, want 200", cancelRec.Code, cancelRec.Body.String())
		}
		store.mu.Lock()
		after := store.todos["todo_child"]
		store.mu.Unlock()
		if after.DoneAt == nil || !after.DoneAt.After(issued.Decision.CreatedAt) || !after.UpdatedAt.After(issued.Decision.CreatedAt) {
			t.Fatalf("recovery timestamp regressed on clock rollback: done_at=%v updated_at=%v decision=%v", after.DoneAt, after.UpdatedAt, issued.Decision.CreatedAt)
		}

		// Verify recoveryTestStore respects cancelled contexts across all mock write entry points.
		canceledCtx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, _, err := store.IssueOwnerCancelIntent(canceledCtx, "todo_child", nil, nil); !errors.Is(err, context.Canceled) {
			t.Fatalf("IssueOwnerCancelIntent ignored cancelled ctx: %v", err)
		}
		if _, _, err := store.RecoverTodoCancellation(canceledCtx, "todo_child", "", nil, time.Time{}, false, nil); !errors.Is(err, context.Canceled) {
			t.Fatalf("RecoverTodoCancellation ignored cancelled ctx: %v", err)
		}
		if _, _, err := store.SetTodoDecisionSupersedes(canceledCtx, "todo_child", issued.Decision.ID, "", time.Now()); !errors.Is(err, context.Canceled) {
			t.Fatalf("SetTodoDecisionSupersedes ignored cancelled ctx: %v", err)
		}
		if err := store.DeleteTodo(canceledCtx, "todo_child"); !errors.Is(err, context.Canceled) {
			t.Fatalf("DeleteTodo ignored cancelled ctx: %v", err)
		}
	})
}

func TestPatchTodoDecisionSupersedesSyncsClampedUpdatedAt(t *testing.T) {
	readBookUpdatedAt := func(t *testing.T, s *assistant.Service, todoID string) (single, listed time.Time) {
		t.Helper()
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, ownerHTTPReq(http.MethodGet, "/api/v1/todos/"+todoID, "", true))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/todos/%s = %d %s", todoID, rec.Code, rec.Body.String())
		}
		var detail struct {
			Todo struct {
				UpdatedAt time.Time `json:"updated_at"`
			} `json:"todo"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
			t.Fatalf("decode GET /api/v1/todos/%s: %v", todoID, err)
		}
		listRec := httptest.NewRecorder()
		s.ServeHTTP(listRec, ownerHTTPReq(http.MethodGet, "/api/v1/todos", "", true))
		if listRec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/todos = %d %s", listRec.Code, listRec.Body.String())
		}
		var list struct {
			Todos []struct {
				ID        string    `json:"id"`
				UpdatedAt time.Time `json:"updated_at"`
			} `json:"todos"`
		}
		if err := json.Unmarshal(listRec.Body.Bytes(), &list); err != nil {
			t.Fatalf("decode GET /api/v1/todos: %v", err)
		}
		for _, item := range list.Todos {
			if item.ID == todoID {
				return detail.Todo.UpdatedAt, item.UpdatedAt
			}
		}
		t.Fatalf("todo %s missing from GET /api/v1/todos", todoID)
		return time.Time{}, time.Time{}
	}

	t.Run("clamped_updated_at_propagates_to_memory_book", func(t *testing.T) {
		_, store := seedCardlessFollowUpFixture(t, false, true)
		future := time.Now().UTC().Truncate(time.Microsecond).Add(10 * time.Minute)
		d1 := db.TodoDecisionRow{
			ID: "dec_old", TodoID: "todo_child", Question: "Approach?", Choice: "Option A",
			Source: db.DecisionManual, CreatedAt: future.Add(-2 * time.Second),
		}
		d2 := db.TodoDecisionRow{
			ID: "dec_new", TodoID: "todo_child", Question: "Approach?", Choice: "Option B",
			Source: db.DecisionManual, CreatedAt: future.Add(-time.Second),
		}
		if _, err := store.InsertTodoDecision(t.Context(), d1); err != nil {
			t.Fatal(err)
		}
		if _, err := store.InsertTodoDecision(t.Context(), d2); err != nil {
			t.Fatal(err)
		}
		store.mu.Lock()
		c := store.todos["todo_child"]
		c.UpdatedAt = future
		store.todos["todo_child"] = c
		store.mu.Unlock()

		s := newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})
		gotSingle, gotListed := readBookUpdatedAt(t, s, "todo_child")
		if !gotSingle.Equal(future) || !gotListed.Equal(future) {
			t.Fatalf("initial book updated_at = (%v, %v), want %v", gotSingle, gotListed, future)
		}

		// First PATCH: decisionNow() is earlier than future, so the store clamps updated_at to future + 1us.
		patch1 := httptest.NewRecorder()
		s.ServeHTTP(patch1, ownerHTTPReq(http.MethodPatch, "/api/v1/todos/todo_child/decisions/dec_new", `{"supersedes_id":"dec_old"}`, true))
		if patch1.Code != http.StatusOK {
			t.Fatalf("first PATCH supersede = %d %s, want 200", patch1.Code, patch1.Body.String())
		}
		want1 := future.Add(time.Microsecond)
		store.mu.Lock()
		persisted1 := store.todos["todo_child"].UpdatedAt
		store.mu.Unlock()
		if !persisted1.Equal(want1) {
			t.Fatalf("store updated_at after first PATCH = %v, want %v", persisted1, want1)
		}
		gotSingle, gotListed = readBookUpdatedAt(t, s, "todo_child")
		if !gotSingle.Equal(want1) || !gotListed.Equal(want1) {
			t.Fatalf("book updated_at after first clamped PATCH = (%v, %v), want persisted %v", gotSingle, gotListed, want1)
		}

		// Second consecutive PATCH clearing supersedes_id: clamps again to future + 2us.
		patch2 := httptest.NewRecorder()
		s.ServeHTTP(patch2, ownerHTTPReq(http.MethodPatch, "/api/v1/todos/todo_child/decisions/dec_new", `{"supersedes_id":""}`, true))
		if patch2.Code != http.StatusOK {
			t.Fatalf("second PATCH clear supersede = %d %s, want 200", patch2.Code, patch2.Body.String())
		}
		want2 := want1.Add(time.Microsecond)
		store.mu.Lock()
		persisted2 := store.todos["todo_child"].UpdatedAt
		store.mu.Unlock()
		if !persisted2.Equal(want2) {
			t.Fatalf("store updated_at after second PATCH = %v, want %v", persisted2, want2)
		}
		gotSingle, gotListed = readBookUpdatedAt(t, s, "todo_child")
		if !gotSingle.Equal(want2) || !gotListed.Equal(want2) {
			t.Fatalf("book updated_at after second clamped PATCH = (%v, %v), want persisted %v", gotSingle, gotListed, want2)
		}
	})

	t.Run("normal_forward_updated_at_matches_persisted", func(t *testing.T) {
		_, store := seedCardlessFollowUpFixture(t, false, true)
		past := time.Now().UTC().Truncate(time.Microsecond).Add(-10 * time.Minute)
		d1 := db.TodoDecisionRow{
			ID: "dec_old", TodoID: "todo_child", Question: "Approach?", Choice: "Option A",
			Source: db.DecisionManual, CreatedAt: past.Add(-2 * time.Second),
		}
		d2 := db.TodoDecisionRow{
			ID: "dec_new", TodoID: "todo_child", Question: "Approach?", Choice: "Option B",
			Source: db.DecisionManual, CreatedAt: past.Add(-time.Second),
		}
		if _, err := store.InsertTodoDecision(t.Context(), d1); err != nil {
			t.Fatal(err)
		}
		if _, err := store.InsertTodoDecision(t.Context(), d2); err != nil {
			t.Fatal(err)
		}
		store.mu.Lock()
		c := store.todos["todo_child"]
		c.UpdatedAt = past
		store.todos["todo_child"] = c
		store.mu.Unlock()

		s := newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})
		patch := httptest.NewRecorder()
		s.ServeHTTP(patch, ownerHTTPReq(http.MethodPatch, "/api/v1/todos/todo_child/decisions/dec_new", `{"supersedes_id":"dec_old"}`, true))
		if patch.Code != http.StatusOK {
			t.Fatalf("PATCH supersede = %d %s, want 200", patch.Code, patch.Body.String())
		}
		store.mu.Lock()
		persisted := store.todos["todo_child"].UpdatedAt
		store.mu.Unlock()
		if !persisted.After(past) {
			t.Fatalf("store updated_at = %v, want after %v", persisted, past)
		}
		gotSingle, gotListed := readBookUpdatedAt(t, s, "todo_child")
		if !gotSingle.Equal(persisted) || !gotListed.Equal(persisted) {
			t.Fatalf("book updated_at = (%v, %v), want persisted %v", gotSingle, gotListed, persisted)
		}
	})
}
