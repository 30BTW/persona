package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type poolAuditingTreeStore struct {
	*directionTreeStore
	mu           sync.Mutex
	settingRoles []db.PoolRole
	fgKeys       []string
	deletionHits atomic.Int64
	deletedRows  map[[2]string]json.RawMessage
}

func isDirectionTreeSettingKey(key string) bool {
	switch key {
	case "assistant", "assistant.directions", "assistant.direction_sessions", "assistant.origins", db.ConversationDeletionsKey:
		return true
	default:
		return false
	}
}

func (s *poolAuditingTreeStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if isDirectionTreeSettingKey(key) {
		role := db.PoolRoleFromContext(ctx)
		s.mu.Lock()
		s.settingRoles = append(s.settingRoles, role)
		if role != db.PoolBackground {
			s.fgKeys = append(s.fgKeys, key)
		}
		s.mu.Unlock()
	}
	return s.directionTreeStore.Setting(ctx, key, out)
}

func (s *poolAuditingTreeStore) ListTodos(ctx context.Context) ([]db.TodoRow, error) {
	role := db.PoolRoleFromContext(ctx)
	s.mu.Lock()
	s.settingRoles = append(s.settingRoles, role)
	if role != db.PoolBackground {
		s.fgKeys = append(s.fgKeys, "ListTodos")
	}
	out := append([]db.TodoRow(nil), s.todos...)
	s.mu.Unlock()
	return out, nil
}

func (s *poolAuditingTreeStore) CreateTodo(_ context.Context, row db.TodoRow) error {
	s.mu.Lock()
	s.todos = append(s.todos, row)
	s.mu.Unlock()
	return nil
}

func (s *poolAuditingTreeStore) ConversationDeletions(ctx context.Context, machine string, sessions []string) (map[string]json.RawMessage, error) {
	s.deletionHits.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]json.RawMessage{}
	for _, id := range sessions {
		if raw, ok := s.deletedRows[[2]string{machine, id}]; ok {
			out[id] = raw
		}
	}
	return out, nil
}

func (s *poolAuditingTreeStore) PutConversationDeletion(ctx context.Context, machine, id string, raw json.RawMessage) error {
	s.mu.Lock()
	if s.deletedRows == nil {
		s.deletedRows = map[[2]string]json.RawMessage{}
	}
	s.deletedRows[[2]string{machine, id}] = raw
	s.mu.Unlock()
	ledger := map[string]json.RawMessage{}
	_, _ = s.directionTreeStore.Setting(ctx, db.ConversationDeletionsKey, &ledger)
	if ledger == nil {
		ledger = map[string]json.RawMessage{}
	}
	keyRaw, _ := json.Marshal([2]string{machine, id})
	ledger[string(keyRaw)] = raw
	return s.directionTreeStore.PutSetting(ctx, db.ConversationDeletionsKey, ledger)
}

func (s *poolAuditingTreeStore) ConversationDeletion(_ context.Context, machine, id string) (json.RawMessage, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, ok := s.deletedRows[[2]string{machine, id}]
	return raw, ok, nil
}

func (s *poolAuditingTreeStore) ConversationDeletedID(_ context.Context, id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k := range s.deletedRows {
		if k[1] == id {
			return true, nil
		}
	}
	return false, nil
}

func (s *poolAuditingTreeStore) resetAudit() {
	s.mu.Lock()
	s.settingRoles = nil
	s.fgKeys = nil
	s.mu.Unlock()
}

func (s *poolAuditingTreeStore) bgAndFgCounts() (bg, fg int, fgKeys []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.settingRoles {
		if r == db.PoolBackground {
			bg++
		} else {
			fg++
		}
	}
	return bg, fg, append([]string(nil), s.fgKeys...)
}

type onlineInventory struct {
	*inventory
}

func (d *onlineInventory) Summary(id string) (devices.Summary, bool) {
	s, ok := d.inventory.Summary(id)
	s.Online, s.Reachable = ok, ok
	return s, ok
}

func (d *onlineInventory) List() []devices.Summary {
	out := d.inventory.List()
	for i := range out {
		out[i].Online, out[i].Reachable = true, true
	}
	return out
}

type sessionAwareTreeHub struct {
	*directionEventHub
	inv *inventory
}

