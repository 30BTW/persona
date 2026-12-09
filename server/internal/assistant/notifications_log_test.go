//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type notificationsReadFailStore struct {
	memStore
	mu       sync.Mutex
	failRead bool
	putCount int
}

func (s *notificationsReadFailStore) setFailRead(v bool) {
	s.mu.Lock()
	s.failRead = v
	s.mu.Unlock()
}

func (s *notificationsReadFailStore) notifPutCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.putCount
}

func (s *notificationsReadFailStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	fail := s.failRead && key == notificationsKey
	s.mu.Unlock()
	if fail {
		return false, errors.New("transient notifications read failure")
	}
	return s.memStore.Setting(ctx, key, out)
}

func (s *notificationsReadFailStore) PutSetting(ctx context.Context, key string, value any) error {
	if key == notificationsKey {
		s.mu.Lock()
		s.putCount++
		s.mu.Unlock()
	}
	return s.memStore.PutSetting(ctx, key, value)
}

func TestNotificationsLogRecordsNotifyUserAndAcks(t *testing.T) {
	hub := newFakeHub()
	hub.sessions = map[string][]proto.Session{
		"mac": {{MachineID: "mac", SessionID: "chat-1", Title: "Release notes", Assistant: true}},
	}
	s := newTestService(t, hub)
	ctx := context.Background()

	// Record a notify_user tool call.
	res := s.Tool(ctx, ToolCall{
		Name:      "notify_user",
		Arguments: json.RawMessage(`{"title":"Build green","body":"Canary deployment finished"}`),
		MachineID: "mac",
		SessionID: "chat-1",
	})
	if res.IsError {
		t.Fatalf("notify_user failed: %+v", res)
	}

	// Extension tokens must be denied access.
	extReq := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications", nil)
	extReq.Header.Set(RoleHeader, roleExtension)
	extRec := httptest.NewRecorder()
	s.ServeHTTP(extRec, extReq)
	if extRec.Code != http.StatusForbidden {
		t.Fatalf("extension GET status = %d, want 403", extRec.Code)
	}

	// Full-access client reads the persisted notification.
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET notifications status = %d body=%s", rec.Code, rec.Body.String())
	}
	var list assistantwire.NotificationsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(list.Notifications) != 1 {
		t.Fatalf("got %d notifications, want 1: %+v", len(list.Notifications), list.Notifications)
	}
	got := list.Notifications[0]
	if got.Kind != assistantwire.NotificationKindNotifyUser || got.Title != "Build green" || got.Body != "Canary deployment finished" {
		t.Fatalf("unexpected notification: %+v", got)
	}
	if string(got.MachineID) != "mac" || string(got.SessionID) != "chat-1" || got.ConversationTitle != "Release notes" {
		t.Fatalf("unexpected link metadata: %+v", got)
	}
	if got.Ack.State != assistantwire.NotificationAckUnhandled || !got.Ack.At.IsZero() {
		t.Fatalf("new notification should start unhandled, got ack=%+v", got.Ack)
	}

	// Reject invalid ack state with 400 Bad Request.
	badAckRec := httptest.NewRecorder()
	s.ServeHTTP(badAckRec, httptest.NewRequest(http.MethodPost, "/api/v1/assistant/notifications/"+string(got.ID)+"/ack", strings.NewReader(`{"state":"bogus"}`)))
	if badAckRec.Code != http.StatusBadRequest {
		t.Fatalf("invalid ack state status = %d, want 400 body=%s", badAckRec.Code, badAckRec.Body.String())
	}

	// Acknowledge it (omitted body defaults to state=handled), verify persistence across a fresh in-memory cache reload.
	ackRec := httptest.NewRecorder()
	s.ServeHTTP(ackRec, httptest.NewRequest(http.MethodPost, "/api/v1/assistant/notifications/"+string(got.ID)+"/ack", nil))
	if ackRec.Code != http.StatusOK {
		t.Fatalf("POST ack status = %d body=%s", ackRec.Code, ackRec.Body.String())
	}
	var ackResp assistantwire.NotificationAckResponse
	if err := json.Unmarshal(ackRec.Body.Bytes(), &ackResp); err != nil {
		t.Fatalf("decode ack: %v", err)
	}
	if ackResp.Notification.Ack.State != assistantwire.NotificationAckHandled || ackResp.Notification.Ack.At.IsZero() {
		t.Fatalf("expected ack state=handled with timestamp after ack, got %+v", ackResp.Notification.Ack)
	}

	// Clear in-memory cache to prove state is loaded from the persistent store.
	s.notifs.mu.Lock()
	s.notifs.loaded = false
	s.notifs.items = nil
	s.notifs.mu.Unlock()

	rec2 := httptest.NewRecorder()
	s.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("GET after reload status = %d", rec2.Code)
	}
	var list2 assistantwire.NotificationsResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &list2); err != nil {
		t.Fatalf("decode reloaded list: %v", err)
	}
	if len(list2.Notifications) != 1 || list2.Notifications[0].Ack.State != assistantwire.NotificationAckHandled || list2.Notifications[0].Ack.At.IsZero() {
		t.Fatalf("persisted ack lost after reload: %+v", list2.Notifications)
	}

	// Reopen (state=unhandled) clears handled state and timestamp.
	unackRec := httptest.NewRecorder()
	s.ServeHTTP(unackRec, httptest.NewRequest(http.MethodPost, "/api/v1/assistant/notifications/"+string(got.ID)+"/ack", strings.NewReader(`{"state":"unhandled"}`)))
	if unackRec.Code != http.StatusOK {
		t.Fatalf("POST unack status = %d body=%s", unackRec.Code, unackRec.Body.String())
	}
	var unackResp assistantwire.NotificationAckResponse
	if err := json.Unmarshal(unackRec.Body.Bytes(), &unackResp); err != nil {
		t.Fatalf("decode unack: %v", err)
	}
	if unackResp.Notification.Ack.State != assistantwire.NotificationAckUnhandled || !unackResp.Notification.Ack.At.IsZero() {
		t.Fatalf("expected unhandled ack after state=unhandled, got %+v", unackResp.Notification.Ack)
	}
}

