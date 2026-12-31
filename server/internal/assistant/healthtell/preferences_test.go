package healthtell

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type preferenceTransport struct {
	calls   int
	body    string
	started chan struct{}
	resume  chan struct{}
}

func (tr *preferenceTransport) ServeInternalHTTP(w http.ResponseWriter, r *http.Request, id, _ string, _ http.Header) error {
	if id != healthhost.ProviderID {
		return errors.New("wrong installation")
	}
	tr.calls++
	if tr.started != nil && tr.calls == 1 {
		close(tr.started)
		select {
		case <-tr.resume:
		case <-r.Context().Done():
			return r.Context().Err()
		}
	}
	_, err := w.Write([]byte(tr.body))
	return err
}

func syncChoice(t *testing.T, c *Component, body string) {
	t.Helper()
	ctx := assistantwire.WithExtensionCaller(t.Context(), healthhost.ProviderID)
	if _, handled, err := NewBridge(c, nil, nil).Request(ctx, assistantwire.HealthPreferencesSyncMethod, json.RawMessage(body)); err != nil || !handled {
		t.Fatalf("sync %s: handled=%v, err=%v", body, handled, err)
	}
}

func TestMainChatPreferenceCacheAndSync(t *testing.T) {
	c, h, st := newFake(t)
	ctx := t.Context()
	tr := &preferenceTransport{body: `{"initialized":true,"ongoing_main_chat":true,"revision":4}`}
	c.SetClaimHost(&reportClaimHost{fakeHost: h, transport: tr})
	if !c.mainChatEnabled(ctx) || !c.mainChatEnabled(ctx) || tr.calls != 1 {
		t.Fatalf("expected one cold read and a cache hit, calls=%d", tr.calls)
	}
	enableMainChat(t, c, st)
	syncChoice(t, c, `{"ongoing_main_chat":false,"revision":6}`)
	syncChoice(t, c, `{"ongoing_main_chat":true,"revision":5}`)
	syncChoice(t, c, `{"ongoing_main_chat":true,"revision":6}`)
	if c.mainChatEnabled(ctx) || tr.calls != 1 || c.LegacyOngoingChat(ctx) != proto.BoolTrue {
		t.Fatal("older or conflicting notification replaced a save, or sync changed the import source")
	}
	c.preferences.expires = time.Time{}
	tr.body = `{"initialized":true,"ongoing_main_chat":false,"revision":6}`
	if c.mainChatEnabled(ctx) || c.mainChatEnabled(ctx) || tr.calls != 2 {
		t.Fatal("same-revision read did not renew the cached choice")
	}
	c.preferences.expires = time.Time{}
	tr.body = `{"initialized":true,"ongoing_main_chat":true,"revision":7}`
	if !c.mainChatEnabled(ctx) || tr.calls != 3 {
		t.Fatal("expired snapshot did not recover a missed sync")
	}
}

func TestMainChatSyncOvertakesColdRead(t *testing.T) {
	c, h, _ := newFake(t)
	tr := &preferenceTransport{body: `{"initialized":true,"ongoing_main_chat":false,"revision":1}`, started: make(chan struct{}), resume: make(chan struct{})}
	c.SetClaimHost(&reportClaimHost{fakeHost: h, transport: tr})
	result := make(chan bool, 1)
	go func() { result <- c.mainChatEnabled(t.Context()) }()
	select {
	case <-tr.started:
	case <-time.After(3 * time.Second):
		t.Fatal("cold read did not start")
	}
	syncChoice(t, c, `{"ongoing_main_chat":true,"revision":2}`)
	if !c.mainChatEnabled(t.Context()) {
		t.Fatal("save not visible during read")
	}
	close(tr.resume)
	if !<-result || !c.mainChatEnabled(t.Context()) || tr.calls != 1 {
		t.Fatal("stale compat read displaced a newer save")
	}
}

