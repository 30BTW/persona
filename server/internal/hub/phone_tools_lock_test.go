package hub

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// stalledToolsStore is a store whose phone tool write waits: for release, or for its context to end.
type stalledToolsStore struct {
	*meshStore
	started chan struct{}
	release chan struct{}
}

func (s *stalledToolsStore) ReplacePhoneTools(ctx context.Context, _ db.PhoneToolRegistration) error {
	close(s.started)
	select {
	case <-s.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// stalledRegistration registers reg on a hub whose store is stuck writing it; done closes once that is over.
func stalledRegistration(t *testing.T, reg db.PhoneToolRegistration) (h *Hub, st *stalledToolsStore, done chan struct{}) {
	h, done = newTestHub(t), make(chan struct{})
	st = &stalledToolsStore{meshStore: newMeshStore(), started: make(chan struct{}), release: make(chan struct{})}
	h.store = st
	go func() { defer close(done); h.setPhoneTools(reg); h.waitHelloWrites() }()
	<-st.started
	return h, st, done
}

func lockWithin(t *testing.T, h *Hub, d time.Duration) bool {
	t.Helper()
	got := make(chan struct{})
	go func() { h.mu.Lock(); h.mu.Unlock(); close(got) }()
	select {
	case <-got:
		return true
	case <-time.After(d):
		return false
	}
}

// A phone registering its tools while the database stalls holds up neither the hub's other work (broadcasts, client
// messages: all under h.mu) nor itself for good (#5358).
func TestPhoneToolsWriteStallsNothingElse(t *testing.T) {
	old := phoneToolsTimeout
	phoneToolsTimeout = 300 * time.Millisecond
	t.Cleanup(func() { phoneToolsTimeout = old })
	h, st, done := stalledRegistration(t, db.PhoneToolRegistration{DeviceID: "d1", Tools: phoneToolsNamed("phone_device_info")})
	if !lockWithin(t, h, time.Second) {
		close(st.release)
		<-done
		t.Fatal("h.mu is held while the phone tools are written")
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		close(st.release)
		t.Fatal("the write did not give up at its timeout")
	}
	if got := h.phoneToolList(); len(got) != 2 || got[0].Name != "phone_write_queue_list" || got[1].Name != "phone_write_queue_cancel" {
		t.Fatalf("a registration that was not saved is listed: %+v", got)
	}
}

// A credential revoked while its phone's tools were being written does not get them listed afterwards.
func TestPhoneToolsRevokedDuringTheWrite(t *testing.T) {
	h, st, done := stalledRegistration(t, db.PhoneToolRegistration{DeviceID: "d1", CredentialID: "dev_1", Tools: phoneToolsNamed("phone_device_info")})
	revoked := make(chan struct{})
	go func() { h.revoked("dev_1"); close(revoked) }()
	select {
	case <-revoked:
	case <-time.After(2 * time.Second):
		close(st.release)
		t.Fatal("revoking waits for the phone tool write")
	}
	close(st.release)
	<-done
	if got := h.phoneToolList(); len(got) != 2 || got[0].Name != "phone_write_queue_list" || got[1].Name != "phone_write_queue_cancel" {
		t.Fatalf("a revoked device's tools are listed: %+v", got)
	}
}

// appsGateStore holds up the read of the apps' list, the first book the device hints come from.
type appsGateStore struct {
	*primaryQueueStore
	started, release chan struct{}
}

func (s *appsGateStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == clientAppsSetting {
		close(s.started)
		<-s.release
	}
	return s.primaryQueueStore.Setting(ctx, key, out)
}

// Choosing a phone reads the apps' and the pushes' books before it takes h.mu (their callbacks may take it): while the
// first of them is held up, h.mu is free.
func TestPhoneRoutingReadsDeviceHintsOutsideTheHubLock(t *testing.T) {
	const tool = "phone_health_write_sample"
	for name, route := range map[string]func(*Hub){
		"tool list":        func(h *Hub) { h.phoneToolList() },
		"client":           func(h *Hub) { h.phoneClient(tool) },
		"client of":        func(h *Hub) { h.phoneClientOf(tool, "") },
		"client preferred": func(h *Hub) { h.phoneClientPreferring(tool, "dev_iphone") },
		"primary":          func(h *Hub) { h.primaryPhoneFor(tool) },
		"queued write":     func(h *Hub) { h.queuedWriteClient(tool) },
		"enqueue":          func(h *Hub) { h.enqueuePhoneWrite(context.Background(), tool, nil) },
		"without the tool": func(h *Hub) { h.connectedPhoneWithout(tool) },
		"wake":             func(h *Hub) { h.requestPhoneWake(tool) },
		"only iPads":       func(h *Hub) { h.onlyIPadConnected() },
	} {
		t.Run(name, func(t *testing.T) {
			h, store, _ := primaryPhoneHub(t, tool)
			gate, done := &appsGateStore{store, make(chan struct{}), make(chan struct{})}, make(chan struct{})
			h.store, h.apps.loaded = gate, false
			go func() { route(h); close(done) }()
			<-gate.started
			if !lockWithin(t, h, 2*time.Second) {
				t.Error("h.mu is held while the device hints are read")
			}
			close(gate.release)
			<-done
		})
	}
}

// Only iPads: one is connected and no other phone is known. One is an iPad by the apps' list, the other by its push
// kind. The name is the iPad's that was active last, a real one before a simulator.
func TestOnlyIPadConnected(t *testing.T) {
	for name, c := range map[string]struct {
		change func(h *Hub, first *client)
		want   string
	}{
		"two iPads":             {func(*Hub, *client) {}, "Second"},
		"the first active last": {func(_ *Hub, first *client) { first.activeAt = time.Now().Add(time.Hour) }, "First"},
		"a simulator":           {func(_ *Hub, first *client) { first.activeAt, first.sim = time.Now().Add(time.Hour), true }, "Second"},
		"an iPhone in the apps": {func(h *Hub, _ *client) { h.apps.byCred["x"] = assistantwire.ClientApp{OS: "iOS 26.0"} }, ""},
		"an Android phone here": {func(_ *Hub, first *client) { first.meta.OS.Name = "Android" }, ""},
		"a revoked iPhone":      {func(h *Hub, _ *client) { h.clientOS = map[string]string{"gone": "iOS"} }, "Second"},
		"nobody":                {func(h *Hub, _ *client) { h.mu.Lock(); clear(h.clients); h.mu.Unlock() }, ""},
	} {
		h := newTestHub(t)
		h.apps.loaded, h.apps.byCred = true, map[string]assistantwire.ClientApp{"dev_1": {OS: "iPadOS 26.0"}}
		h.push.devices = map[string]Device{"push-2": {DeviceID: "push-2", Kind: "ipad"}}
		h.devtok.revokedIDs = map[string]time.Time{"gone": time.Now()}
		first := &client{hub: h, name: "First", device: "dev_1", phone: true}
		addTestClient(h, first, &client{hub: h, name: "Second", pushDevice: "push-2", phone: true, activeAt: time.Now()})
		c.change(h, first)
		if got, only := h.onlyIPadConnected(); got != c.want || only != (c.want != "") {
			t.Errorf("%s: %q %v, want %q", name, got, only, c.want)
		}
	}
}
