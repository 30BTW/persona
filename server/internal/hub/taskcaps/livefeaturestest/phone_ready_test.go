package livefeaturestest

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/eventbus"
	"github.com/nwverse/persona/server/internal/extwire"
)

const tabletToken = "jd_live_features_tablet"

func TestPhoneToolsReadyOnManagerBus(t *testing.T) {
	url := startHub(t)
	page := dial(t, url, ownerToken, "features_changed")
	events := make(chan extwire.Emit, 8)
	m := connectWithEvents(t, url, func(name string, data json.RawMessage) {
		var e extwire.Emit
		if name == extwire.EventEmit && json.Unmarshal(data, &e) == nil && e.Event == "phone.tools.ready" {
			events <- e
		}
	})
	m.notify(t, extwire.EventReport, extwire.Report{PhoneToolsReady: true, Features: []string{"test-marker"}})
	eventually(t, "manager report", func() bool {
		for _, feature := range page.told() {
			if feature == "test-marker" {
				return true
			}
		}
		return false
	})

	// Both the credential kind and the platform are shared with phones.
	// Only the authenticated credential and the socket's OS identify this tablet.
	tablet := dial(t, url, tabletToken, "")
	send := func(message string) {
		t.Helper()
		if err := tablet.conn.Write(t.Context(), websocket.MessageText, []byte(message)); err != nil {
			t.Fatal(err)
		}
	}
	send(`{"type":"client_hello","platform":"ios","os":{"name":"iPadOS"},"client_protocol":2}`)
	send(`{"type":"register_phone","simulator":true,"tools":[{"name":"phone_example"}]}`)
	send(`{"type":"register_phone","simulator":false,"tools":[{"name":"phone_runtime_cli"}]}`)
	send(`{"type":"register_phone","simulator":false,"tools":[]}`)
	send(`{"type":"register_phone","device_id":"push-example","device_name":"iPhone","simulator":false,"tools":[{"name":"phone_example"}]}`)
	select {
	case e := <-events:
		var got map[string]string
		if err := json.Unmarshal(e.Params, &got); err != nil {
			t.Fatal(err)
		}
		if len(got) != 4 || got["device_id"] != "dev_tablet" || got["device_type"] != "ipad" || len(got["event_id"]) != 32 {
			t.Fatalf("unexpected readiness payload: %v", got)
		}
		if _, err := time.Parse(time.RFC3339Nano, got["ready_at"]); err != nil {
			t.Fatal(err)
		}
		checkPhoneSubscribers(t, e, got["event_id"])
	case <-time.After(limit):
		t.Fatal("no phone readiness event while another client was already online")
	}
}

// Feed the actual manager envelope through the public registry and the durable
// bus. These run only in the fixture, outside the hub process's dependency graph.
func checkPhoneSubscribers(t *testing.T, event extwire.Emit, eventID string) {
	t.Helper()
	raw := []byte(`{
		"manifest_version":1,"id":"example","name":"Example","version":"1.0.0",
		"engines":{"extension_protocol":1},
		"runtime":{"command":{"linux-amd64":"bin/example"}},
		"activation_events":["on_startup"],
		"permissions":{"hub":["device.relay:phone_tools_ready"]},
		"contributes":{"events":[{"id":"phones","subscribe":["phone.tools.ready"]}]}
	}`)
	if err := wire.ValidateJSON("Manifest", raw); err != nil {
		t.Fatal(err)
	}
	m, err := extension.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	reg := extension.NewRegistry(t.TempDir(), nil, nil, 1)
	for _, tc := range []struct {
		id    string
		grant extension.Permissions
	}{
		{"example", m.Permissions},
		{"other", extension.Permissions{Hub: []string{"device.relay:other"}}},
		{"legacy", extension.Permissions{HubAPI: true}},
		{"missing", extension.Permissions{}},
	} {
		candidate := *m
		candidate.ID, candidate.Permissions = tc.id, tc.grant
		if err := reg.AddBuiltin(&candidate, t.TempDir(), true); err != nil {
			t.Fatal(err)
		}
	}
	scopes := eventbus.HostTopicScopes(event.Event)
	if got := reg.EventSubscribers(event.Event, scopes); !slices.Equal(got, []string{"example"}) {
		t.Fatalf("authorized subscribers = %v", got)
	}

	var payload map[string]any
	if err := json.Unmarshal(event.Params, &payload); err != nil {
		t.Fatal(err)
	}
	delivered := make(chan string, 1)
	bus := eventbus.New(eventbus.NewMemoryStore())
	defer bus.Close()
	sub := eventbus.NewSubscriber("example/phones", m.ID, m.Topics(), func(_ context.Context, method string, params map[string]any) error {
		if method != "event.phone.tools.ready" {
			t.Errorf("unexpected method %q", method)
		}
		id, _ := params["event_id"].(string)
		delivered <- id
		return nil
	}).WithDurable()
	if err := bus.Subscribe(t.Context(), sub); err != nil {
		t.Fatal(err)
	}
	bus.Publish(event.Event, payload)
	select {
	case id := <-delivered:
		if id != eventID {
			t.Fatalf("event ID changed from %q to %q", eventID, id)
		}
	case <-time.After(limit):
		t.Fatal("missing durable notification")
	}
}