func TestNotificationsLogMergesAndDeduplicatesScheduledRuns(t *testing.T) {
	hub := newFakeHub()
	s := newTestService(t, hub)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	sc, err := s.schedule().LockedSchedule(ctx)
	if err != nil {
		t.Fatalf("lockedSchedule: %v", err)
	}
	sc.Tasks = []schedule.Task{
		{ID: "job-1", Title: "Morning digest", RunMachineID: "mac", RunSessionID: "sess-job-1"},
		{ID: "job-2", Title: "Nightly check", RunMachineID: "mac", RunSessionID: "sess-job-2"},
		{ID: "page-job", Title: "Dashboard refresh", PageID: "page-1", RunMachineID: "mac", RunSessionID: "sess-page"},
	}
	sc.Runs = []schedule.ScheduleRun{
		// Covered by a recorded notify_user in the same session window: must not duplicate.
		{ID: "r1", Kind: "routine", RefID: "job-1", Title: "Morning digest", At: now.Add(-2 * time.Minute), Status: schedule.RunOK, MachineID: "mac", SessionID: "sess-job-1"},
		// Standalone historical run: must appear as routine_push and be ackable via run:r2.
		{ID: "r2", Kind: "routine", RefID: "job-2", Title: "Nightly check", At: now.Add(-15 * time.Minute), Status: schedule.RunFailed, Error: "upstream timeout", MachineID: "mac", SessionID: "sess-job-2"},
		// Dashboard routine run: never pushes, must be excluded.
		{ID: "r3", Kind: "routine", RefID: "page-job", Title: "Dashboard refresh", At: now.Add(-5 * time.Minute), Status: schedule.RunOK, MachineID: "mac", SessionID: "sess-page"},
		// Owner-skipped run: must be excluded.
		{ID: "r4", Kind: "routine", RefID: "job-2", Title: "Nightly check", At: now.Add(-20 * time.Minute), Status: schedule.RunSkipped, OwnerSkipped: true, MachineID: "mac", SessionID: "sess-job-2"},
	}
	sc.Mu.Unlock()

	s.recordNotification(ctx, notificationEntry{
		id:        "ntf_morning",
		kind:      assistantwire.NotificationKindNotifyUser,
		source:    cardNotifyUser,
		title:     "Morning digest ready",
		body:      "3 items need review",
		at:        now.Add(-1 * time.Minute),
		machineID: "mac",
		sessionID: "sess-job-1",
	})

	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET notifications status = %d body=%s", rec.Code, rec.Body.String())
	}
	var list assistantwire.NotificationsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(list.Notifications) != 2 {
		t.Fatalf("got %d notifications, want 2 (deduped r1, excluded r3/r4): %+v", len(list.Notifications), list.Notifications)
	}
	if string(list.Notifications[0].ID) != "ntf_morning" || string(list.Notifications[0].TaskID) != "job-1" || list.Notifications[0].TaskTitle != "Morning digest" {
		t.Fatalf("first item should be newest notify_user enriched with task metadata: %+v", list.Notifications[0])
	}
	if string(list.Notifications[1].ID) != "run:r2" || list.Notifications[1].Kind != assistantwire.NotificationKindRoutinePush || list.Notifications[1].RunStatus != assistantwire.NotificationRunStatusFailed || list.Notifications[1].Body != "upstream timeout" {
		t.Fatalf("second item should be fallback run:r2: %+v", list.Notifications[1])
	}

	// Acking a fallback run notification persists and reflects on subsequent reads.
	ackRec := httptest.NewRecorder()
	s.ServeHTTP(ackRec, httptest.NewRequest(http.MethodPost, "/api/v1/assistant/notifications/run:r2/ack", strings.NewReader(`{"state":"handled"}`)))
	if ackRec.Code != http.StatusOK {
		t.Fatalf("ack run:r2 status = %d body=%s", ackRec.Code, ackRec.Body.String())
	}
	rec2 := httptest.NewRecorder()
	s.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications", nil))
	var list2 assistantwire.NotificationsResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &list2); err != nil {
		t.Fatalf("decode2: %v", err)
	}
	if string(list2.Notifications[1].ID) != "run:r2" || list2.Notifications[1].Ack.State != assistantwire.NotificationAckHandled || list2.Notifications[1].Ack.At.IsZero() {
		t.Fatalf("expected run:r2 to stay acked: %+v", list2.Notifications[1])
	}
}

