package integration_test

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

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type handoffMainTestHub struct {
	testHub
	mu       sync.RWMutex
	locale   string
	sessions map[string][]proto.Session
}

func (h *handoffMainTestHub) setLocale(locale string) {
	h.mu.Lock()
	h.locale = locale
	h.mu.Unlock()
}

func (h *handoffMainTestHub) Hello(context.Context) (assistant.Hello, error) {
	h.mu.RLock()
	locale := h.locale
	h.mu.RUnlock()
	return assistant.Hello{
		Locale:    locale,
		Owner:     "Example owner",
		Assistant: w.Placement{MachineID: "server", Machines: []string{"server"}},
	}, nil
}

func (h *handoffMainTestHub) DeviceCall(_ context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	h.mu.RLock()
	list := append([]proto.Session(nil), h.sessions[call.Device]...)
	ids := make([]assistant.Device, 0, len(h.sessions))
	for id := range h.sessions {
		ids = append(ids, assistant.Device{ID: id, Name: id, Online: true})
	}
	h.mu.RUnlock()
	switch call.Method {
	case w.DeviceDevicesList:
		if len(ids) == 0 {
			ids = []assistant.Device{{ID: "server", Name: "server", Online: true}}
		}
		return json.Marshal(map[string]any{"devices": ids, "complete": true})
	case w.DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": list})
	case w.DeviceSessionGet:
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &p)
		for _, s := range list {
			if s.SessionID == p.SessionID {
				return json.Marshal(map[string]any{"session": s, "ok": true})
			}
		}
		return json.Marshal(map[string]any{"ok": false})
	default:
		return json.Marshal(map[string]any{})
	}
}

type handoffMainTestStore struct {
	*failingReconcileStore
	logicalMu  sync.RWMutex
	logical    []db.LogicalConversation
	logicalErr error
	doneMu     sync.RWMutex
	doneRows   map[string]db.InboxRow
}

func (s *handoffMainTestStore) setLogicalErr(err error) {
	s.logicalMu.Lock()
	s.logicalErr = err
	s.logicalMu.Unlock()
}

func (s *handoffMainTestStore) LogicalConversation(_ context.Context, machine, session string) (*db.LogicalConversation, error) {
	s.logicalMu.RLock()
	defer s.logicalMu.RUnlock()
	for i := range s.logical {
		if s.logical[i].MachineID == machine && s.logical[i].SessionID == session {
			cp := s.logical[i]
			return &cp, nil
		}
	}
	return nil, nil
}

func (s *handoffMainTestStore) LogicalConversations(context.Context) ([]db.LogicalConversation, error) {
	s.logicalMu.RLock()
	defer s.logicalMu.RUnlock()
	if s.logicalErr != nil {
		return nil, s.logicalErr
	}
	out := make([]db.LogicalConversation, len(s.logical))
	copy(out, s.logical)
	return out, nil
}