func (h *sessionAwareTreeHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == assistant.DeviceSessionGet {
		var req struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(p.Params, &req)
		sess, ok := h.inv.Session(p.Device, req.SessionID)
		return json.Marshal(map[string]any{"session": sess, "ok": ok})
	}
	return h.directionEventHub.DeviceCall(ctx, p)
}

// TestBGThrottleEndToEndScenarios verifies the production hotfix invariants end-to-end:
//  1. Background direction-tree sync runs on db.PoolBackground with zero batch deletion DB bypasses.
//  2. Deleting a conversation and immediately refreshing never lets it reappear.
//  3. New tasks and new sessions appear immediately on explicit page open and within the coalesce window.
//  4. Explicit user GET /api/v1/assistant/directions/tree returns fresh current data even during debounce.
func TestBGThrottleEndToEndScenarios(t *testing.T) {
	t.Setenv(fleetinventory.EnvDirectionTreeBGThrottle, "")
	ctx := t.Context()
	base := newDirectionTreeStore(t, assistant.Settings{MachineID: "box", Main: "main"})
	if err := base.PutSetting(ctx, "assistant.origins", map[string]map[string]string{
		"child-live": {"origin": conversationhistory.OriginSpawned, "ref": "main", "machine_id": "box"},
		"child-new":  {"origin": conversationhistory.OriginSpawned, "ref": "main", "machine_id": "box"},
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	base.todos = []db.TodoRow{
		{ID: "todo-existing", Title: "Existing task", Origin: "conv-existing", CreatedAt: now, UpdatedAt: now},
	}
	st := &poolAuditingTreeStore{directionTreeStore: base}
	initRows := []proto.Session{
		{MachineID: "box", SessionID: "main", Assistant: true, Cwd: "/home/me/.persona/assistant", Status: proto.StatusIdle, State: proto.StateIdle},
		{MachineID: "box", SessionID: "conv-delete-me", Assistant: true, Cwd: "/home/me/.persona/assistant", Status: proto.StatusIdle, State: proto.StateIdle, Title: "Delete me"},
		{MachineID: "box", SessionID: "child-live", Assistant: true, Cwd: "/home/me/.persona/assistant", State: proto.StateWorking, Status: proto.StatusWorking, Title: "Live work"},
	}
	inv := &onlineInventory{inventory: &inventory{Devices: devices.New(devices.Options{}), rows: map[string][]proto.Session{"box": initRows}}}
	h := &sessionAwareTreeHub{
		directionEventHub: &directionEventHub{
			hub:             &hub{rows: initRows},
			directionEvents: make(chan struct{}, 8),
		},
		inv: inv.inventory,
	}
	svc := assistant.New(assistant.Options{
		ID: "assistant", Hub: h, Devices: inv, Store: func() assistant.Store { return st }, Modules: []modapi.Module{},
	})
	defer svc.Close()
	svc.FleetUp(ctx)

	readTree := func() string {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, conversationTreePath, nil)
		svc.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET directions/tree = %d: %s", rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	// Prime the tree via explicit user read.
	if body := readTree(); !strings.Contains(body, "todo-existing") {
		t.Fatalf("initial tree missing todo-existing: %s", body)
	}

	// Scenario A: background direction-tree timer rebuilds run on db.PoolBackground and do not hit
	// ConversationDeletions batch DB queries directly.
	inv.mu.Lock()
	inv.rows["box"][2].State = proto.StateNeedsYou
	inv.rows["box"][2].Status = proto.StatusBlocked
	rowsSnap := append([]proto.Session(nil), inv.rows["box"]...)
	inv.mu.Unlock()
	h.mu.Lock()
	h.rows = rowsSnap
	h.mu.Unlock()
	svc.SessionsChanged(context.Background(), assistant.DeviceSessions{MachineID: "box", Sessions: rowsSnap})
	// Audit the background timer-driven directionTreeSync rebuild itself.
	st.resetAudit()
	st.deletionHits.Store(0)
	h.waitForTree(t, "background tree sync")
	bg, fg, fgKeys := st.bgAndFgCounts()
	if bg == 0 || fg != 0 {
		t.Fatalf("background direction-tree sync setting reads: bg=%d fg=%d fgKeys=%v, want bg>0 and fg==0", bg, fg, fgKeys)
	}
	if hits := st.deletionHits.Load(); hits != 0 {
		t.Fatalf("background sync bypassed deletion cache with %d ConversationDeletions DB queries", hits)
	}

	// Scenario B (Mandatory #1): deleting a conversation and immediately refreshing never lets it reappear.
	delRec := httptest.NewRecorder()
	delReq := httptest.NewRequestWithContext(ctx, http.MethodDelete, "/api/v1/assistant/conversations/conv-delete-me", strings.NewReader(`{"machine_id":"box"}`))
	delReq.Header.Set("Content-Type", "application/json")
	svc.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK && delRec.Code != http.StatusNoContent {
		t.Fatalf("DELETE conversation = %d: %s", delRec.Code, delRec.Body.String())
	}
	// Immediately refresh conversation list & direction tree - deleted conversation must stay gone.
	listRec := httptest.NewRecorder()
	listReq := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/assistant", nil)
	svc.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/assistant = %d: %s", listRec.Code, listRec.Body.String())
	}
	if strings.Contains(listRec.Body.String(), `"conv-delete-me"`) {
		t.Fatalf("deleted conversation reappeared on immediate refresh: %s", listRec.Body.String())
	}
	if body := readTree(); strings.Contains(body, `"conv-delete-me"`) {
		t.Fatalf("deleted conversation appeared in direction tree after immediate refresh: %s", body)
	}

	// Scenario C (Mandatory #2 & #3): new task + new session appear immediately on user page open
	// even before the background debounce timer fires, and background push arrives within coalesce window.
	createBody := strings.NewReader(`{"title":"Urgent new task","origin":"main"}`)
	createRec := httptest.NewRecorder()
	createReq := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/todos", createBody)
	createReq.Header.Set("Content-Type", "application/json")
	svc.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusOK && createRec.Code != http.StatusCreated {
		t.Fatalf("POST todos = %d: %s", createRec.Code, createRec.Body.String())
	}
	inv.mu.Lock()
	inv.rows["box"] = append(inv.rows["box"], proto.Session{
		MachineID: "box", SessionID: "child-new", Assistant: true, Cwd: "/home/me/.persona/assistant", State: proto.StateWorking, Status: proto.StatusWorking, Title: "Brand new session",
	})
	rowsWithNew := append([]proto.Session(nil), inv.rows["box"]...)
	inv.mu.Unlock()
	h.mu.Lock()
	h.rows = rowsWithNew
	h.mu.Unlock()
	svc.SessionsChanged(context.Background(), assistant.DeviceSessions{MachineID: "box", Sessions: rowsWithNew})

	// Explicit user page open right away (0ms after change) must return current latest data.
	freshTree := readTree()
	if !strings.Contains(freshTree, "Urgent new task") || !strings.Contains(freshTree, "child-new") {
		t.Fatalf("explicit user page open returned stale tree without new task/session: %s", freshTree)
	}
	// Background broadcast must also arrive within the coalesce interval.
	h.waitForTree(t, "new task and new session")

	// Scenario D (P1-2 regression): under continuous session-change bursts, a todo creation
	// bypasses adaptive session backoff and delivers the directions push within <= 2s.
	for i := range 3 {
		inv.mu.Lock()
		inv.rows["box"][len(inv.rows["box"])-1].Title = fmt.Sprintf("Burst title %d", i)
		burstRows := append([]proto.Session(nil), inv.rows["box"]...)
		inv.mu.Unlock()
		h.mu.Lock()
		h.rows = burstRows
		h.mu.Unlock()
		svc.SessionsChanged(context.Background(), assistant.DeviceSessions{MachineID: "box", Sessions: burstRows})
	}
	for {
		select {
		case <-h.directionEvents:
		default:
			goto drained
		}
	}
drained:
	priorityStart := time.Now()
	prioRec := httptest.NewRecorder()
	prioReq := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/todos", strings.NewReader(`{"title":"Priority task during storm","origin":"main"}`))
	prioReq.Header.Set("Content-Type", "application/json")
	svc.ServeHTTP(prioRec, prioReq)
	if prioRec.Code != http.StatusOK && prioRec.Code != http.StatusCreated {
		t.Fatalf("POST priority todo = %d: %s", prioRec.Code, prioRec.Body.String())
	}
	select {
	case <-h.directionEvents:
		if elapsed := time.Since(priorityStart); elapsed > 2*time.Second {
			t.Fatalf("priority todo directions push took %v (> 2s) under session burst", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("priority todo directions push did not arrive within 2s under session burst")
	}
}