func TestNotificationsLogFailedLoadDoesNotOverwritePersistedLog(t *testing.T) {
	hub := newFakeHub()
	st := &notificationsReadFailStore{}
	s := withSettings(t, hub, New(Options{Hub: hub, Store: func() Store { return st }, Logf: testLogf(t)}))
	ctx := context.Background()

	priorAt := time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Second)
	ackedAt := priorAt.Add(2 * time.Minute)
	prior := persistedNotifications{
		Items: []assistantwire.NotificationRecord{
			{
				ID:    "ntf_existing",
				Kind:  assistantwire.NotificationKindNotifyUser,
				Title: "Prior alert",
				Body:  "Must not be dropped",
				At:    priorAt,
				Ack:   assistantwire.HandledNotificationAck(ackedAt),
			},
		},
		AckedRuns: map[string]time.Time{"run-old": ackedAt},
	}
	if err := st.memStore.PutSetting(ctx, notificationsKey, prior); err != nil {
		t.Fatalf("seed persisted notifications: %v", err)
	}

	// Simulate a transient store read failure while writes would still succeed.
	st.setFailRead(true)
	s.recordNotification(ctx, notificationEntry{
		id:    "ntf_during_outage",
		kind:  assistantwire.NotificationKindNotifyUser,
		title: "Transient outage alert",
		at:    time.Now().UTC(),
	})

	if got := st.notifPutCount(); got != 0 {
		t.Fatalf("PutSetting called %d time(s) after failed load, want 0", got)
	}
	s.notifs.mu.Lock()
	loaded := s.notifs.loaded
	memLen := len(s.notifs.items)
	saveErr := s.saveNotificationsLocked(ctx, time.Now().UTC())
	s.notifs.mu.Unlock()
	if loaded || memLen != 0 {
		t.Fatalf("expected unloaded empty cache after failed load, got loaded=%v len=%d", loaded, memLen)
	}
	if !errors.Is(saveErr, errNotificationsUnavailable) {
		t.Fatalf("saveNotificationsLocked while unloaded err = %v, want %v", saveErr, errNotificationsUnavailable)
	}

	// Once the read succeeds again, prior history and ack state remain intact and new records append.
	st.setFailRead(false)
	s.recordNotification(ctx, notificationEntry{
		id:    "ntf_after_recovery",
		kind:  assistantwire.NotificationKindNotifyUser,
		title: "Recovered alert",
		at:    time.Now().UTC(),
	})

	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET notifications after recovery status = %d body=%s", rec.Code, rec.Body.String())
	}
	var list assistantwire.NotificationsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(list.Notifications) != 2 {
		t.Fatalf("got %d notifications after recovery, want 2: %+v", len(list.Notifications), list.Notifications)
	}
	if list.Notifications[0].ID != "ntf_after_recovery" || list.Notifications[1].ID != "ntf_existing" || !list.Notifications[1].Ack.Handled() {
		t.Fatalf("prior notification or ack state lost after recovery: %+v", list.Notifications)
	}
}

