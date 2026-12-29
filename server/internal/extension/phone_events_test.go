package extension

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestPhoneToolsReadyNeedsSubscriptionAndExactGrant(t *testing.T) {
	const topic = "phone.tools.ready"
	grant := Permissions{Hub: []string{"device.relay:phone_tools_ready"}}
	r := NewRegistry(t.TempDir(), nil, nil, 1)
	for _, tc := range []struct {
		id      string
		granted Permissions
	}{
		{"allowed", grant},
		{"missing", Permissions{}},
		{"legacy", Permissions{HubAPI: true}},
		{"other", Permissions{Hub: []string{"device.relay:other"}}},
		{"disabled", grant},
		{"unsubscribed", grant},
	} {
		m := &Manifest{ID: tc.id, Version: "1.0.0", Permissions: grant}
		if tc.id != "unsubscribed" {
			m.Contributes = map[string]json.RawMessage{"events": json.RawMessage(`[{"id":"phones","subscribe":["phone.tools.ready"]}]`)}
		}
		if err := r.AddBuiltin(m, t.TempDir(), true); err != nil {
			t.Fatal(err)
		}
		r.mu.Lock()
		r.extensions[tc.id].Record.Granted = tc.granted
		r.extensions[tc.id].Record.Enabled = tc.id != "disabled"
		r.mu.Unlock()
	}
	if got := r.EventSubscribers(topic, EventScopes[topic]); !slices.Equal(got, []string{"allowed"}) {
		t.Fatalf("subscribers = %v", got)
	}
}

func TestPhoneToolsReadyConsent(t *testing.T) {
	manifest := func(topic string) *Manifest {
		t.Helper()
		raw := with(t, func(m map[string]any) {
			m["activation_events"] = []any{"on_startup"}
			m["permissions"] = map[string]any{"hub": []any{"device.relay:phone_tools_ready", "kb.read"}}
			m["contributes"] = map[string]any{"events": []any{map[string]any{"id": "updates", "subscribe": []any{topic}}}}
		})
		if err := wire.ValidateJSON("Manifest", raw); err != nil {
			t.Fatal(err)
		}
		m, err := Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	before, after := manifest("kb.changed"), manifest("phone.tools.ready")
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		text := permissionText(lang, "event_phone_tools_ready")
		added, err := json.Marshal(AddedIn(lang, before, after))
		if err != nil || text == "" || strings.Contains(text, "extension-permissions.") || !strings.Contains(string(added), text) {
			t.Fatalf("%s: missing consent for new subscription: %s (%v)", lang, added, err)
		}
	}
}