func (s *handoffMainTestStore) AdoptConversationAliases(context.Context, string, string, string, string, string, string, []string) error {
	return nil
}
func (s *handoffMainTestStore) AcquireConversationLease(context.Context, db.ConversationLeaseRequest) (*db.ConversationLease, *db.LogicalConversation, error) {
	return nil, nil, nil
}
func (s *handoffMainTestStore) RenewConversationLease(context.Context, *db.ConversationLease, time.Duration) (time.Time, error) {
	return time.Time{}, nil
}
func (s *handoffMainTestStore) ReleaseConversationLease(context.Context, *db.ConversationLease) error {
	return nil
}
func (s *handoffMainTestStore) CheckConversationEpoch(context.Context, string, string, int64) (*db.LogicalConversation, error) {
	return nil, nil
}
func (s *handoffMainTestStore) BeginConversationSwitch(context.Context, string, string, db.ConversationSwitch) error {
	return nil
}
func (s *handoffMainTestStore) PrepareConversationSegment(context.Context, string, string, string, logwire.Segment, db.SegmentRoute, int) error {
	return nil
}
func (s *handoffMainTestStore) ActivateConversationSegment(context.Context, string, string, string, int64) error {
	return nil
}
func (s *handoffMainTestStore) ConversationSwitch(context.Context, string, string, string) (*db.ConversationSwitch, error) {
	return nil, nil
}
func (s *handoffMainTestStore) ObserveConversationSource(context.Context, string, string, string) error {
	return nil
}
func (s *handoffMainTestStore) ObserveConversationRevision(context.Context, string, string, int64) error {
	return nil
}
func (s *handoffMainTestStore) ConversationSegmentClosed(context.Context, string) error {
	return nil
}
func (s *handoffMainTestStore) EnqueueConversationInput(context.Context, string, string, string, int64, json.RawMessage) error {
	return nil
}
func (s *handoffMainTestStore) ConversationInputReceipt(context.Context, string, string, string, json.RawMessage) (string, error) {
	return "", nil
}
func (s *handoffMainTestStore) ClaimConversationInput(context.Context, string, string, int64) (*db.ConversationInput, error) {
	return nil, nil
}
func (s *handoffMainTestStore) ResolveConversationInput(context.Context, string, string, string, string) error {
	return nil
}

var _ ports.LogicalConversationStore = (*handoffMainTestStore)(nil)

func (s *handoffMainTestStore) DoneInboxItems(_ context.Context, _ db.InboxDoneQuery) ([]db.InboxRow, error) {
	s.doneMu.RLock()
	defer s.doneMu.RUnlock()
	out := make([]db.InboxRow, 0, len(s.doneRows))
	for _, r := range s.doneRows {
		out = append(out, r)
	}
	return out, nil
}

func (s *handoffMainTestStore) DoneInboxItemsByID(_ context.Context, ids []string) ([][]byte, error) {
	s.doneMu.RLock()
	defer s.doneMu.RUnlock()
	var out [][]byte
	for _, id := range ids {
		if r, ok := s.doneRows[id]; ok {
			out = append(out, append([]byte(nil), r.Data...))
		}
	}
	return out, nil
}

type handoffMainDevices struct {
	assistant.Devices
	machines map[string][]proto.Session
}

func (d handoffMainDevices) Has(id string) bool         { _, ok := d.machines[id]; return ok }
func (d handoffMainDevices) Canonical(id string) string { return id }
func (d handoffMainDevices) CallNode(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (d handoffMainDevices) HeldMessages(string, i18n.Lang) map[string][]proto.UndeliveredMessage {
	return nil
}
func (d handoffMainDevices) List() []devices.Summary {
	out := make([]devices.Summary, 0, len(d.machines))
	for id := range d.machines {
		out = append(out, devices.Summary{ID: id, Name: id, Home: "/home/user", DataDir: "/data", Online: true, Reachable: true})
	}
	return out
}
func (d handoffMainDevices) ConnectedNodeIDs() []string {
	out := make([]string, 0, len(d.machines))
	for id := range d.machines {
		out = append(out, id)
	}
	return out
}
func (d handoffMainDevices) Summary(id string) (devices.Summary, bool) {
	_, ok := d.machines[id]
	return devices.Summary{ID: id, Name: id, Home: "/home/user", DataDir: "/data", Online: true, Reachable: true}, ok
}
func (d handoffMainDevices) Shown(id string) (devices.Shown, bool) {
	_, ok := d.machines[id]
	return devices.Shown{Listed: ok}, ok
}
func (d handoffMainDevices) Session(machine, session string) (proto.Session, bool) {
	for _, s := range d.machines[machine] {
		if s.SessionID == session {
			return s, true
		}
	}
	return proto.Session{}, false
}
func (d handoffMainDevices) Sessions(machine string) ([]proto.Session, bool) {
	list, ok := d.machines[machine]
	return append([]proto.Session(nil), list...), ok
}
func (d handoffMainDevices) AppendSessions(dst []proto.Session, machine string) ([]proto.Session, bool) {
	list, ok := d.Sessions(machine)
	return append(dst, list...), ok
}
func (d handoffMainDevices) SessionsWhere(machine string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	list, ok := d.Sessions(machine)
	if !ok {
		return nil, false
	}
	var out []proto.Session
	for i := range list {
		if keep(&list[i]) {
			out = append(out, list[i])
		}
	}
	return out, true
}

func mustMarshalRaw(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func httpGetJSON[T any](t *testing.T, svc http.Handler, path string) T {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set(assistant.RoleHeader, "full")
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d: %s", path, rec.Code, rec.Body.String())
	}
	var out T
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode GET %s: %v\nbody=%s", path, err, rec.Body.String())
	}
	return out
}