func TestMainChatFallback(t *testing.T) {
	for _, tc := range []struct {
		name    string
		claimed bool
		body    string
	}{
		{"unclaimed", false, `{"initialized":true,"ongoing_main_chat":false,"revision":1}`},
		{"before import", true, `{"initialized":false,"ongoing_main_chat":false,"revision":0}`},
		{"restarting", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, h, st := newFake(t)
			tr := &preferenceTransport{body: tc.body}
			c.SetClaimHost(&executedClaimHost{reportClaimHost: &reportClaimHost{fakeHost: h, transport: tr}, claimed: tc.claimed})
			if c.mainChatEnabled(t.Context()) {
				t.Fatal("missing choice should default to off")
			}
			if err := st.PutSetting(t.Context(), settings.ProfileKey, map[string]string{"feature_channel": "beta"}); err != nil {
				t.Fatal(err)
			}
			if !c.mainChatEnabled(t.Context()) || (tr.calls > 0) != tc.claimed {
				t.Fatalf("expected current beta default, calls=%d", tr.calls)
			}
		})
	}
}

func TestMainChatTimeoutUsesLegacyChoice(t *testing.T) {
	c, h, st := newFake(t)
	enableMainChat(t, c, st)
	tr := &preferenceTransport{started: make(chan struct{})}
	c.SetClaimHost(&reportClaimHost{fakeHost: h, transport: tr})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	release, on := c.lockMainChat(ctx)
	defer release()
	if !on || ctx.Err() != nil || tr.calls != 1 {
		t.Fatalf("expected one timeout across both lock checks: %v calls=%d", ctx.Err(), tr.calls)
	}
	syncChoice(t, c, `{"ongoing_main_chat":false,"revision":1}`)
	if c.mainChatEnabled(ctx) || tr.calls != 1 {
		t.Fatal("a save during the retry delay must take effect immediately")
	}
}

func TestHealthPreferencesSyncAuthorityAndParams(t *testing.T) {
	c, _, _ := newFake(t)
	b := NewBridge(c, nil, nil)
	for _, tc := range []struct{ caller, body, code string }{
		{"other", `{"ongoing_main_chat":true,"revision":1}`, "permission_denied"},
		{"", `{}`, "permission_denied"},
		{healthhost.ProviderID, `{"revision":1}`, "invalid_params"},
		{healthhost.ProviderID, `{"ongoing_main_chat":null,"revision":1}`, "invalid_params"},
		{healthhost.ProviderID, `{"ongoing_main_chat":true,"revision":0}`, "invalid_params"},
		{healthhost.ProviderID, `{"ongoing_main_chat":true,"revision":-1}`, "invalid_params"},
		{healthhost.ProviderID, `{"ongoing_main_chat":true,"revision":1,"session_id":"x"}`, "invalid_params"},
		{healthhost.ProviderID, `{"ongoing_main_chat":true,"revision":1,"machine_id":"x"}`, "invalid_params"},
		{healthhost.ProviderID, `{"ongoing_main_chat":true,"revision":1,"space":"x"}`, "invalid_params"},
	} {
		ctx := assistantwire.WithExtensionCaller(t.Context(), tc.caller)
		_, handled, err := b.Request(ctx, assistantwire.HealthPreferencesSyncMethod, json.RawMessage(tc.body))
		var e *rpc.Error
		if !handled || !errors.As(err, &e) || e.Code != tc.code || c.mainChatEnabled(ctx) {
			t.Errorf("caller=%q body=%s handled=%v err=%v", tc.caller, tc.body, handled, err)
		}
	}
}

func TestLegacyChoiceOmittedOnReadFailure(t *testing.T) {
	c, _, st := newFake(t)
	st.FailSettings(errors.New("unavailable"))
	raw, err := json.Marshal(assistantwire.HealthStateResult{LegacyOngoingChat: c.LegacyOngoingChat(t.Context())})
	var fields map[string]json.RawMessage
	if err != nil || json.Unmarshal(raw, &fields) != nil || fields["legacy_ongoing_chat"] != nil {
		t.Fatalf("failed read must not seed a choice: %s, %v", raw, err)
	}
}