func TestNotificationsLogDeduplicatesLongRoutineRuns(t *testing.T) {
	ft := newFleetTest(t)
	s := ft.s
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	// Seed the node's reply before testing the single completion below.
	ft.d.setSessions("mac", []proto.Session{{
		MachineID: "mac",
		SessionID: "sess-long",
		Title:     "Deep audit",
		Assistant: true,
		Status:    proto.StatusDone,
		LastText:  "Deep audit completed with 0 regressions",
		UpdatedAt: now,
	}})

	longTask := schedule.Task{ID: "job-long", Title: "Deep audit", RunMachineID: "mac", RunSessionID: "sess-long"}
	legacyTask := schedule.Task{ID: "job-legacy", Title: "Legacy check", RunMachineID: "mac", RunSessionID: "sess-legacy"}
	s.fleetTakeSnapshot(Snapshot{Tasks: []assistantwire.TaskView{
		{ID: longTask.ID, Label: longTask.Title, RunMachineID: longTask.RunMachineID, RunSessionID: longTask.RunSessionID},
		{ID: legacyTask.ID, Label: legacyTask.Title, RunMachineID: legacyTask.RunMachineID, RunSessionID: legacyTask.RunSessionID},
	}})

	sc, err := s.schedule().LockedSchedule(ctx)
	if err != nil {
		t.Fatalf("lockedSchedule: %v", err)
	}
	sc.Tasks = []schedule.Task{longTask, legacyTask}
	sc.Runs = []schedule.ScheduleRun{
		// 20-minute routine run whose finish arrives via notifyFinishedNow well past the old 10m window.
		{
			ID:        "r-long",
			Kind:      "routine",
			RefID:     "job-long",
			Title:     "Deep audit",
			At:        now.Add(-20 * time.Minute),
			Status:    schedule.RunOK,
			MachineID: "mac",
			SessionID: "sess-long",
		},
		// Legacy routine run (no run_id on its persisted finish record) that finished 18m after start.
		{
			ID:        "r-legacy-1",
			Kind:      "routine",
			RefID:     "job-legacy",
			Title:     "Legacy check",
			At:        now.Add(-25 * time.Minute),
			Status:    schedule.RunOK,
			MachineID: "mac",
			SessionID: "sess-legacy",
		},
		// Subsequent run in the same session 2m after r-legacy-1 finished, with no notification of its own.
		{
			ID:        "r-legacy-2",
			Kind:      "routine",
			RefID:     "job-legacy",
			Title:     "Legacy check",
			At:        now.Add(-5 * time.Minute),
			Status:    schedule.RunOK,
			MachineID: "mac",
			SessionID: "sess-legacy",
		},
	}
	sc.Mu.Unlock()

	// Seed a legacy persisted routine_done record (empty RunID) 18m after r-legacy-1 started.
	s.notifs.mu.Lock()
	if err := s.loadNotificationsLocked(ctx); err != nil {
		s.notifs.mu.Unlock()
		t.Fatalf("loadNotificationsLocked: %v", err)
	}
	s.notifs.items = append(s.notifs.items, assistantwire.NotificationRecord{
		ID:        "ntf_legacy_long",
		Kind:      assistantwire.NotificationKindRoutinePush,
		Source:    "routine_done",
		Title:     "Legacy check",
		Body:      "Completed after 18 minutes",
		At:        now.Add(-7 * time.Minute),
		MachineID: "mac",
		SessionID: "sess-legacy",
		TaskID:    "job-legacy",
		TaskTitle: "Legacy check",
		Ack:       assistantwire.UnhandledNotificationAck(),
	})
	if err := s.saveNotificationsLocked(ctx, now); err != nil {
		s.notifs.mu.Unlock()
		t.Fatalf("saveNotificationsLocked: %v", err)
	}
	s.notifs.mu.Unlock()

	// Simulate the 20-minute turn for r-long starting right after r-long.At and finishing now.
	tb := s.turnsBook()
	tb.working("mac/sess-long", now.Add(-20*time.Minute+5*time.Second))
	gen := tb.ended("mac/sess-long", now.Add(-time.Minute), false)
	s.notifyFinishedNow("mac", "sess-long", gen, s.notifyTimings(), supervisionEnd{})
	// The routine's record is written once the hub has answered its push (off the caller's way).
	waitFor(t, "the routine's notification", func() bool {
		s.notifs.mu.Lock()
		defer s.notifs.mu.Unlock()
		for _, it := range s.notifs.items {
			if it.Source == "routine_done" && string(it.SessionID) == "sess-long" {
				return true
			}
		}
		return false
	})

	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET notifications status = %d body=%s", rec.Code, rec.Body.String())
	}
	var list assistantwire.NotificationsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode: %v", err)
	}

	// Expect exactly 3 entries:
	// 1. routine_done for r-long (linked by RunID, no duplicate run:r-long)
	// 2. run:r-legacy-2 (uncovered subsequent run, not masked by r-legacy-1's finish record)
	// 3. ntf_legacy_long (legacy record covering r-legacy-1 at +18m, no duplicate run:r-legacy-1)
	if len(list.Notifications) != 3 {
		t.Fatalf("got %d notifications, want 3: %+v", len(list.Notifications), list.Notifications)
	}
	var sawLongDone, sawLegacyDone, sawLegacy2 bool
	for _, it := range list.Notifications {
		switch {
		case it.Source == "routine_done" && string(it.SessionID) == "sess-long":
			sawLongDone = true
			if string(it.RunID) != "r-long" || string(it.TaskID) != "job-long" || it.RunStatus != assistantwire.NotificationRunStatusOK {
				t.Fatalf("routine_done for long run missing run linkage: %+v", it)
			}
		case string(it.ID) == "run:r-long":
			t.Fatalf("long routine run duplicated as fallback run:r-long: %+v", list.Notifications)
		case string(it.ID) == "run:r-legacy-1":
			t.Fatalf("legacy long routine run duplicated as fallback run:r-legacy-1: %+v", list.Notifications)
		case string(it.ID) == "ntf_legacy_long":
			sawLegacyDone = true
		case string(it.ID) == "run:r-legacy-2":
			sawLegacy2 = true
		}
	}
	if !sawLongDone || !sawLegacyDone || !sawLegacy2 {
		t.Fatalf("unexpected notification set (long=%v legacy=%v legacy2=%v): %+v", sawLongDone, sawLegacyDone, sawLegacy2, list.Notifications)
	}
}