func TestInboxHandoffMainTargetTitleWritePathAcrossLocales(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)

	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		t.Run("locale="+string(lang), func(t *testing.T) {
			sessions := []proto.Session{
				{MachineID: "server", SessionID: "proc-1", Cwd: "/data/assistant", Assistant: true, Origin: conversationhistory.OriginInbox, Status: proto.StatusWorking},
				{MachineID: "server", SessionID: "m1-seg-active", Cwd: "/data/assistant", Assistant: true, Title: "stale physical auto title", Status: proto.StatusIdle},
				{MachineID: "server", SessionID: "lead-1", Cwd: "/data/assistant", Assistant: true, Title: "Leader session fallback", Status: proto.StatusIdle},
				{MachineID: "server", SessionID: "lead-2", Cwd: "/data/assistant", Assistant: true, Title: "Login fix chat", Status: proto.StatusIdle},
			}
			hub := &handoffMainTestHub{
				locale:   string(lang),
				sessions: map[string][]proto.Session{"server": sessions},
			}
			item := record.InboxItem{
				ID:        "mail:acc1:write-test",
				Source:    "mail",
				Kind:      record.KindMail,
				Title:     "Customer release question",
				Tier:      record.TierAction,
				Last:      "uid1",
				StartedAt: now.Add(-10 * time.Minute),
				UpdatedAt: now.Add(-5 * time.Minute),
				Handling:  &assistant.InboxHandling{Owner: record.HandlingOwner, State: record.HandlingLooking, MachineID: "server", SessionID: "proc-1"},
				Agent:     &record.InboxAgent{State: record.AgentRunning, MachineID: "server", SessionID: "proc-1", ProcessingTurn: "turn-1"},
			}
			st := &handoffMainTestStore{
				failingReconcileStore: &failingReconcileStore{
					items: map[string][]byte{item.ID: mustMarshalRaw(t, item)},
					settings: map[string][]byte{
						"assistant": mustMarshalRaw(t, map[string]any{
							"machine_id": "server",
							"main":       "m1",
							"leaders":    []string{"lead-1", "lead-2"},
						}),
						"assistant.directions": mustMarshalRaw(t, map[string]any{
							"lead-1": map[string]any{"machine_id": "server", "name": "Release Ops", "by": "user", "at": now},
						}),
						"assistant.titles": mustMarshalRaw(t, map[string]any{
							"m1": map[string]any{"machine_id": "server", "title": "stale shown title", "by": "auto", "started": now},
						}),
						"assistant.origins": mustMarshalRaw(t, map[string]any{
							"proc-1": map[string]any{"machine_id": "server", "origin": conversationhistory.OriginInbox, "ref": item.ID, "at": now},
						}),
					},
				},
				logical: []db.LogicalConversation{
					{
						MachineID: "server",
						SessionID: "m1",
						Epoch:     2,
						Segments: []logwire.Segment{
							{ID: "seg1", Ordinal: 1, MachineID: "server", SessionID: "m1-seg-retired", State: "retired"},
							{ID: "seg2", Ordinal: 2, MachineID: "server", SessionID: "m1-seg-active", State: "active"},
						},
					},
				},
			}
			svc := assistant.New(assistant.Options{
				Hub:     hub,
				Devices: handoffMainDevices{machines: map[string][]proto.Session{"server": sessions}},
				Store:   func() assistant.Store { return st },
				Modules: []modapi.Module{},
			})

			callSuggest := func(session, note string) {
				t.Helper()
				args := mustMarshalRaw(t, map[string]any{
					"processing_turn": "turn-1",
					"kind":            assistant.SuggestHandoff,
					"machine":         "server",
					"session":         session,
					"text":            "Please take over",
					"note":            note,
					"recap":           "Customer requested update",
				})
				raw := mustMarshalRaw(t, map[string]any{
					"session_id": "proc-1",
					"name":       "inbox_suggest",
					"args":       json.RawMessage(args),
					"assistant":  true,
				})
				out, handled, err := svc.NodeRequest(t.Context(), "server", "mcp.call", raw)
				if err != nil || !handled {
					t.Fatalf("inbox_suggest(%s): handled=%v err=%v", session, handled, err)
				}
				res, ok := out.(proto.ToolResult)
				if !ok || res.IsError {
					t.Fatalf("inbox_suggest(%s) tool error: %+v", session, out)
				}
			}

			wantMain := i18n.T(lang, "assistant-conversations.main_chat")
			callSuggest("m1", "Route to main")

			detail := httpGetJSON[record.InboxItem](t, svc, "/api/v1/inbox/"+item.ID)
			if detail.Suggestion == nil || detail.Suggestion.Kind != assistant.SuggestHandoff ||
				detail.Suggestion.SessionID != "m1" || detail.Suggestion.TargetTitle != wantMain {
				t.Fatalf("detail suggestion = %+v, want target_title %q", detail.Suggestion, wantMain)
			}
			if strings.Contains(detail.Suggestion.TargetTitle, "stale") {
				t.Fatalf("main target_title leaked stale title: %q", detail.Suggestion.TargetTitle)
			}
			list := httpGetJSON[struct{ Items []record.InboxItem }](t, svc, "/api/v1/inbox?sources=all")
			if len(list.Items) != 1 || list.Items[0].Suggestion == nil || list.Items[0].Suggestion.TargetTitle != wantMain {
				t.Fatalf("list suggestion = %+v, want %q", list.Items, wantMain)
			}

			// Non-main leader keeps its direction title.
			callSuggest("lead-1", "Route to leader")
			leaderDetail := httpGetJSON[record.InboxItem](t, svc, "/api/v1/inbox/"+item.ID)
			if leaderDetail.Suggestion == nil || leaderDetail.Suggestion.TargetTitle != "Release Ops" {
				t.Fatalf("leader suggestion = %+v, want Release Ops", leaderDetail.Suggestion)
			}

			// Non-main conversation without a direction name keeps its live session title.
			callSuggest("lead-2", "Route to second leader")
			lead2Detail := httpGetJSON[record.InboxItem](t, svc, "/api/v1/inbox/"+item.ID)
			if lead2Detail.Suggestion == nil || lead2Detail.Suggestion.TargetTitle != "Login fix chat" {
				t.Fatalf("second leader suggestion = %+v, want Login fix chat", lead2Detail.Suggestion)
			}
		})
	}
}

