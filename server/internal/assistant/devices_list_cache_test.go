//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type devicesCacheHub struct {
	*fakeHub
	reads atomic.Int32
	list  func(read int32) (json.RawMessage, error)
}

func (h *devicesCacheHub) DeviceCall(ctx context.Context, p DeviceCall) (json.RawMessage, error) {
	if p.Device == DeviceAll && p.Method == DeviceDevicesList {
		read := h.reads.Add(1)
		if h.list != nil {
			return h.list(read)
		}
	}
	return h.fakeHub.DeviceCall(ctx, p)
}

func newDevicesCacheService(t *testing.T) (*Service, *devicesCacheHub) {
	t.Helper()
	h := &devicesCacheHub{fakeHub: newFakeHub()}
	s := New(Options{Hub: h, Logf: testLogf(t)})
	now := time.Now()
	s.devicesList.now = func() time.Time { return now }
	return s, h
}

func devicesCacheReply(name string, online bool) (json.RawMessage, error) {
	return json.Marshal(devicesListReply{
		Devices:     []Device{{ID: "server", Name: name, Online: online, Reachable: online}},
		PhoneOnline: online,
		Apps:        []ClientApp{{Platform: "ios", Version: name}},
	})
}

func requireCachedDevice(t *testing.T, s *Service, ctx context.Context, name string, online bool) {
	t.Helper()
	if d, ok := s.device(ctx, "server"); !ok || d.Name != name || d.Online != online || d.Reachable != online {
		t.Fatalf("device = %+v, found %v; want %s with online and reachable %v", d, ok, name, online)
	}
}

func TestDevicesListCacheWindow(t *testing.T) {
	s, h := newDevicesCacheService(t)
	ctx := withCachedDevices(t.Context())
	now := time.Now()
	s.devicesList.now = func() time.Time { return now }
	name := "first"
	h.list = func(int32) (json.RawMessage, error) { return devicesCacheReply(name, true) }
	requireCachedDevice(t, s, ctx, "first", true)
	name = "second"
	now = now.Add(3*time.Second - time.Millisecond)
	devices := s.devices(ctx)
	devices[0].Name = "changed by caller"
	got, phone, apps := s.devicesAndPhone(ctx)
	if !slices.Equal(got, []Device{{ID: "server", Name: "first", Online: true, Reachable: true}}) ||
		!phone || !slices.Equal(apps, []ClientApp{{Platform: "ios", Version: "first"}}) {
		t.Fatalf("cached reply = %+v, %v, %+v", got, phone, apps)
	}
	apps[0].Version = "changed by caller"
	if _, _, again := s.devicesAndPhone(ctx); again[0].Version != "first" || h.reads.Load() != 1 {
		t.Fatalf("cached apps = %+v after %d reads", again, h.reads.Load())
	}
	now = now.Add(time.Millisecond)
	requireCachedDevice(t, s, ctx, "second", true)
	if got := h.reads.Load(); got != 2 {
		t.Fatalf("devices.list calls after expiry = %d; want 2", got)
	}
}

func TestDevicesListCacheSharesFlight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, h := newDevicesCacheService(t)
		cached := withCachedDevices(t.Context())
		ctx, cancel := context.WithCancel(cached)
		defer cancel()
		gate := make(chan struct{})
		h.list = func(int32) (json.RawMessage, error) {
			<-gate
			return devicesCacheReply("shared", true)
		}
		first := make(chan []Device, 1)
		go func() { first <- s.devices(ctx) }()
		synctest.Wait()
		const callers = 8
		results := make(chan []Device, callers)
		for range callers {
			go func() { results <- s.devices(cached) }()
		}
		synctest.Wait()
		if got := h.reads.Load(); got != 1 {
			t.Errorf("blocked devices.list calls = %d; want 1", got)
		}
		live := make(chan []Device, 1)
		go func() { live <- s.devices(t.Context()) }()
		synctest.Wait()
		if got := h.reads.Load(); got != 2 {
			t.Errorf("a live read must start its own call; got %d devices.list calls, want 2", got)
		}
		cancel()
		synctest.Wait()
		select {
		case got := <-first:
			if len(got) != 0 {
				t.Errorf("canceled caller got %+v", got)
			}
		default:
			t.Error("canceled caller is still waiting for the hub")
		}
		close(gate)
		if got := <-live; len(got) != 1 || got[0].Name != "shared" {
			t.Errorf("live caller got %+v", got)
		}
		for range callers {
			if got := <-results; len(got) != 1 || got[0].Name != "shared" {
				t.Errorf("waiting caller got %+v", got)
			}
		}
		if got := h.reads.Load(); got != 2 {
			t.Errorf("devices.list calls after release = %d; want 2", got)
		}
	})
}

