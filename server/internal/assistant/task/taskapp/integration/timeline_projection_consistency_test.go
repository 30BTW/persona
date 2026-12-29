package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/timelinewire"
)

type projectionTestStore struct {
	*legacyFindingsStore
}

func (s *projectionTestStore) EditTodo(ctx context.Context, id string, e db.TodoEdit, updatedAt time.Time) (*db.TodoRow, error) {
	if _, err := s.legacyFindingsStore.EditTodo(ctx, id, e, updatedAt); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.todos[id]
	if e.Audience != nil {
		cur.Audience = *e.Audience
	}
	s.todos[id] = cur
	cp := cur
	return &cp, nil
}

type projectionBroadcastCapture struct {
	ctxErr error
	ev     assistantwire.FeedEvent
}

type projectionTestHub struct {
	*resumeFakeHub
	capMu            sync.Mutex
	feedBroadcasts   []projectionBroadcastCapture
	sessionsListHook func(context.Context, assistant.DeviceCall) (json.RawMessage, error)
}

func (h *projectionTestHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == assistantwire.DeviceSessionsList {
		h.capMu.Lock()
		hook := h.sessionsListHook
		h.capMu.Unlock()
		if hook != nil {
			return hook(ctx, p)
		}
	}
	if p.Method == assistantwire.DeviceSessionStart {
		return json.RawMessage(`{"session_id":"sess_started"}`), nil
	}
	return h.resumeFakeHub.DeviceCall(ctx, p)
}

func (h *projectionTestHub) Broadcast(ctx context.Context, b assistant.Broadcast) {
	h.resumeFakeHub.Broadcast(ctx, b)
	var ev assistantwire.FeedEvent
	if json.Unmarshal(b.Message, &ev) == nil && ev.Type == assistantwire.FeedItemChanged {
		h.capMu.Lock()
		h.feedBroadcasts = append(h.feedBroadcasts, projectionBroadcastCapture{ctxErr: ctx.Err(), ev: ev})
		h.capMu.Unlock()
	}
}

func (h *projectionTestHub) lastFeedBroadcast(itemID string) (projectionBroadcastCapture, bool) {
	h.capMu.Lock()
	defer h.capMu.Unlock()
	for i := len(h.feedBroadcasts) - 1; i >= 0; i-- {
		if h.feedBroadcasts[i].ev.Item.ID == itemID || itemID == "" {
			return h.feedBroadcasts[i], true
		}
	}
	return projectionBroadcastCapture{}, false
}

type feedTimelineResponse struct {
	Items           []assistantwire.FeedItem         `json:"items"`
	TaskCards       []assistantwire.TaskCard         `json:"task_cards"`
	TimelineEntries []timelinewire.TimelineEntryMeta `json:"timeline_entries"`
}

func readFeedTimelineMeta(t *testing.T, s *assistant.Service, conv string) feedTimelineResponse {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/conversations/"+conv+"/feed?timeline_meta=1", nil)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET feed %s status=%d body=%s", conv, w.Code, w.Body.String())
	}
	var out feedTimelineResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode feed %s: %v", conv, err)
	}
	return out
}

func findTimelineEntry(t *testing.T, entries []timelinewire.TimelineEntryMeta, itemID string) timelinewire.TimelineEntryMeta {
	t.Helper()
	wantID := timelinewire.TimelineEntryID("feed:" + itemID)
	for _, e := range entries {
		if e.ID == wantID {
			return e
		}
	}
	t.Fatalf("timeline entry %q not found in %+v", wantID, entries)
	return timelinewire.TimelineEntryMeta{}
}

func newProjectionTestService(t *testing.T) (*projectionTestStore, *projectionTestHub, *assistant.Service) {
	t.Helper()
	store := &projectionTestStore{legacyFindingsStore: &legacyFindingsStore{dispositionTestStore: newDispositionTestStore()}}
	ctx := t.Context()
	if err := store.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":   "server",
		"main":         "conv_main",
		"tasks_kernel": true,
	}); err != nil {
		t.Fatal(err)
	}
	baseHub := newResumeFakeHub()
	baseHub.setSessions("server", proto.Session{
		SessionID: "conv_main", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant",
	})
	hub := &projectionTestHub{resumeFakeHub: baseHub}
	fleet := &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: &settleIntegrationHub{resumeFakeHub: baseHub}}
	s := newService(assistant.Options{
		Hub:     hub,
		Devices: fleet,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    safeTestLogf(t),
	})
	t.Cleanup(func() { s.Close() })
	return store, hub, s
}