// TestNotificationsLogNamesConversationsForTheOwner: the main conversation is called by that name in the reader's
// language (also on records written before, which carry the node's title), and a conversation not named yet gives no
// title rather than the directory's name.
func TestNotificationsLogNamesConversationsForTheOwner(t *testing.T) {
	hub := newFakeHub()
	hub.sessions = map[string][]proto.Session{
		"mac": {
			{MachineID: "mac", SessionID: "conv-main", Title: "assistant", Cwd: "/home/me/.persona/assistant", Assistant: true},
			{MachineID: "mac", SessionID: "conv-new", Title: "assistant", Cwd: "/home/me/.persona/assistant", Assistant: true},
			{MachineID: "mac", SessionID: "conv-trip", Title: "Trip to Osaka", Cwd: "/home/me/.persona/assistant", Assistant: true},
		},
	}
	s := newTestService(t, hub)
	setSettings(t, s, func(v *Settings) { v.Main = "conv-main" })
	ctx := context.Background()
	at := time.Now().UTC().Add(-time.Hour)

	s.recordNotification(ctx, notificationEntry{id: "ntf_main", kind: assistantwire.NotificationKindNotifyUser, title: "Leave now", machineID: "mac", sessionID: "conv-main", at: at})
	s.recordNotification(ctx, notificationEntry{id: "ntf_new", kind: assistantwire.NotificationKindNotifyUser, title: "Draft ready", machineID: "mac", sessionID: "conv-new", at: at})
	s.recordNotification(ctx, notificationEntry{id: "ntf_trip", kind: assistantwire.NotificationKindNotifyUser, title: "Hotel booked", machineID: "mac", sessionID: "conv-trip", at: at})
	// A record written before this rule kept the node's title.
	s.recordNotification(ctx, notificationEntry{id: "ntf_old", kind: assistantwire.NotificationKindNotifyUser, title: "Flight check-in", machineID: "mac", sessionID: "conv-main", conversationTitle: "assistant", at: at})

	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET notifications status = %d body=%s", rec.Code, rec.Body.String())
	}
	var list assistantwire.NotificationsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	titles := map[string]string{}
	for _, n := range list.Notifications {
		titles[string(n.ID)] = n.ConversationTitle
	}
	mainName := i18n.T(s.lang(ctx), "assistant-feishu_cards.main_chat")
	want := map[string]string{"ntf_main": mainName, "ntf_old": mainName, "ntf_new": "", "ntf_trip": "Trip to Osaka"}
	for id, w := range want {
		if got, ok := titles[id]; !ok || got != w {
			t.Errorf("%s conversation_title = %q (listed %v), want %q", id, got, ok, w)
		}
	}
}