func TestDevicesListCacheFleetChanges(t *testing.T) {
	s, h := newDevicesCacheService(t)
	ctx := withCachedDevices(t.Context())
	now := time.Now()
	s.nodeRecovery.nodeInfoHook = func(string) (string, string, int64, time.Time, bool) {
		return "computer", "", 0, now, true
	}
	online := false
	h.list = func(int32) (json.RawMessage, error) { return devicesCacheReply("computer", online) }
	requireCachedDevice(t, s, ctx, "computer", false)
	online = true
	s.NodeConnected(ctx, "server")
	requireCachedDevice(t, s, ctx, "computer", true)
	online = false
	s.NodeDetached("server")
	requireCachedDevice(t, s, ctx, "computer", false)
	if got := h.reads.Load(); got != 3 {
		t.Fatalf("devices.list calls = %d; want one per connection state", got)
	}
}

func TestDevicesListCacheRedeploy(t *testing.T) {
	s, h := newDevicesCacheService(t)
	h.devices = []Device{{ID: "server", Name: "computer", Online: true, Reachable: true}}
	d := &machineRedeployDevices{fleetDevs: newFleetDevs(), results: make(map[string]error)}
	s.devs = d
	ctx := t.Context()
	cached := withCachedDevices(ctx)
	version := func(want string) {
		t.Helper()
		if m, ok := s.device(cached, "server"); !ok || m.Version != want {
			t.Fatalf("device = %+v, found %v; want version %q", m, ok, want)
		}
	}
	version("")
	d.results["server"] = errors.New("redeploy failed")
	if _, err := s.toolMachineRedeploy(ctx, "other", json.RawMessage(`{"machine":"server"}`)); err == nil {
		t.Fatal("redeploy should fail")
	}
	h.mu.Lock()
	h.devices[0].Version = "new"
	h.mu.Unlock()
	version("")
	delete(d.results, "server")
	if _, err := s.toolMachineRedeploy(ctx, "other", json.RawMessage(`{"machine":"server"}`)); err != nil {
		t.Fatal(err)
	}
	version("new")
}

type devicesCacheConfigWriter struct {
	fakeDevices
	err error
}

func (d *devicesCacheConfigWriter) Request(_ context.Context, method string, _ json.RawMessage) (any, bool, error) {
	switch method {
	case devicewire.MethodMachinesPut, devicewire.MethodMachinesRemove, devicewire.MethodEnginePut:
		return nil, true, d.err
	}
	return nil, false, nil
}

func (*devicesCacheConfigWriter) Event(name string, _ json.RawMessage) bool {
	return name == devicewire.EventConfig
}

func TestDevicesListCacheMachineWrite(t *testing.T) {
	for _, method := range []string{devicewire.MethodMachinesPut, devicewire.MethodMachinesRemove, devicewire.MethodEnginePut} {
		t.Run(method, func(t *testing.T) {
			s, h := newDevicesCacheService(t)
			ctx := t.Context()
			cached := withCachedDevices(ctx)
			d := &devicesCacheConfigWriter{err: errors.New("write failed")}
			b := NewBusHub(BusOptions{Devices: d})
			b.svc = s
			b.markHelloed()
			name := "first"
			h.list = func(int32) (json.RawMessage, error) { return devicesCacheReply(name, true) }
			requireCachedDevice(t, s, cached, "first", true)
			if _, err := b.request(ctx, method, json.RawMessage(`{}`)); err == nil {
				t.Fatal("machine write should fail")
			}
			name = "second"
			requireCachedDevice(t, s, cached, "first", true)
			d.err = nil
			if _, err := b.request(ctx, method, json.RawMessage(`{}`)); err != nil {
				t.Fatal(err)
			}
			requireCachedDevice(t, s, cached, "second", true)
			if got := h.reads.Load(); got != 2 {
				t.Fatalf("devices.list calls = %d; want a read only after the successful write", got)
			}
		})
	}
}

