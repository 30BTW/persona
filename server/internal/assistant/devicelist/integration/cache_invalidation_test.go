package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/mcpdiscovery/mcpdiscoverytest"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type syncDevices struct {
	*platformtest.FakeDevices
	mu sync.Mutex
}

func (d *syncDevices) CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.FakeDevices.CallNode(ctx, id, method, params)
}

func TestBusEventInvalidatedCachesAndSingleflight(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	var (
		mu            sync.Mutex
		phoneTool     = "phone_notify"
		deviceName    = "workstation-a"
		phoneOnline   = true
		phoneGate     chan struct{}
		deviceGate    chan struct{}
		phoneStarted  = make(chan struct{}, 1)
		deviceStarted = make(chan struct{}, 1)
		phoneReads    atomic.Int32
		deviceReads   atomic.Int32
	)
	connected := make(chan *rpc.Peer, 4)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		conn := bus.NewConn(r.Context(), ws)
		p := rpc.New("hub", conn)
		p.OnRequest = func(reqCtx context.Context, method string, params json.RawMessage) (any, error) {
			switch method {
			case assistantwire.MethodHello:
				return assistantwire.Hello{
					Assistant:               assistantwire.Placement{MachineID: "box", Machines: []string{"box"}},
					CacheInvalidationEvents: true,
				}, nil
			case assistantwire.MethodApp:
				var call assistantwire.AppCall
				if json.Unmarshal(params, &call) == nil && call.AppID == assistantwire.AppPhone && call.Method == assistantwire.PhoneTools {
					phoneReads.Add(1)
					select {
					case phoneStarted <- struct{}{}:
					default:
					}
					mu.Lock()
					tool, gate := phoneTool, phoneGate
					mu.Unlock()
					if gate != nil {
						select {
						case <-gate:
						case <-reqCtx.Done():
							return nil, reqCtx.Err()
						}
					}
					return map[string]any{"tools": []proto.Tool{{Name: tool}}}, nil
				}
			case assistantwire.DeviceMethod.Name:
				var call assistantwire.DeviceCall
				if json.Unmarshal(params, &call) == nil && call.Device == assistantwire.DeviceAll && call.Method == assistantwire.DeviceDevicesList {
					deviceReads.Add(1)
					select {
					case deviceStarted <- struct{}{}:
					default:
					}
					mu.Lock()
					name, online, gate := deviceName, phoneOnline, deviceGate
					mu.Unlock()
					if gate != nil {
						select {
						case <-gate:
						case <-reqCtx.Done():
							return nil, reqCtx.Err()
						}
					}
					return map[string]any{
						"devices":      []assistantwire.Device{{ID: "box", Name: name, Online: true, Reachable: true}},
						"phone_online": online,
					}, nil
				}
			}
			return struct{}{}, nil
		}
		connected <- p
		_ = p.Serve(r.Context(), conn)
	}))
	defer srv.Close()

	hub := assistant.NewBusHub(assistant.BusOptions{Hub: srv.URL, Token: "test", Backoff: 10 * time.Millisecond})
	store := &platformtest.MemStore{}
	if err := store.PutSetting(ctx, settings.ProfileKey, map[string]any{"machine_id": "box"}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(ctx, "assistant.origins", map[string]any{
		"chat": map[string]any{"machine_id": "box", "origin": conversationhistory.OriginUser, "by": "start", "at": time.Now().UTC()},
	}); err != nil {
		t.Fatal(err)
	}
	s := assistant.New(assistant.Options{
		Hub:     hub,
		Devices: &syncDevices{FakeDevices: &platformtest.FakeDevices{}},
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
	})

	served := make(chan error, 1)
	go func() { served <- hub.Serve(ctx, s) }()
	defer func() { cancel(); <-served }()

	if err := hub.WaitConnected(ctx); err != nil {
		t.Fatal(err)
	}
	curPeer := <-connected

	discoverPhone := func() []string {
		t.Helper()
		raw, _ := json.Marshal(assistantwire.MCPToolsQuery{SessionID: "chat", Assistant: true})
		reply := mcpdiscoverytest.Success(t, mcpdiscoverytest.Request(t, ctx, s.NodeRequest, "box", string(raw)))
		var names []string
		for _, tool := range reply.Tools {
			if strings.HasPrefix(tool.Name, "phone_") {
				names = append(names, tool.Name)
			}
		}
		return names
	}
	readinessBody := func() string {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/assistant/readiness", nil)
		req.Header.Set(assistant.RoleHeader, "full")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("readiness HTTP %d: %s", w.Code, w.Body)
		}
		return w.Body.String()
	}

	eventually := func(desc string, cond func() bool) {
		t.Helper()
		if cond() {
			return
		}
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		for {
			select {
			case <-tick.C:
				if cond() {
					return
				}
			case <-timer.C:
				t.Fatalf("timed out waiting for %s", desc)
			}
		}
	}

	// 1. Concurrent cold misses coalesce via singleflight to 1 RPC each.
	mu.Lock()
	phoneGate = make(chan struct{})
	deviceGate = make(chan struct{})
	mu.Unlock()

	var wg sync.WaitGroup
	for range 6 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if got := discoverPhone(); !slices.Contains(got, "phone_notify") {
				t.Errorf("concurrent phone tools = %v, want phone_notify", got)
			}
		}()
		go func() {
			defer wg.Done()
			if body := readinessBody(); !strings.Contains(body, `"name":"workstation-a"`) {
				t.Errorf("concurrent readiness = %s, want workstation-a", body)
			}
		}()
	}
	select {
	case <-phoneStarted:
	case <-ctx.Done():
		t.Fatal("timed out waiting for phone.tools RPC")
	}
	select {
	case <-deviceStarted:
	case <-ctx.Done():
		t.Fatal("timed out waiting for devices.list RPC")
	}
	mu.Lock()
	close(phoneGate)
	close(deviceGate)
	phoneGate, deviceGate = nil, nil
	mu.Unlock()
	wg.Wait()

	if got := phoneReads.Load(); got != 1 {
		t.Fatalf("concurrent phone.tools RPCs = %d, want 1", got)
	}
	if got := deviceReads.Load(); got != 1 {
		t.Fatalf("concurrent devices.list RPCs = %d, want 1", got)
	}

	// 2. Repeated normal queries hit cache (0 additional Hub RPCs).
	if got := discoverPhone(); !slices.Contains(got, "phone_notify") {
		t.Fatalf("cached phone tools = %v", got)
	}
	if body := readinessBody(); !strings.Contains(body, `"name":"workstation-a"`) {
		t.Fatalf("cached readiness = %s", body)
	}
	if phoneReads.Load() != 1 || deviceReads.Load() != 1 {
		t.Fatalf("expected cache hits; phoneReads=%d deviceReads=%d", phoneReads.Load(), deviceReads.Load())
	}

	// 3. Hub pushes fleet.phone_tools_changed -> next read fetches fresh phone tools.
	mu.Lock()
	phoneTool = "phone_reminders_create"
	mu.Unlock()
	if err := curPeer.Notify(assistantwire.EventPhoneToolsChanged, struct{}{}); err != nil {
		t.Fatal(err)
	}
	eventually("EventPhoneToolsChanged invalidation", func() bool {
		return slices.Contains(discoverPhone(), "phone_reminders_create")
	})

	// 4. Hub pushes fleet.devices_changed -> next read fetches fresh device inventory.
	mu.Lock()
	deviceName = "workstation-b"
	mu.Unlock()
	if err := curPeer.Notify(assistantwire.EventDevicesChanged, struct{}{}); err != nil {
		t.Fatal(err)
	}
	eventually("EventDevicesChanged invalidation", func() bool {
		return strings.Contains(readinessBody(), `"name":"workstation-b"`)
	})

	// 5. Hub pushes credential.revoked -> invalidates both caches.
	mu.Lock()
	phoneTool = "phone_calendar_events"
	deviceName = "workstation-c"
	mu.Unlock()
	if err := curPeer.Notify(bus.EventCredentialRevoked, bus.DeviceCredential{ID: "cred-1"}); err != nil {
		t.Fatal(err)
	}
	eventually("EventCredentialRevoked invalidation", func() bool {
		return slices.Contains(discoverPhone(), "phone_calendar_events") && strings.Contains(readinessBody(), `"name":"workstation-c"`)
	})

	// 6. Hub reconnect immediately invalidates both caches.
	mu.Lock()
	phoneTool = "phone_contacts_search"
	deviceName = "workstation-d"
	mu.Unlock()
	hub.Client().Peer().Close(errors.New("simulate disconnect"))
	select {
	case curPeer = <-connected:
	case <-ctx.Done():
		t.Fatal("timed out waiting for reconnect")
	}
	if err := hub.WaitConnected(ctx); err != nil {
		t.Fatal(err)
	}
	_ = curPeer
	if got := discoverPhone(); !slices.Contains(got, "phone_contacts_search") {
		t.Fatalf("after reconnect: phone tools = %v, want phone_contacts_search", got)
	}
	if body := readinessBody(); !strings.Contains(body, `"name":"workstation-d"`) {
		t.Fatalf("after reconnect: readiness = %s, want workstation-d", body)
	}
}
