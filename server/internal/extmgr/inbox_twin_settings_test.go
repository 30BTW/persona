package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
)

const inboxTwinPath = "/api/v1/settings/inbox-twin"

func TestInboxTwinSettingsHTTP(t *testing.T) {
	ctx := t.Context()
	h := newTestManager(t)
	h.store = newMemStore()
	h.cfg.Inbox.Agent.Enabled = true
	h.cfg.Inbox.Agent.Concurrency = 3
	var notifications []bool
	h.opts.Assistant = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method != assistantwire.MethodInboxTwinChanged {
			t.Fatalf("unexpected method %q", method)
		}
		var change assistantwire.InboxTwinChanged
		if err := json.Unmarshal(raw, &change); err != nil {
			t.Fatal(err)
		}
		cfg, err := h.inboxConfigView(ctx)
		if err != nil || cfg.Agent.Enabled != change.Enabled {
			t.Fatalf("notification before commit: config %v, change %v, error %v", cfg.Agent.Enabled, change.Enabled, err)
		}
		notifications = append(notifications, change.Enabled)
		return json.RawMessage(`{}`), nil
	}
	mux := h.routes()
	check := func(method, body string, enabled bool, source string, writable bool) {
		t.Helper()
		code, out := call(t, mux, method, inboxTwinPath, h.cfg.Token, body)
		if code != http.StatusOK || out["enabled"] != enabled || out["source"] != source ||
			out["writable"] != writable || out["restart_required"] != false {
			t.Fatalf("%s %s: %d %v", method, body, code, out)
		}
		cfg, err := h.inboxConfigView(ctx)
		if err != nil || cfg.Agent.Enabled != enabled || cfg.Agent.Concurrency != 3 || !h.cfg.Inbox.Agent.Enabled {
			t.Fatalf("live config: %+v, file config: %+v, error: %v", cfg.Agent, h.cfg.Inbox.Agent, err)
		}
		if !strings.Contains(h.twinState(ctx), map[bool]string{true: "the AI twin is on", false: "the AI twin is off"}[enabled]) {
			t.Fatalf("wrong twin description: %s", h.twinState(ctx))
		}
		if (h.withTwinOff(ctx, "rule") == "rule") != enabled {
			t.Fatalf("wrong twin note for enabled=%v: %s", enabled, h.withTwinOff(ctx, "rule"))
		}
	}
	check(http.MethodGet, "", true, "config", true)
	check(http.MethodPut, `{"enabled":false}`, false, "database", true)
	check(http.MethodGet, "", false, "database", true)
	check(http.MethodPut, `{"enabled":true}`, true, "database", true)
	if len(notifications) != 2 || notifications[0] || !notifications[1] {
		t.Fatalf("switch notifications: %v", notifications)
	}
	for _, body := range []string{"", "null", "true", "{}", `{"enabled":null}`, `{"enabled":"false"}`,
		`{"enabled":1}`, `{"enabled":false,"extra":true}`, `{"enabled":false}{}`} {
		code, out := call(t, mux, http.MethodPut, inboxTwinPath, h.cfg.Token, body)
		if code != http.StatusBadRequest {
			t.Errorf("accepted invalid value %q: %d %v", body, code, out)
		}
	}
	if code, _ := call(t, mux, http.MethodPut, inboxTwinPath, h.cfg.Token, `{"enabled":false}`+strings.Repeat(" ", 1024)); code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized body returned %d", code)
	}
	if len(notifications) != 2 {
		t.Fatalf("invalid request changed the switch: %v", notifications)
	}
	check(http.MethodGet, "", true, "database", true)
	h.store = nil
	check(http.MethodGet, "", true, "config", false)
	code, out := call(t, mux, http.MethodPut, inboxTwinPath, h.cfg.Token, `{"enabled":false}`)
	if code != http.StatusServiceUnavailable || out["code"] != "inbox_twin_read_only" {
		t.Fatalf("PUT without database: %d %v", code, out)
	}
}

