package agentprefs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSessionHideLifecycleAndRoutes(t *testing.T) {
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	st := &platformtest.MemStore{}
	liveAgent := proto.Session{
		MachineID: "mac",
		SessionID: "sess-1",
		Status:    proto.StatusWorking,
		State:     proto.StateWorking,
		UpdatedAt: now,
	}
	liveAgent.SetAliases([]string{"alias-1"})
	liveAssistant := proto.Session{
		MachineID: "mac",
		SessionID: "main-chat",
		Assistant: true,
	}

	var changed []string
	h := &fakeHost{FakeBase: platformtest.NewBase(t), owner: &fakeOwner{}}
	h.SetStore(st)
	c := New(
		h,
		WithCanonicalMachine(func(m string) string { return m }),
		WithLiveSession(func(machine, sid string) (proto.Session, bool) {
			if machine != "mac" {
				return proto.Session{}, false
			}
			switch sid {
			case "sess-1", "alias-1":
				return liveAgent, true
			case "main-chat":
				return liveAssistant, true
			}
			return proto.Session{}, false
		}),
		WithHiddenChanged(func(machine string) { changed = append(changed, machine) }),
		WithClock(func() time.Time { return now }),
	)
	c.Routes()

	listFn := h.Route(assistantwire.RouteAgentHiddenList)
	hideFn := h.Route(assistantwire.RouteAgentHide)
	unhideFn := h.Route(assistantwire.RouteAgentUnhide)
	if listFn == nil || hideFn == nil || unhideFn == nil {
		t.Fatal("missing session visibility routes")
	}

	call := func(fn http.HandlerFunc, method, path, mid, sid, role, ext, body string) (int, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if mid != "" {
			req.SetPathValue("mid", mid)
		}
		if sid != "" {
			req.SetPathValue("sid", sid)
		}
		if role != "" {
			req.Header.Set(assistantwire.RoleHeader, role)
		}
		if ext != "" {
			req.Header.Set(assistantwire.ExtensionHeader, ext)
		}
		w := httptest.NewRecorder()
		fn(w, req)
		return w.Code, w.Body.String()
	}

	// Read-only and spoofed extension callers are rejected.
	if code, _ := call(hideFn, http.MethodPost, "/api/v1/sessions/mac/sess-1/hide", "mac", "sess-1", "read_only", "", `{}`); code != http.StatusForbidden {
		t.Fatalf("read_only hide = %d, want 403", code)
	}
	if code, _ := call(listFn, http.MethodGet, "/api/v1/sessions/hidden", "", "", "read_only", "", ""); code != http.StatusForbidden {
		t.Fatalf("read_only list = %d, want 403", code)
	}
	if code, _ := call(listFn, http.MethodGet, "/api/v1/sessions/hidden", "", "", "extension", "", ""); code != http.StatusForbidden {
		t.Fatalf("extension without id list = %d, want 403", code)
	}

	// Assistant conversations cannot be hidden through coding-agent session visibility.
	if code, _ := call(hideFn, http.MethodPost, "/api/v1/sessions/mac/main-chat/hide", "mac", "main-chat", "full", "", `{}`); code != http.StatusConflict {
		t.Fatalf("assistant hide = %d, want 409", code)
	}

	// Scoped extension hides a running coding-agent session without archiving it.
	code, body := call(hideFn, http.MethodPost, "/api/v1/sessions/mac/sess-1/hide", "mac", "sess-1", "extension", "filter-ext", `{"reason":"manual rule"}`)
	if code != http.StatusOK {
		t.Fatalf("extension hide = %d (%s), want 200", code, body)
	}
	var visResp assistantwire.SessionVisibilityResponse
	if err := json.Unmarshal([]byte(body), &visResp); err != nil {
		t.Fatalf("decode hide response: %v", err)
	}
	if !visResp.OK || !visResp.Hidden || visResp.Source != "extension:filter-ext" || visResp.Reason != "manual rule" {
		t.Fatalf("unexpected hide response: %+v", visResp)
	}
	if len(changed) != 1 || changed[0] != "mac" {
		t.Fatalf("changed = %v, want [mac]", changed)
	}

	// ApplyHiddenSessions stamps SessionHidden on both direct ID and alias, never on assistant rows.
	rows := []proto.Session{liveAgent, liveAssistant}
	aliasRow := proto.Session{MachineID: "mac", SessionID: "other-id"}
	aliasRow.SetAliases([]string{"sess-1"})
	rows = append(rows, aliasRow)
	c.ApplyHiddenSessions("mac", rows)
	if !rows[0].SessionHidden() || !rows[0].IsHidden() {
		t.Fatalf("live agent should be SessionHidden: %+v", rows[0])
	}
	if rows[1].SessionHidden() || rows[1].IsHidden() {
		t.Fatalf("assistant row must never be SessionHidden: %+v", rows[1])
	}
	if !rows[2].SessionHidden() {
		t.Fatalf("alias row should be SessionHidden")
	}

	// Reloading into a fresh Component preserves persisted hidden state.
	reloaded := New(h, WithCanonicalMachine(func(m string) string { return m }), WithClock(func() time.Time { return now }))
	reloaded.LoadHiddenSessions(context.Background())
	if !reloaded.IsSessionHidden("mac", "sess-1", nil) {
		t.Fatal("reloaded component lost persisted hidden session")
	}

	// List returns the hidden session.
	code, body = call(listFn, http.MethodGet, "/api/v1/sessions/hidden", "", "", "full", "", "")
	if code != http.StatusOK {
		t.Fatalf("list = %d (%s), want 200", code, body)
	}
	var listResp assistantwire.HiddenSessionsResponse
	if err := json.Unmarshal([]byte(body), &listResp); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(listResp.Sessions) != 1 || listResp.Sessions[0].SessionID != "sess-1" {
		t.Fatalf("unexpected list response: %+v", listResp)
	}

	// Owner unhides via alias; subsequent ApplyHiddenSession clears the flag.
	code, body = call(unhideFn, http.MethodPost, "/api/v1/sessions/mac/alias-1/unhide", "mac", "alias-1", "full", "", `{}`)
	if code != http.StatusOK {
		t.Fatalf("unhide = %d (%s), want 200", code, body)
	}
	c.ApplyHiddenSession("mac", &rows[0])
	if rows[0].SessionHidden() || rows[0].IsHidden() {
		t.Fatal("session should no longer be hidden after unhide")
	}
}