// listNotificationsForTest reads GET /api/v1/assistant/notifications into id → record.
func listNotificationsForTest(t *testing.T, s *Service) map[string]assistantwire.NotificationRecord {
	t.Helper()
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET notifications status = %d body=%s", rec.Code, rec.Body.String())
	}
	var list assistantwire.NotificationsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	out := make(map[string]assistantwire.NotificationRecord, len(list.Notifications))
	for _, n := range list.Notifications {
		out[string(n.ID)] = n
	}
	return out
}

func ackNotificationForTest(t *testing.T, s *Service, id, state string) {
	t.Helper()
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/assistant/notifications/"+id+"/ack", strings.NewReader(`{"state":"`+state+`"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("ack %s %s status = %d body=%s", id, state, rec.Code, rec.Body.String())
	}
}

// TestNotificationsLogScheduledRunsStartHandledUnlessTheyNeedTheOwner (#22038): a scheduled run that went as planned is
// history, listed handled; a failed one starts unhandled; the owner can reopen a handled run and it stays reopened.
func TestNotificationsLogScheduledRunsStartHandledUnlessTheyNeedTheOwner(t *testing.T) {
	hub := newFakeHub()
	s := newTestService(t, hub)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	sc, err := s.schedule().LockedSchedule(ctx)
	if err != nil {
		t.Fatalf("lockedSchedule: %v", err)
	}
	sc.Tasks = []schedule.Task{{ID: "job-1", Title: "Evening review", RunMachineID: "mac", RunSessionID: "sess-1"},
		{ID: "job-2", Title: "Weekly report", RunMachineID: "mac", RunSessionID: "sess-2"}}
	sc.Runs = []schedule.ScheduleRun{
		{ID: "ok1", Kind: "routine", RefID: "job-1", Title: "Evening review", At: now.Add(-3 * time.Hour), Status: schedule.RunOK, MachineID: "mac", SessionID: "sess-1"},
		{ID: "bad1", Kind: "routine", RefID: "job-2", Title: "Weekly report", At: now.Add(-2 * time.Hour), Status: schedule.RunFailed, Error: "calendar sign-in expired", MachineID: "mac", SessionID: "sess-2"},
	}
	sc.Mu.Unlock()

	got := listNotificationsForTest(t, s)
	if ack := got["run:ok1"].Ack; !ack.Handled() || !ack.At.Equal(now.Add(-3*time.Hour)) {
		t.Fatalf("a run that went as planned should start handled at its time, got %+v", ack)
	}
	if ack := got["run:bad1"].Ack; ack.Handled() {
		t.Fatalf("a failed run should start unhandled, got %+v", ack)
	}

	ackNotificationForTest(t, s, "run:ok1", "unhandled")
	if ack := listNotificationsForTest(t, s)["run:ok1"].Ack; ack.Handled() {
		t.Fatalf("a reopened run should stay unhandled, got %+v", ack)
	}
	// The reopen outlives a restart of the manager (it is in the persisted book).
	s.notifs.mu.Lock()
	s.notifs.loaded, s.notifs.items, s.notifs.ackedRuns, s.notifs.reopenedRuns = false, nil, nil, nil
	s.notifs.mu.Unlock()
	if ack := listNotificationsForTest(t, s)["run:ok1"].Ack; ack.Handled() {
		t.Fatalf("a reopened run should stay unhandled after a reload, got %+v", ack)
	}
	ackNotificationForTest(t, s, "run:ok1", "handled")
	if ack := listNotificationsForTest(t, s)["run:ok1"].Ack; !ack.Handled() {
		t.Fatalf("a run handled again should be handled, got %+v", ack)
	}
}

