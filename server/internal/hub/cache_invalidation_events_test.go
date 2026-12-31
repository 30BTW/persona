package hub

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCacheInvalidationEventsOnHubMutations(t *testing.T) {
	h, srv, _ := newBusHub(t)

	var hello assistantwire.Hello
	phoneEvents := make(chan struct{}, 32)
	deviceEvents := make(chan struct{}, 32)

	c := &bus.Client{
		Hub:         srv.URL,
		Token:       busToken(t, h, assistantwire.AssistantID, assistantwire.AssistantID),
		HelloMethod: busHello,
		HelloParams: func() any { return map[string]any{"id": assistantwire.AssistantID} },
		OnHello: func(res json.RawMessage) error {
			return json.Unmarshal(res, &hello)
		},
		OnRequest: echoService,
		OnEvent: func(event string, _ json.RawMessage) {
			switch event {
			case assistantwire.EventPhoneToolsChanged:
				phoneEvents <- struct{}{}
			case assistantwire.EventDevicesChanged:
				deviceEvents <- struct{}{}
			}
		},
		Backoff:    20 * time.Millisecond,
		MaxBackoff: 200 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { _ = c.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	wctx, wcancel := context.WithTimeout(ctx, 10*time.Second)
	defer wcancel()
	if err := c.Wait(wctx); err != nil {
		t.Fatal(err)
	}

	if !hello.CacheInvalidationEvents {
		t.Fatal("Hello.CacheInvalidationEvents = false; want true")
	}

	drain := func(ch chan struct{}) {
		for {
			select {
			case <-ch:
			default:
				return
			}
		}
	}
	await := func(ch chan struct{}, label string) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for %s", label)
		}
	}

	// 1. Phone tool registration invalidates phonetools cache. The store accepts only a live credential.
	requireNoError(t, h.store.CreateDeviceToken(ctx, db.DeviceToken{ID: "cred-1", Name: "Phone", Kind: "phone", Role: "full"}, "test-hash-cred-1"))
	drain(phoneEvents)
	h.writePhoneTools(db.PhoneToolRegistration{DeviceID: "phone-1", CredentialID: "cred-1", Platform: "ios", Tools: []proto.Tool{{Name: "phone_notify"}}})
	await(phoneEvents, "fleet.phone_tools_changed after writePhoneTools")

	// 2. Machine list broadcast invalidates devicelist cache.
	drain(deviceEvents)
	h.broadcastMachines()
	await(deviceEvents, "fleet.devices_changed after broadcastMachines")

	// 3. Phone client disconnect invalidates devicelist cache (phone_online changes).
	drain(deviceEvents)
	phoneConn := &client{role: roleFull, phone: true, device: "cred-1", pushDevice: "phone-1"}
	h.mu.Lock()
	h.clients[phoneConn] = struct{}{}
	h.mu.Unlock()
	h.dropClient(phoneConn)
	await(deviceEvents, "fleet.devices_changed after dropClient(phone)")

	// 4. Client app update invalidates both devicelist (apps) and phonetools (iPad/OS hints).
	drain(phoneEvents)
	drain(deviceEvents)
	requireThat(t, h.prepareClientApps(ctx), "prepare client apps")
	h.writeClientAppsLoaded(ctx, []clientAppUpdate{{
		cred: "cred-1",
		change: func(prev assistantwire.ClientApp, _ bool) assistantwire.ClientApp {
			return assistantwire.ClientApp{
				Platform: "ios",
				Version:  "1.2.3",
				OS:       "iOS 26.1",
				SeenAt:   time.Now().UTC().Truncate(time.Second),
			}
		},
	}})
	await(deviceEvents, "fleet.devices_changed after writeClientAppsLoaded")
	await(phoneEvents, "fleet.phone_tools_changed after writeClientAppsLoaded")

	// 5. Credential revocation invalidates both caches after clearing hub state.
	drain(phoneEvents)
	drain(deviceEvents)
	h.revoked("cred-1")
	await(phoneEvents, "fleet.phone_tools_changed after revoked")
	await(deviceEvents, "fleet.devices_changed after revoked")

	// 6. Manager roster/status changes invalidate phonetools (defaultModuleState).
	drain(phoneEvents)
	h.managersChanged()
	await(phoneEvents, "fleet.phone_tools_changed after managersChanged")

	// 7. Runtime-CLI-only demotion clears live phone presence and invalidates devicelist.
	drain(deviceEvents)
	demoted := &client{role: roleFull, device: "cred-demote", done: make(chan struct{})}
	h.mu.Lock()
	h.clients[demoted] = struct{}{}
	h.mu.Unlock()
	t.Cleanup(func() {
		h.mu.Lock()
		delete(h.clients, demoted)
		h.mu.Unlock()
	})
	registerPhoneMsg, err := json.Marshal(map[string]any{
		"type":        "register_phone",
		"device_id":   "phone-demote",
		"device_name": "Test Phone",
		"platform":    "ios",
		"tools":       []proto.Tool{{Name: "phone_notify"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.onClientMessage(ctx, demoted, registerPhoneMsg)
	await(deviceEvents, "fleet.devices_changed after register_phone")
	if h.phoneClient() == nil {
		t.Fatal("phoneClient() = nil after register_phone; want non-nil")
	}

	drain(deviceEvents)
	demoteMsg, err := json.Marshal(map[string]any{
		"type":        "register_phone",
		"device_id":   "phone-demote",
		"device_name": "Test Phone",
		"platform":    "ios",
		"tools":       []proto.Tool{{Name: runtimeCLITool}},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.onClientMessage(ctx, demoted, demoteMsg)
	await(deviceEvents, "fleet.devices_changed after runtime-CLI-only demotion")
	if h.phoneClient() != nil {
		t.Fatal("phoneClient() != nil after runtime-CLI-only demotion; want nil")
	}
}