func TestFeedRoutedOnlyPageLiveCardAndForwardRetention(t *testing.T) {
	store, _, s := newProjectionTestService(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	doneAt := now.Add(-2 * time.Minute)

	todos := []db.TodoRow{
		{ID: "todo_auto", Title: "Autonomous task", Origin: "conv_routed", ItemType: db.ItemTypeTask, Audience: db.AudienceAutonomous, CreatedAt: doneAt.Add(-time.Minute), UpdatedAt: doneAt, DoneAt: &doneAt, DoneBy: db.DoneByAuto},
		{ID: "todo_human", Title: "Human task", Origin: "conv_routed", ItemType: db.ItemTypeTask, Audience: db.AudienceHuman, CreatedAt: doneAt.Add(-time.Minute), UpdatedAt: doneAt, DoneAt: &doneAt, DoneBy: db.DoneByAuto},
		{ID: "todo_owner_req", Title: "Owner requested task", Origin: "conv_routed", ItemType: db.ItemTypeTask, Audience: db.AudienceAutonomous, OwnerRequested: true, CreatedAt: doneAt.Add(-time.Minute), UpdatedAt: doneAt, DoneAt: &doneAt, DoneBy: db.DoneByAuto},
		{ID: "todo_legacy", Title: "Legacy task without audience", Origin: "conv_routed", ItemType: db.ItemTypeTask, Audience: "", CreatedAt: doneAt.Add(-time.Minute), UpdatedAt: doneAt, DoneAt: &doneAt, DoneBy: db.DoneByAuto},
	}
	for _, row := range todos {
		if err := store.CreateTodo(ctx, row); err != nil {
			t.Fatal(err)
		}
	}

	routedBody := []byte(`{"from":"assistant","text":"Routed update to task"}`)
	fwdBody := []byte(`{"inbox_item":"inbox-1","todo_forward_status":"forwarded","text":"Inbox auto-forward (forwarded)"}`)
	feedRows := []db.FeedRow{
		{ID: "routed_auto", Conversation: "conv_routed", At: now.Add(-60 * time.Second), Kind: "routed", Ref: "todo_auto", Body: routedBody},
		{ID: "routed_human", Conversation: "conv_routed", At: now.Add(-50 * time.Second), Kind: "routed", Ref: "todo_human", Body: routedBody},
		{ID: "routed_owner_req", Conversation: "conv_routed", At: now.Add(-40 * time.Second), Kind: "routed", Ref: "todo_owner_req", Body: routedBody},
		{ID: "routed_legacy", Conversation: "conv_routed", At: now.Add(-30 * time.Second), Kind: "routed", Ref: "todo_legacy", Body: routedBody},
		{ID: "fwd_auto", Conversation: "conv_routed", At: now.Add(-20 * time.Second), Kind: "routed", Ref: "todo_auto", Body: fwdBody},
		{ID: "fwd_human", Conversation: "conv_routed", At: now.Add(-15 * time.Second), Kind: "routed", Ref: "todo_human", Body: fwdBody},
		{ID: "fwd_owner_req", Conversation: "conv_routed", At: now.Add(-10 * time.Second), Kind: "routed", Ref: "todo_owner_req", Body: fwdBody},
		{ID: "fwd_legacy", Conversation: "conv_routed", At: now.Add(-5 * time.Second), Kind: "routed", Ref: "todo_legacy", Body: fwdBody},
	}
	for _, row := range feedRows {
		if err := store.AppendFeed(ctx, row); err != nil {
			t.Fatal(err)
		}
	}

	resp := readFeedTimelineMeta(t, s, "conv_routed")
	if len(resp.TaskCards) != 4 {
		t.Fatalf("routed-only page returned %d task_cards, want 4: %+v", len(resp.TaskCards), resp.TaskCards)
	}

	checks := []struct {
		id        string
		wantClass timelinewire.TimelineEntryClass
		wantElig  timelinewire.TimelineEligibility
		wantLock  timelinewire.TimelineLockReason
	}{
		{"routed_auto", timelinewire.TimelineEntryClassSettledDispatch, timelinewire.TimelineEligibilityMovable, ""},
		{"routed_human", timelinewire.TimelineEntryClassActiveTaskCard, timelinewire.TimelineEligibilityLockedOutside, timelinewire.TimelineLockReasonOwnerContent},
		{"routed_owner_req", timelinewire.TimelineEntryClassActiveTaskCard, timelinewire.TimelineEligibilityLockedOutside, timelinewire.TimelineLockReasonOwnerContent},
		{"routed_legacy", timelinewire.TimelineEntryClassActiveTaskCard, timelinewire.TimelineEligibilityLockedOutside, timelinewire.TimelineLockReasonUnknown},
		{"fwd_auto", timelinewire.TimelineEntryClassInboxAutoForward, timelinewire.TimelineEligibilityMovable, ""},
		{"fwd_human", timelinewire.TimelineEntryClassInboxAutoForward, timelinewire.TimelineEligibilityLockedOutside, timelinewire.TimelineLockReasonOwnerContent},
		{"fwd_owner_req", timelinewire.TimelineEntryClassInboxAutoForward, timelinewire.TimelineEligibilityLockedOutside, timelinewire.TimelineLockReasonOwnerContent},
		{"fwd_legacy", timelinewire.TimelineEntryClassInboxAutoForward, timelinewire.TimelineEligibilityLockedOutside, timelinewire.TimelineLockReasonUnknown},
	}
	for _, tc := range checks {
		got := findTimelineEntry(t, resp.TimelineEntries, tc.id)
		if got.ClassID != tc.wantClass || got.Eligibility != tc.wantElig || got.LockReason != tc.wantLock {
			t.Fatalf("%s = %q/%q/%q, want %q/%q/%q", tc.id, got.ClassID, got.Eligibility, got.LockReason, tc.wantClass, tc.wantElig, tc.wantLock)
		}
	}
}

func TestFeedHistoryAndLivePresentedPlanRecoveryParity(t *testing.T) {
	store, hub, s := newProjectionTestService(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	doneAt := now.Add(-time.Minute)

	// Seed recovered autonomous todos linked to plans whose stored snapshots still hold stale start failure fields.
	if err := store.CreateTodo(ctx, db.TodoRow{
		ID: "todo_rec", Title: "Recovered task", Origin: "conv_parity", PlanID: "plan_rec",
		ItemType: db.ItemTypeTask, Audience: db.AudienceAutonomous,
		CreatedAt: doneAt.Add(-2 * time.Minute), UpdatedAt: doneAt, DoneAt: &doneAt, DoneBy: db.DoneByAuto,
	}); err != nil {
		t.Fatal(err)
	}
	staleTasks, err := json.Marshal([]map[string]any{{
		"todo_id":    "todo_rec",
		"title":      "Recovered task",
		"audience":   "autonomous",
		"error":      "previous launch failed",
		"error_code": "launcher_missing",
		"start":      map[string]any{"state": "failed", "attempt": 1},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateTaskPlan(ctx, db.TaskPlanRow{
		ID: "plan_rec", Conversation: "conv_parity", State: "started",
		Tasks: staleTasks, CreatedAt: doneAt.Add(-2 * time.Minute), UpdatedAt: doneAt.Add(-time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.AppendFeed(ctx, db.FeedRow{
		ID: "plan_item_rec", Conversation: "conv_parity", At: doneAt.Add(-2 * time.Minute), Kind: "plan", Ref: "plan_rec",
	}); err != nil {
		t.Fatal(err)
	}
	// Separate conversation with ONLY a task item (lazy-loads plan_rec via taskCards).
	if err := store.AppendFeed(ctx, db.FeedRow{
		ID: "task_item_lazy", Conversation: "conv_lazy", At: doneAt, Kind: "task", Ref: "todo_rec",
	}); err != nil {
		t.Fatal(err)
	}

	if err := store.CreateTodo(ctx, db.TodoRow{
		ID: "todo_live", Title: "Recovered live task", Origin: "conv_live", PlanID: "plan_live",
		ItemType: db.ItemTypeTask, Audience: db.AudienceAutonomous,
		CreatedAt: doneAt.Add(-2 * time.Minute), UpdatedAt: doneAt, DoneAt: &doneAt, DoneBy: db.DoneByAuto,
	}); err != nil {
		t.Fatal(err)
	}
	liveTasks, err := json.Marshal([]map[string]any{{
		"todo_id":    "todo_live",
		"title":      "Recovered live task",
		"audience":   "autonomous",
		"error":      "previous launch failed",
		"error_code": "launcher_missing",
		"start":      map[string]any{"state": "failed", "attempt": 1},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateTaskPlan(ctx, db.TaskPlanRow{
		ID: "plan_live", Conversation: "conv_live", State: "open",
		Tasks: liveTasks, CreatedAt: doneAt.Add(-2 * time.Minute), UpdatedAt: doneAt.Add(-time.Minute),
	}); err != nil {
		t.Fatal(err)
	}

	hist := readFeedTimelineMeta(t, s, "conv_parity")
	gotPlan := findTimelineEntry(t, hist.TimelineEntries, "plan_item_rec")
	if gotPlan.ClassID != timelinewire.TimelineEntryClassSettledDispatch || gotPlan.Eligibility != timelinewire.TimelineEligibilityMovable {
		t.Fatalf("history plan entry = %+v, want settled_dispatch/movable after planPresentation", gotPlan)
	}

	lazy := readFeedTimelineMeta(t, s, "conv_lazy")
	gotLazy := findTimelineEntry(t, lazy.TimelineEntries, "task_item_lazy")
	if gotLazy.ClassID != timelinewire.TimelineEntryClassSettledDispatch || gotLazy.Eligibility != timelinewire.TimelineEligibilityMovable {
		t.Fatalf("lazy-loaded task entry = %+v, want settled_dispatch/movable after planPresentation", gotLazy)
	}

	// Creating a plan via the real task_plan tool appends the feed item -> broadcastFeedItem, proving real live
	// push metadata matches a negotiated HTTP history read byte-for-byte.
	if _, err := runToolJSON(t, s, "conv_live", "task_plan", map[string]any{
		"tasks": []map[string]any{{
			"title":     "Planned live task",
			"role":      "worker",
			"machine":   "box",
			"cwd":       "/home/me/work",
			"prompt":    "Inspect files",
			"audience":  "autonomous",
			"done_when": []string{"Report inspected files"},
		}},
	}); err != nil {
		t.Fatalf("task_plan: %v", err)
	}
	liveHist := readFeedTimelineMeta(t, s, "conv_live")
	if len(liveHist.Items) != 1 || len(liveHist.TimelineEntries) != 1 {
		t.Fatalf("conv_live feed = %+v", liveHist)
	}
	liveCap, ok := hub.lastFeedBroadcast(liveHist.Items[0].ID)
	if !ok || len(liveCap.ev.TimelineEntries) != 1 {
		t.Fatalf("missing live assistant_feed broadcast for %s", liveHist.Items[0].ID)
	}
	if liveCap.ev.TimelineEntries[0] != liveHist.TimelineEntries[0] {
		t.Fatalf("live broadcast %+v != history %+v", liveCap.ev.TimelineEntries[0], liveHist.TimelineEntries[0])
	}

	// Switch todo_rec audience to "human" through the live todo API and confirm history re-reads lock outside.
	patchBody := bytes.NewBufferString(`{"audience":"human"}`)
	patchReq := httptest.NewRequest(http.MethodPatch, "/api/v1/todos/todo_rec", patchBody)
	patchReq.Header.Set("Content-Type", "application/json")
	patchW := httptest.NewRecorder()
	s.ServeHTTP(patchW, patchReq)
	if patchW.Code != http.StatusOK {
		t.Fatalf("PATCH todo_rec status=%d body=%s", patchW.Code, patchW.Body.String())
	}
	afterHist := readFeedTimelineMeta(t, s, "conv_parity")
	gotAfter := findTimelineEntry(t, afterHist.TimelineEntries, "plan_item_rec")
	if gotAfter.Eligibility != timelinewire.TimelineEligibilityLockedOutside || gotAfter.LockReason != timelinewire.TimelineLockReasonOwnerContent {
		t.Fatalf("after audience=human patch: %+v, want locked_outside/owner_content", gotAfter)
	}
	afterLazy := readFeedTimelineMeta(t, s, "conv_lazy")
	gotAfterLazy := findTimelineEntry(t, afterLazy.TimelineEntries, "task_item_lazy")
	if gotAfterLazy.Eligibility != timelinewire.TimelineEligibilityLockedOutside || gotAfterLazy.LockReason != timelinewire.TimelineLockReasonOwnerContent {
		t.Fatalf("after audience=human patch (lazy): %+v, want locked_outside/owner_content", gotAfterLazy)
	}
}

func TestLiveBroadcastTimeoutPreservesOriginalContextAndConservativeMeta(t *testing.T) {
	store := &projectionTestStore{legacyFindingsStore: &legacyFindingsStore{dispositionTestStore: newDispositionTestStore()}}
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	if err := store.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":   "server",
		"main":         "conv_main",
		"tasks_kernel": true,
	}); err != nil {
		t.Fatal(err)
	}
	baseHub := newResumeFakeHub()
	baseHub.setSessions("server", proto.Session{
		SessionID: "conv_main", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant",
	})
	baseHub.setSessions("box", proto.Session{
		SessionID: "sess_slow", MachineID: "box", Agent: "codex", Status: proto.StatusWorking, Cwd: "/home/me/work", UpdatedAt: now,
	})
	hub := &projectionTestHub{resumeFakeHub: baseHub}
	s := newService(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    safeTestLogf(t),
	})
	t.Cleanup(func() { s.Close() })

	// Warm todo inventory through a normal read before triggering the live task feed broadcast.
	_ = readFeedTimelineMeta(t, s, "conv_other")

	var sawBoundedDeadline bool
	hub.capMu.Lock()
	hub.sessionsListHook = func(callCtx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
		if p.Device == "box" {
			if d, ok := callCtx.Deadline(); ok && time.Until(d) <= 2*time.Second {
				sawBoundedDeadline = true
				return nil, context.DeadlineExceeded
			}
		}
		return hub.resumeFakeHub.DeviceCall(callCtx, p)
	}
	hub.capMu.Unlock()

	if _, err := runToolJSON(t, s, "conv_main", "agent_supervise", map[string]any{
		"machine":    "box",
		"session_id": "sess_slow",
		"title":      "Slow node task",
		"done_when":  []string{"Report status"},
	}); err != nil {
		t.Fatalf("agent_supervise: %v", err)
	}
	var taskCap projectionBroadcastCapture
	var found bool
	hub.capMu.Lock()
	for i := len(hub.feedBroadcasts) - 1; i >= 0; i-- {
		if hub.feedBroadcasts[i].ev.Item.Kind == "task" && hub.feedBroadcasts[i].ev.Conversation == "conv_main" {
			taskCap, found = hub.feedBroadcasts[i], true
			break
		}
	}
	hub.capMu.Unlock()
	if !found {
		t.Fatalf("missing live task broadcast: %+v", hub.feedBroadcasts)
	}
	if !sawBoundedDeadline {
		t.Fatal("sessions.list for box did not receive a bounded <=2s projection deadline")
	}
	if taskCap.ctxErr != nil {
		t.Fatalf("broadcast used expired context: %v", taskCap.ctxErr)
	}
	if len(taskCap.ev.TimelineEntries) != 1 || taskCap.ev.TimelineEntries[0].Eligibility != timelinewire.TimelineEligibilityLockedOutside {
		t.Fatalf("timed-out live projection must fail closed: %+v", taskCap.ev.TimelineEntries)
	}
}

func TestFeedRoutedAndForwardApplyPlanEvidenceAndLockMissingTodo(t *testing.T) {
	store, _, s := newProjectionTestService(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	doneAt := now.Add(-2 * time.Minute)

	// Plan-linked autonomous done todo whose plan carries owner_started=true must lock both routed and forward rows.
	if err := store.CreateTodo(ctx, db.TodoRow{
		ID: "todo_plan_owner", Title: "Owner started plan task", Origin: "conv_plan_routed", PlanID: "plan_owner_ev",
		ItemType: db.ItemTypeTask, Audience: db.AudienceAutonomous,
		CreatedAt: doneAt.Add(-time.Minute), UpdatedAt: doneAt, DoneAt: &doneAt, DoneBy: db.DoneByAuto,
	}); err != nil {
		t.Fatal(err)
	}
	planTasks, err := json.Marshal([]map[string]any{{
		"todo_id":       "todo_plan_owner",
		"title":         "Owner started plan task",
		"audience":      "autonomous",
		"owner_started": true,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateTaskPlan(ctx, db.TaskPlanRow{
		ID: "plan_owner_ev", Conversation: "conv_plan_routed", State: "started",
		Tasks: planTasks, CreatedAt: doneAt.Add(-time.Minute), UpdatedAt: doneAt,
	}); err != nil {
		t.Fatal(err)
	}

	routedBody := []byte(`{"from":"assistant","text":"Routed update to plan task"}`)
	fwdBody := []byte(`{"inbox_item":"inbox-1","todo_forward_status":"forwarded","text":"Inbox auto-forward (forwarded)"}`)
	queuedBody := []byte(`{"inbox_item":"inbox-2","todo_forward_status":"queued","text":"Inbox auto-forward (queued)"}`)
	feedRows := []db.FeedRow{
		{ID: "routed_plan_owner", Conversation: "conv_plan_routed", At: now.Add(-40 * time.Second), Kind: "routed", Ref: "todo_plan_owner", Body: routedBody},
		{ID: "fwd_plan_owner", Conversation: "conv_plan_routed", At: now.Add(-30 * time.Second), Kind: "routed", Ref: "todo_plan_owner", Body: fwdBody},
		{ID: "fwd_missing_todo", Conversation: "conv_plan_routed", At: now.Add(-20 * time.Second), Kind: "routed", Ref: "todo_does_not_exist", Body: fwdBody},
		{ID: "fwd_empty_ref", Conversation: "conv_plan_routed", At: now.Add(-10 * time.Second), Kind: "routed", Ref: "", Body: queuedBody},
	}
	for _, row := range feedRows {
		if err := store.AppendFeed(ctx, row); err != nil {
			t.Fatal(err)
		}
	}

	resp := readFeedTimelineMeta(t, s, "conv_plan_routed")
	checks := []struct {
		id        string
		wantClass timelinewire.TimelineEntryClass
		wantElig  timelinewire.TimelineEligibility
		wantLock  timelinewire.TimelineLockReason
	}{
		{"routed_plan_owner", timelinewire.TimelineEntryClassActiveTaskCard, timelinewire.TimelineEligibilityLockedOutside, timelinewire.TimelineLockReasonOwnerContent},
		{"fwd_plan_owner", timelinewire.TimelineEntryClassInboxAutoForward, timelinewire.TimelineEligibilityLockedOutside, timelinewire.TimelineLockReasonOwnerContent},
		{"fwd_missing_todo", timelinewire.TimelineEntryClassInboxAutoForward, timelinewire.TimelineEligibilityLockedOutside, timelinewire.TimelineLockReasonUnknown},
		{"fwd_empty_ref", timelinewire.TimelineEntryClassInboxAutoForward, timelinewire.TimelineEligibilityLockedOutside, timelinewire.TimelineLockReasonUnknown},
	}
	for _, tc := range checks {
		got := findTimelineEntry(t, resp.TimelineEntries, tc.id)
		if got.ClassID != tc.wantClass || got.Eligibility != tc.wantElig || got.LockReason != tc.wantLock {
			t.Fatalf("%s = %q/%q/%q, want %q/%q/%q", tc.id, got.ClassID, got.Eligibility, got.LockReason, tc.wantClass, tc.wantElig, tc.wantLock)
		}
	}
}