// TestNotificationsLogRoutinePushesStartHandledUnlessTheyNeedTheOwner (#22038): a scheduled task's pushed result
// starts handled; a question or cut-off turn, a failed run and an undelivered push start (or turn) unhandled;
// notify_user alerts always start unhandled.
func TestNotificationsLogRoutinePushesStartHandledUnlessTheyNeedTheOwner(t *testing.T) {
	hub := newFakeHub()
	s := newTestService(t, hub)
	ctx := context.Background()
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	routine := func(id string) notificationEntry {
		return notificationEntry{id: id, kind: assistantwire.NotificationKindRoutinePush, source: "routine_done", title: "3 things done",
			machineID: "mac", sessionID: "sess-1", taskID: "job-1", taskTitle: "Evening review", runStatus: assistantwire.NotificationRunStatusOK, at: at}
	}
	s.recordNotification(ctx, routine("ntf_done"))
	asks := routine("ntf_asks")
	asks.needsOwner = true
	s.recordNotification(ctx, asks)
	failed := routine("ntf_failed")
	failed.runStatus = assistantwire.NotificationRunStatusFailed
	s.recordNotification(ctx, failed)
	undelivered := routine("ntf_undelivered")
	undelivered.deliveryFailed, undelivered.deliveryReason = true, "hub unreachable"
	s.recordNotification(ctx, undelivered)
	s.recordNotification(ctx, routine("ntf_later_failed"))
	s.recordNotification(ctx, notificationEntry{id: "ntf_alert", kind: assistantwire.NotificationKindNotifyUser, title: "Leave now", at: at})

	got := listNotificationsForTest(t, s)
	if ack := got["ntf_done"].Ack; !ack.Handled() || !ack.At.Equal(at) {
		t.Fatalf("a pushed result that asks nothing should start handled at its time, got %+v", ack)
	}
	for _, id := range []string{"ntf_asks", "ntf_failed", "ntf_undelivered", "ntf_alert"} {
		if got[id].Ack.Handled() {
			t.Errorf("%s should start unhandled, got %+v", id, got[id].Ack)
		}
	}

	// The hub reports later that no device took the push: nobody was told, so it needs the owner now.
	s.PushDeliveryFailed(ctx, PushDeliveryFailed{NotificationID: "ntf_later_failed", Outcome: assistantwire.PushDeliveryOutcomeRefused})
	s.notifs.deliveryWG.Wait()
	if ack := listNotificationsForTest(t, s)["ntf_later_failed"].Ack; ack.Handled() {
		t.Fatalf("a routine push no device took should turn unhandled, got %+v", ack)
	}

	// Written again (the same id), a record the owner reopened keeps the owner's state.
	ackNotificationForTest(t, s, "ntf_done", "unhandled")
	s.recordNotification(ctx, routine("ntf_done"))
	if ack := listNotificationsForTest(t, s)["ntf_done"].Ack; ack.Handled() {
		t.Fatalf("a rewrite should keep the owner's reopen, got %+v", ack)
	}
}
