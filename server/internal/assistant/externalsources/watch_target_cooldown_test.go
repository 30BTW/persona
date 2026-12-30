package externalsources

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestWatchSourceCreateWithTargetSessionAlwaysAsksTheOwnerAndDefaultsMachine(t *testing.T) {
	store := newWatchFakeStore()
	h := newWatchHost(t, store)
	h.ownerTexts = []string{"Watch Alice on Lark and send to session sess-42 every 3 minutes"}
	h.fleetOK = true

	args := `{"action":"create","title":"Alice relay","external_ref":{"provider":"lark","container":{"kind":"chat","id":"oc_alice"}},"senders":["alice"],"on_match":"wake","target_session_id":"sess-42","cooldown_seconds":180,"instruction":"Summarize and draft next step","user_requested":true}`
	res := runWatchTool(t, h, args)
	if res.IsError {
		t.Fatalf("create failed: %+v", res)
	}
	if len(store.created) != 0 || h.ownerAsked != 0 || len(h.fleetAudits) != 0 {
		t.Fatalf("explicit target watch skipped owner card: created=%d ownerAsked=%d fleetAudits=%v", len(store.created), h.ownerAsked, h.fleetAudits)
	}
	if len(h.cards) != 1 {
		t.Fatalf("cards=%d, want 1", len(h.cards))
	}
	card := h.cards[0]
	for _, want := range []string{
		"Cooldown: trigger at most once every 180s.",
		"Target session: sess-42 on server.",
	} {
		if !strings.Contains(card.Summary, want) {
			t.Errorf("card summary lacks %q:\n%s", want, card.Summary)
		}
	}
	var shown struct {
		Action string               `json:"action"`
		Watch  w.ExternalWatchInput `json:"watch"`
	}
	if err := json.Unmarshal(card.ToolInput, &shown); err != nil {
		t.Fatalf("unmarshal card input: %v", err)
	}
	if shown.Watch.TargetMachineID != "server" || shown.Watch.TargetSessionID != "sess-42" || shown.Watch.CooldownSeconds != 180 {
		t.Fatalf("card watch payload = %+v", shown.Watch)
	}
}

func TestWatchSourceRejectsTargetSessionFromNonOwnerAndOnWrongActions(t *testing.T) {
	store := newWatchFakeStore()
	h := newWatchHost(t, store)
	c := New(h)

	nonOwnerCtx := requestrole.WithNotOwner(t.Context(), true)
	res := c.RunWatchTool(nonOwnerCtx, w.ToolCall{MachineID: "server", SessionID: "guest-1"},
		json.RawMessage(`{"action":"create","external_ref":{"provider":"lark"},"on_match":"wake","target_session_id":"sess-42"}`))
	if !res.IsError {
		t.Fatalf("expected error for non-owner target_session_id, got %+v", res)
	}

	for _, args := range []string{
		`{"action":"list","cooldown_seconds":60}`,
		`{"action":"list","target_session_id":"sess-42"}`,
		`{"action":"pause","watch_id":"w1","cooldown_seconds":60}`,
		`{"action":"resume","watch_id":"w1","target_session_id":"sess-42"}`,
		`{"action":"delete","watch_id":"w1","target_machine_id":"box-1"}`,
	} {
		if res := runWatchTool(t, h, args); !res.IsError {
			t.Errorf("expected error for %s, got %+v", args, res)
		}
	}
}

func TestWatchSourceResumeWithTargetSessionAlwaysAsksTheOwnerAndViewHidesIDs(t *testing.T) {
	store := newWatchFakeStore()
	watch := w.ExternalWatch{
		ID: "watch_target_1",
		ExternalWatchInput: w.ExternalWatchInput{
			Title:           "Alice relay",
			ExternalRef:     w.ExternalRef{Provider: "lark", Container: w.ExternalRefNode{Kind: "chat", ID: "oc_alice"}},
			OnMatch:         w.ExternalWatchActionWake,
			TargetMachineID: "box-1",
			TargetSessionID: "sess-secret-99",
			CooldownSeconds: 180,
		},
		Status: w.ExternalWatchPaused,
	}
	store.watches[watch.ID] = watch
	h := newWatchHost(t, store)
	h.ownerTexts = []string{"Resume Alice relay watch"}
	h.fleetOK = true

	res := runWatchTool(t, h, `{"action":"resume","watch_id":"watch_target_1","user_requested":true}`)
	if res.IsError {
		t.Fatalf("resume failed: %+v", res)
	}
	if len(store.resumed) != 0 || h.ownerAsked != 0 || len(h.fleetAudits) != 0 || len(h.cards) != 1 {
		t.Fatalf("resume with target_session_id skipped owner card: resumed=%v cards=%d", store.resumed, len(h.cards))
	}

	c := New(h)
	rw := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, w.ExternalWatchesPath, nil)
	(externalWatchRoutes{service: c}).list(rw, req, store)
	if rw.Code != http.StatusOK {
		t.Fatalf("list status = %d: %s", rw.Code, rw.Body.String())
	}
	if strings.Contains(rw.Body.String(), "sess-secret-99") {
		t.Fatalf("watch view leaked opaque target_session_id: %s", rw.Body.String())
	}
	var resp w.ExternalWatchListResponse
	if err := json.Unmarshal(rw.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode view: %v", err)
	}
	if len(resp.Watches) != 1 || resp.Watches[0].CooldownSeconds != 180 || !resp.Watches[0].HasTargetSession {
		t.Fatalf("unexpected watch view: %+v", resp.Watches)
	}
	if card := h.cards[0]; card.Kind != proto.IxPermission {
		t.Fatalf("expected permission card, got %+v", card)
	}
}