type inboxTwinFailStore struct{ Store }

func (inboxTwinFailStore) PutSetting(context.Context, string, any) error {
	return errors.New("fixture write failure")
}

func TestInboxTwinSettingsStoreFailure(t *testing.T) {
	h := newTestManager(t)
	h.store = inboxTwinFailStore{newMemStore()}
	h.opts.Assistant = func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
		t.Fatal("the assistant was notified about an uncommitted change")
		return nil, nil
	}
	mux := h.routes()
	code, out := call(t, mux, http.MethodPut, inboxTwinPath, h.cfg.Token, `{"enabled":true}`)
	if code != http.StatusServiceUnavailable || out["code"] != "inbox_twin_unavailable" {
		t.Fatalf("PUT on write failure: %d %v", code, out)
	}
	h.store = newMemStore()
	if err := h.store.PutSetting(t.Context(), inboxTwinKey, "invalid"); err != nil {
		t.Fatal(err)
	}
	code, out = call(t, mux, http.MethodGet, inboxTwinPath, h.cfg.Token, "")
	if code != http.StatusServiceUnavailable || out["code"] != "inbox_twin_unavailable" {
		t.Fatalf("GET on invalid stored state: %d %v", code, out)
	}
	if _, err := h.inboxConfigView(t.Context()); err == nil {
		t.Fatal("a corrupt setting looked like a successful configuration read")
	}
}

func TestInboxTwinSettingsPostgresPersistsAcrossReload(t *testing.T) {
	database, _ := tokenRecordOn(t)
	ctx := t.Context()
	t.Cleanup(func() {
		var old json.RawMessage
		if _, err := database.TakeSetting(context.Background(), inboxTwinKey, &old); err != nil {
			t.Error(err)
		}
	})
	h := newTestManager(t)
	h.store = database
	if got, err := h.inboxTwin(ctx); err != nil || got.Enabled || got.Source != "config" {
		t.Fatalf("unset switch: %+v, %v", got, err)
	}
	mux := h.routes()
	if code, out := call(t, mux, http.MethodPut, inboxTwinPath, h.cfg.Token, `{"enabled":true}`); code != http.StatusOK {
		t.Fatalf("PUT: %d %v", code, out)
	}

	reopened, err := db.Open(ctx, os.Getenv(dbtest.Env), db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	reloaded := newTestManager(t)
	reloaded.store = reopened
	cfg, err := reloaded.inboxConfigView(ctx)
	if err != nil || !cfg.Agent.Enabled || reloaded.cfg.Inbox.Agent.Enabled {
		t.Fatalf("stored override after reload: %+v, %v", cfg.Agent, err)
	}
	if got, err := reloaded.personaSettings(ctx, "", "", json.RawMessage(`{"action":"get","key":"inbox.agent.enabled"}`)); err != nil || got != "true" {
		t.Fatalf("persona_settings get: %s, %v", got, err)
	}
}

func TestInboxTwinToolRequiresApproval(t *testing.T) {
	h := newTestManager(t)
	h.store = newMemStore()
	approved, cards := false, 0
	hubOf(h).answer = func(ix proto.Interaction) proto.Resolution {
		if ix.ToolName != "persona_settings" || ix.Kind != proto.IxPermission {
			t.Fatalf("wrong card: %+v", ix)
		}
		cards++
		return proto.Resolution{Allow: &approved}
	}
	args := json.RawMessage(`{"action":"set","key":"inbox.agent.enabled","value":true}`)
	for _, allow := range []bool{false, true} {
		approved = allow
		if _, err := h.personaSettings(t.Context(), "example", "example", args); err != nil {
			t.Fatal(err)
		}
		if state, err := h.inboxTwin(t.Context()); err != nil || state.Enabled != allow {
			t.Fatalf("after approval=%v: %+v %v", allow, state, err)
		}
	}
	if cards != 2 {
		t.Fatalf("approval cards: %d, want 2", cards)
	}
}