func TestDevicesListCacheBusUpdates(t *testing.T) {
	s, h := newDevicesCacheService(t)
	ctx := t.Context()
	cached := withCachedDevices(ctx)
	b := NewBusHub(BusOptions{Devices: &devicesCacheConfigWriter{}})
	b.svc, b.ctx = s, ctx
	name := "first"
	h.list = func(int32) (json.RawMessage, error) { return devicesCacheReply(name, true) }
	params := json.RawMessage(`{}`)
	requireCachedDevice(t, s, cached, "first", true)
	name = "after config"
	b.Client().OnConnecting()(devicewire.EventConfig, params)
	requireCachedDevice(t, s, cached, name, true)
	name = "after update"
	if err := b.event(ctx, busEvent{name: assistantwire.EventUpdated, params: params}); err != nil {
		t.Fatal(err)
	}
	requireCachedDevice(t, s, cached, name, true)
	name = "after hello"
	if err := b.onHello(params); err != nil {
		t.Fatal(err)
	}
	requireCachedDevice(t, s, cached, name, true)
	if got := h.reads.Load(); got != 4 {
		t.Fatalf("devices.list calls = %d; want one read per inventory state", got)
	}
}

func TestDevicesListCacheLinkChanges(t *testing.T) {
	s, h := newDevicesCacheService(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	cached := withCachedDevices(ctx)
	client := &bus.Client{Hub: "http://hub.example.com", HelloMethod: assistantwire.MethodHello, Uncompressed: true, HTTPClient: &http.Client{
		Transport: devicesCacheBusTransport(func(w http.ResponseWriter, r *http.Request) {
			ws, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer ws.CloseNow()
			conn := bus.NewConn(ctx, ws)
			peer := rpc.New("hub", conn)
			peer.OnRequest = func(context.Context, string, json.RawMessage) (any, error) { return struct{}{}, nil }
			_ = peer.Serve(ctx, conn)
		}),
	}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = client.Run(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()
	if err := client.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	host := lazyHost{c: func() *bus.Client { return client }, devicesChanged: s.invalidateDevicesList}

	name := "first"
	h.list = func(int32) (json.RawMessage, error) { return devicesCacheReply(name, true) }
	requireCachedDevice(t, s, cached, name, true)
	for _, method := range []string{devicewire.MethodRename, devicewire.MethodLinkSwitchBegin, devicewire.MethodLinkSwitchEnd} {
		t.Run(method, func(t *testing.T) {
			name = method
			if err := host.Call(ctx, method, nil, nil); err != nil {
				t.Fatal(err)
			}
			requireCachedDevice(t, s, cached, name, true)
		})
	}
	if got := h.reads.Load(); got != 4 {
		t.Fatalf("devices.list calls = %d; want one read per inventory state", got)
	}
}

// Upgrade the test bus over an in-memory pipe without a listener.
type devicesCacheBusTransport http.HandlerFunc

func (h devicesCacheBusTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	client, server := net.Pipe()
	w := &devicesCacheBusWriter{ResponseRecorder: httptest.NewRecorder(), conn: server, ready: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer server.Close()
		h(w, r)
	}()
	select {
	case <-w.ready:
		return &http.Response{StatusCode: w.Code, Header: w.Header().Clone(), Body: client}, nil
	case <-done:
		_ = client.Close()
		return w.Result(), nil
	}
}

type devicesCacheBusWriter struct {
	*httptest.ResponseRecorder
	conn  net.Conn
	ready chan struct{}
}

func (w *devicesCacheBusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	close(w.ready)
	return w.conn, bufio.NewReadWriter(bufio.NewReader(w.conn), bufio.NewWriter(w.conn)), nil
}

func TestDevicesListCacheSkipsErrors(t *testing.T) {
	s, h := newDevicesCacheService(t)
	ctx := withCachedDevices(t.Context())
	h.list = func(read int32) (json.RawMessage, error) {
		if read == 1 {
			// Decoding can fail after some fields have already been filled.
			return json.RawMessage(`{"devices":[{"id":"server"}],"phone_online":"invalid","apps":[{"platform":"ios"}]}`), nil
		}
		return devicesCacheReply("recovered", true)
	}
	if d, phone, apps := s.devicesAndPhone(ctx); len(d) != 0 || phone || len(apps) != 0 {
		t.Fatalf("failed devices.list returned %+v, %v, %+v", d, phone, apps)
	}
	requireCachedDevice(t, s, ctx, "recovered", true)
	requireCachedDevice(t, s, ctx, "recovered", true)
	if got := h.reads.Load(); got != 2 {
		t.Fatalf("devices.list calls = %d; want 2", got)
	}
}

func TestDevicesListCacheLiveReadsRefill(t *testing.T) {
	s, h := newDevicesCacheService(t)
	ctx := t.Context()
	cached := withCachedDevices(ctx)
	name := "first"
	h.list = func(int32) (json.RawMessage, error) { return devicesCacheReply(name, true) }
	requireCachedDevice(t, s, ctx, "first", true)
	requireCachedDevice(t, s, cached, "first", true)
	name = "second"
	if got := s.devices(ctx); len(got) != 1 || got[0].Name != name {
		t.Fatalf("live devices = %+v; want %q", got, name)
	}
	name = "latest"
	if got, phone, apps := s.devicesAndPhone(ctx); len(got) != 1 || got[0].Name != name ||
		!phone || len(apps) != 1 || apps[0].Version != name {
		t.Fatalf("live reply = %+v, %v, %+v; want %q", got, phone, apps, name)
	}
	requireCachedDevice(t, s, cached, "latest", true)
	if got := h.reads.Load(); got != 3 {
		t.Fatalf("devices.list calls = %d; want 3", got)
	}
}

func TestDevicesListCacheTaskViewMemo(t *testing.T) {
	s, h := newDevicesCacheService(t)
	ctx := t.Context()
	first := withTaskViewMemo(ctx)
	name := "first"
	h.list = func(int32) (json.RawMessage, error) { return devicesCacheReply(name, true) }
	requireCachedDevice(t, s, first, "first", true)
	name = "second"
	requireCachedDevice(t, s, withTaskViewMemo(ctx), "first", true)
	s.invalidateDevicesList()
	requireCachedDevice(t, s, withTaskViewMemo(ctx), "second", true)
	requireCachedDevice(t, s, first, "first", true)
	if devices, phone, apps := s.devicesAndPhone(first); len(devices) != 1 || devices[0].Name != "first" ||
		!phone || len(apps) != 1 || apps[0].Version != "first" {
		t.Fatalf("memoized inventory = %+v, %v, %+v; want first reply", devices, phone, apps)
	}
	if got := h.reads.Load(); got != 2 {
		t.Fatalf("devices.list calls = %d; want 2", got)
	}
}

func TestDevicesListCacheFlightAfterDetach(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, h := newDevicesCacheService(t)
		gate := make(chan struct{})
		h.list = func(read int32) (json.RawMessage, error) {
			if read == 1 {
				<-gate
				return devicesCacheReply("computer", true)
			}
			return devicesCacheReply("computer", false)
		}
		ctx := withCachedDevices(t.Context())
		first := make(chan []Device, 1)
		go func() { first <- s.devices(ctx) }()
		synctest.Wait()
		s.NodeDetached("server")
		second := make(chan []Device, 1)
		go func() { second <- s.devices(ctx) }()
		synctest.Wait()
		if got := h.reads.Load(); got != 2 {
			t.Errorf("post-detach devices.list calls = %d; want a separate flight", got)
		}
		close(gate)
		<-first
		if got := <-second; len(got) != 1 || got[0].Online {
			t.Errorf("post-detach caller got %+v", got)
		}
		requireCachedDevice(t, s, ctx, "computer", false)
		if got := h.reads.Load(); got != 2 {
			t.Errorf("late reply evicted the post-detach result; %d devices.list calls", got)
		}
	})
}

func TestDevicesListCacheAssistantView(t *testing.T) {
	s, h := newDevicesCacheService(t)
	h.withMachine()
	h.devices = []Device{{ID: "server", Name: "local", Online: true}, {ID: "other", Name: "remote", Online: true}}
	h.sessions["server"] = []proto.Session{{SessionID: "local-chat", MachineID: "server", Assistant: true}}
	h.sessions["other"] = []proto.Session{{SessionID: "remote-chat", MachineID: "other", Assistant: true}}

	w := serve(s, http.MethodGet, "/api/v1/assistant", "")
	var view assistantView
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &view) != nil {
		t.Fatalf("profile response = %d %s", w.Code, w.Body)
	}
	if len(view.Conversations) != 2 || view.Conversations[0].SessionID != "local-chat" ||
		view.Conversations[1].SessionID != "remote-chat" {
		t.Fatalf("profile conversations = %+v; want one from each machine", view.Conversations)
	}
	if got := h.reads.Load(); got != 1 {
		t.Fatalf("profile made %d devices.list calls; want 1", got)
	}
}