func TestInboxPersistedMainHandoffSuggestionSelfHealsAcrossRoutesAndLocaleChanges(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	oldDone := now.Add(-15 * 24 * time.Hour)

	makeItem := func(id, kind, machine, session, targetTitle string, doneAt *time.Time) record.InboxItem {
		return record.InboxItem{
			ID:        id,
			Source:    "mail",
			Kind:      record.KindMail,
			Title:     "Item " + id,
			Tier:      record.TierAction,
			Last:      "u1",
			StartedAt: now.Add(-2 * time.Hour),
			UpdatedAt: now.Add(-time.Hour),
			DoneAt:    doneAt,
			Suggestion: &record.InboxSuggestion{
				Version:     1,
				Kind:        kind,
				MachineID:   machine,
				SessionID:   session,
				TargetTitle: targetTitle,
				Text:        "Please review",
				At:          now.Add(-time.Hour),
			},
		}
	}

	openItems := []record.InboxItem{
		makeItem("item-main", assistant.SuggestHandoff, "server", "m1", "stale physical auto title", nil),
		makeItem("item-rotated-seg", assistant.SuggestHandoff, "server", "m1-seg-retired", "stale retired segment title", nil),
		makeItem("item-former-main", assistant.SuggestHandoff, "server", "m0-former", "stale former main title", nil),
		makeItem("item-promoted-leader", assistant.SuggestHandoff, "server", "m0-promoted", "Promoted Ops", nil),
		makeItem("item-later-main", assistant.SuggestHandoff, "server", "m2", "stale later main title", nil),
		makeItem("item-leader", assistant.SuggestHandoff, "server", "lead-1", "Release Ops", nil),
		makeItem("item-other-machine", assistant.SuggestHandoff, "other-box", "m1", "Other box main", nil),
		makeItem("item-agent", assistant.SuggestAgent, "server", "m1", "Existing agent", nil),
	}
	doneItem := makeItem("item-done-history", assistant.SuggestHandoff, "server", "m1", "stale done history title", &oldDone)

	rawItems := map[string][]byte{}
	for _, it := range openItems {
		rawItems[it.ID] = mustMarshalRaw(t, it)
	}
	doneRaw := mustMarshalRaw(t, doneItem)

	hub := &handoffMainTestHub{locale: "en"}
	st := &handoffMainTestStore{
		failingReconcileStore: &failingReconcileStore{
			items: rawItems,
			settings: map[string][]byte{
				"assistant": mustMarshalRaw(t, map[string]any{
					"machine_id": "server",
					"main":       "m1",
					"leaders":    []string{"lead-1", "m0-promoted"},
					"former_main": []map[string]any{
						{"machine_id": "server", "session_id": "m0-former", "until": now.Add(-24 * time.Hour)},
						{"machine_id": "server", "session_id": "m0-promoted", "until": now.Add(-48 * time.Hour)},
					},
				}),
			},
		},
		logical: []db.LogicalConversation{
			{
				MachineID: "server",
				SessionID: "m1",
				Epoch:     2,
				Segments: []logwire.Segment{
					{ID: "seg1", Ordinal: 1, MachineID: "server", SessionID: "m1-seg-retired", State: "retired"},
					{ID: "seg2", Ordinal: 2, MachineID: "server", SessionID: "m1-seg-active", State: "active"},
				},
			},
		},
		doneRows: map[string]db.InboxRow{
			doneItem.ID: {ID: doneItem.ID, Data: doneRaw, UpdatedAt: doneItem.UpdatedAt, DoneAt: doneItem.DoneAt},
		},
	}

	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Devices: handoffMainDevices{machines: map[string][]proto.Session{"server": {}, "other-box": {}}},
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
	})

	checkAll := func(wantMain, wantLaterMain string) string {
		t.Helper()
		list := httpGetJSON[struct {
			Items []record.InboxItem `json:"items"`
		}](t, svc, "/api/v1/inbox?sources=all")
		byID := map[string]record.InboxItem{}
		for _, it := range list.Items {
			byID[it.ID] = it
		}
		wantTitles := map[string]string{
			"item-main":            wantMain,
			"item-rotated-seg":     wantMain,
			"item-former-main":     wantMain,
			"item-promoted-leader": "Promoted Ops",
			"item-later-main":      wantLaterMain,
			"item-leader":          "Release Ops",
			"item-other-machine":   "Other box main",
			"item-agent":           "Existing agent",
		}
		for id, want := range wantTitles {
			it, ok := byID[id]
			if !ok || it.Suggestion == nil || it.Suggestion.TargetTitle != want {
				t.Fatalf("list[%s] = %+v, want target_title %q", id, it.Suggestion, want)
			}
			det := httpGetJSON[record.InboxItem](t, svc, "/api/v1/inbox/"+id)
			if det.Suggestion == nil || det.Suggestion.TargetTitle != want {
				t.Fatalf("detail[%s] = %+v, want target_title %q", id, det.Suggestion, want)
			}
		}

		// History routes (done item only in DB, not in memory).
		doneDetail := httpGetJSON[record.InboxItem](t, svc, "/api/v1/inbox/"+doneItem.ID)
		if doneDetail.Suggestion == nil || doneDetail.Suggestion.TargetTitle != wantMain {
			t.Fatalf("done detail = %+v, want %q", doneDetail.Suggestion, wantMain)
		}
		donePage := httpGetJSON[struct {
			Items []record.InboxItem `json:"items"`
		}](t, svc, "/api/v1/inbox/done?sources=all")
		if len(donePage.Items) != 1 || donePage.Items[0].Suggestion == nil || donePage.Items[0].Suggestion.TargetTitle != wantMain {
			t.Fatalf("done page = %+v, want %q", donePage.Items, wantMain)
		}

		// Delta route matches and stays stable on repeat.
		delta := httpGetJSON[struct {
			Cursor string             `json:"cursor"`
			Delta  bool               `json:"delta"`
			Items  []record.InboxItem `json:"items"`
		}](t, svc, "/api/v1/inbox?sources=all&since=0")
		if delta.Cursor == "" || len(delta.Items) != len(wantTitles) {
			t.Fatalf("delta initial: cursor=%q items=%d", delta.Cursor, len(delta.Items))
		}
		for _, it := range delta.Items {
			if want := wantTitles[it.ID]; it.Suggestion == nil || it.Suggestion.TargetTitle != want {
				t.Fatalf("delta[%s] = %+v, want %q", it.ID, it.Suggestion, want)
			}
		}
		repeat := httpGetJSON[struct {
			Cursor string             `json:"cursor"`
			Delta  bool               `json:"delta"`
			Items  []record.InboxItem `json:"items"`
		}](t, svc, "/api/v1/inbox?sources=all&since="+delta.Cursor)
		if !repeat.Delta || len(repeat.Items) != 0 {
			t.Fatalf("repeat delta should be empty, got delta=%v items=%d", repeat.Delta, len(repeat.Items))
		}
		return delta.Cursor
	}

	cursorEn := checkAll(i18n.T(i18n.En, "assistant-conversations.main_chat"), "stale later main title")

	// Switching locale at runtime must heal in-memory cards, forget listMemo, and emit delta updates.
	hub.setLocale("ja")
	wantJa := i18n.T(i18n.Ja, "assistant-conversations.main_chat")
	deltaJa := httpGetJSON[struct {
		Delta bool               `json:"delta"`
		Items []record.InboxItem `json:"items"`
	}](t, svc, "/api/v1/inbox?sources=all&since="+cursorEn)
	if !deltaJa.Delta || len(deltaJa.Items) != 3 {
		t.Fatalf("locale switch delta: delta=%v items=%d (want 3 healed main items)", deltaJa.Delta, len(deltaJa.Items))
	}
	for _, it := range deltaJa.Items {
		if it.Suggestion == nil || it.Suggestion.TargetTitle != wantJa {
			t.Fatalf("locale switch delta item %s = %+v, want %q", it.ID, it.Suggestion, wantJa)
		}
	}
	checkAll(wantJa, "stale later main title")

	hub.setLocale("zh-Hans")
	wantZh := i18n.T(i18n.ZhHans, "assistant-conversations.main_chat")
	// InboxItemJSON (extension inbox.item) must heal immediately on locale switch without a prior HTTP /api/v1/inbox call.
	itemRaw, found := svc.InboxItemJSON(t.Context(), "item-main")
	if !found {
		t.Fatal("InboxItemJSON(item-main) returned not found")
	}
	var extItem record.InboxItem
	if err := json.Unmarshal(itemRaw, &extItem); err != nil {
		t.Fatalf("decode InboxItemJSON: %v", err)
	}
	if extItem.Suggestion == nil || extItem.Suggestion.TargetTitle != wantZh {
		t.Fatalf("InboxItemJSON(item-main) = %+v, want %q", extItem.Suggestion, wantZh)
	}
	cursorZh := checkAll(wantZh, "stale later main title")

	// Updating Settings.Main at runtime heals newly matched main items via settingsChanged -> syncInboxMainHandoff
	// and emits a ?since= delta immediately.
	st.failingReconcileStore.mu.Lock()
	st.failingReconcileStore.settings["assistant"] = mustMarshalRaw(t, map[string]any{
		"machine_id": "server",
		"main":       "m2",
		"leaders":    []string{"lead-1", "m0-promoted"},
		"former_main": []map[string]any{
			{"machine_id": "server", "session_id": "m1", "until": now},
			{"machine_id": "server", "session_id": "m0-former", "until": now.Add(-24 * time.Hour)},
			{"machine_id": "server", "session_id": "m0-promoted", "until": now.Add(-48 * time.Hour)},
		},
	})
	st.failingReconcileStore.mu.Unlock()
	putRec := httptest.NewRecorder()
	putReq := httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(`{"machine_id":"server","main":"m2"}`))
	putReq.Header.Set(assistant.RoleHeader, "full")
	svc.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/assistant = %d: %s", putRec.Code, putRec.Body.String())
	}
	deltaMain := httpGetJSON[struct {
		Delta bool               `json:"delta"`
		Items []record.InboxItem `json:"items"`
	}](t, svc, "/api/v1/inbox?sources=all&since="+cursorZh)
	if !deltaMain.Delta || len(deltaMain.Items) != 1 || deltaMain.Items[0].ID != "item-later-main" ||
		deltaMain.Items[0].Suggestion == nil || deltaMain.Items[0].Suggestion.TargetTitle != wantZh {
		t.Fatalf("Settings.Main delta = %+v, want 1 healed item-later-main (%q)", deltaMain, wantZh)
	}
	checkAll(wantZh, wantZh)

	// Transient ReadLogicalIndex errors must preserve cached main logical segments across locale switches.
	st.setLogicalErr(errors.New("transient db error"))
	hub.setLocale("en")
	wantEn := i18n.T(i18n.En, "assistant-conversations.main_chat")
	segDet := httpGetJSON[record.InboxItem](t, svc, "/api/v1/inbox/item-rotated-seg")
	if segDet.Suggestion == nil || segDet.Suggestion.TargetTitle != wantEn {
		t.Fatalf("retired segment lost healing during transient logical read error: %+v, want %q", segDet.Suggestion, wantEn)
	}
	st.setLogicalErr(nil)

	// Reopening a DB-only done item (restoreInbox) after a locale change heals it to the fresh locale
	// directly in the reopen response (without relying on a follow-up GET /api/v1/inbox call).
	hub.setLocale("ja")
	reopenRec := httptest.NewRecorder()
	reopenReq := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/"+doneItem.ID+"/done", strings.NewReader(`{"done":false}`))
	reopenReq.Header.Set(assistant.RoleHeader, "full")
	svc.ServeHTTP(reopenRec, reopenReq)
	if reopenRec.Code != http.StatusOK {
		t.Fatalf("POST done(false) = %d: %s", reopenRec.Code, reopenRec.Body.String())
	}
	var reopened record.InboxItem
	if err := json.Unmarshal(reopenRec.Body.Bytes(), &reopened); err != nil {
		t.Fatalf("decode reopen response: %v\nbody=%s", err, reopenRec.Body.String())
	}
	if reopened.Suggestion == nil || reopened.Suggestion.TargetTitle != wantJa {
		t.Fatalf("reopened DB-only done item = %+v, want %q", reopened.Suggestion, wantJa)
	}
}
