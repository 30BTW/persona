package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/rpc"
)

// healthOwnership is an extension host whose Health ownership a test changes while the manager runs. flip makes every
// read answer the other state, as a claim landing between two reads does.
type healthOwnership struct {
	platformtest.ClaimedHealthProvider
	mu      sync.Mutex
	claimed bool
	flip    bool
}

func (o *healthOwnership) set(claimed, flip bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.claimed, o.flip = claimed, flip
}

func (o *healthOwnership) ModuleProviderStatus(ctx context.Context) (healthhost.ProviderStatus, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	claimed := o.claimed
	if o.flip {
		o.claimed = !o.claimed
	}
	if !claimed {
		return healthhost.ProviderStatus{Authority: healthhost.AuthorityLegacy, Epoch: 1}, nil
	}
	return o.ClaimedHealthProvider.ModuleProviderStatus(ctx)
}

var claimedHealthCapabilities = []string{assistantwire.CapabilityHealthIntake, assistantwire.CapabilityHealthItems,
	assistantwire.CapabilityHealthStrength, assistantwire.CapabilityHealthTell}

// startHealthManager runs a manager with every built-in module against a hub that records its status reports.
func startHealthManager(t *testing.T, saved assistant.ModuleSwitch, ext *healthOwnership) (*assistant.Service, *assistant.BusHub, <-chan assistantwire.ManagerStatus) {
	t.Helper()
	const manager = "health-manager"
	statuses := make(chan assistantwire.ManagerStatus, 64)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		conn := bus.NewConn(r.Context(), ws)
		peer := rpc.New("hub", conn)
		peer.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			if method == assistantwire.MethodHello {
				return assistantwire.ManagerStatusHello{LiveManagerStatus: true}, nil
			}
			return nil, nil
		}
		peer.OnEvent = func(event string, data json.RawMessage) {
			var status assistantwire.ManagerStatus
			if event == assistantwire.EventManagerStatus && json.Unmarshal(data, &status) == nil {
				statuses <- status
			}
		}
		_ = peer.Serve(r.Context(), conn)
	}))
	t.Cleanup(server.Close)

	st := &platformtest.MemStore{}
	if err := st.PutSetting(t.Context(), db.ModulesSettingKey, saved); err != nil {
		t.Fatal(err)
	}
	b := assistant.NewBusHub(assistant.BusOptions{ID: manager, Hub: server.URL, Token: "test"})
	s := assistant.New(assistant.Options{ID: manager, Hub: b, Store: func() assistant.Store { return st },
		ModulesOff: assistant.ReadModuleSwitch(t.Context(), st, t.Logf)})
	s.SetExtensions(ext)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = b.Serve(ctx, s)
	}()
	t.Cleanup(func() { cancel(); <-done })
	return s, b, statuses
}

// healthReport is what one status says of Health: the page flag, how many of the claimed extension's four capabilities,
// and the phone's health tools.
type healthReport struct {
	flag         bool
	capabilities int
	phone        bool
}

func readHealthReport(t *testing.T, statuses <-chan assistantwire.ManagerStatus) healthReport {
	t.Helper()
	select {
	case got := <-statuses:
		out := healthReport{flag: slices.Contains(got.ModuleFeatures, "module.health"), phone: slices.Contains(got.Capabilities, assistantwire.CapabilityPhoneHealth)}
		for _, name := range claimedHealthCapabilities {
			if slices.Contains(got.Capabilities, name) {
				out.capabilities++
			}
		}
		return out
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for manager.status")
		return healthReport{}
	}
}

func putHealthSwitch(t *testing.T, s *assistant.Service, state string) assistantwire.ModuleSwitchView {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPut, assistantwire.ModulesPath, strings.NewReader(`{"module":"health","state":"`+state+`"}`))
	r.Header.Set(assistantwire.ManagerHeader, "health-manager")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	var view assistantwire.ModuleSwitchView
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &view) != nil {
		t.Fatalf("switch health %s = %d %s", state, w.Code, w.Body)
	}
	return view
}

// The Health switch applies while the manager runs, and an unclaimed Health reports only the phone's tools: a client
// given module.health would open a page nothing serves.
func TestUnclaimedHealthReportsOnlyThePhoneTools(t *testing.T) {
	s, _, statuses := startHealthManager(t, assistant.ModuleSwitch{Enabled: []string{"health"}}, &healthOwnership{})
	if got := readHealthReport(t, statuses); got != (healthReport{phone: true}) {
		t.Fatalf("switch on, unclaimed: %+v", got)
	}
	if view := putHealthSwitch(t, s, "disabled"); view.RestartRequired {
		t.Fatalf("switching Health off asks for a restart: %+v", view)
	}
	if got := readHealthReport(t, statuses); got != (healthReport{}) {
		t.Fatalf("switch off: %+v", got)
	}
	if view := putHealthSwitch(t, s, "enabled"); view.RestartRequired {
		t.Fatalf("switching Health on asks for a restart: %+v", view)
	}
	if got := readHealthReport(t, statuses); got != (healthReport{phone: true}) {
		t.Fatalf("switch on again: %+v", got)
	}
}

// A claim is reported whole, whatever was read a moment before it and with recording on or off: one status carries
// module.health and all four capabilities, or none of them.
func TestClaimedHealthIsReportedWhole(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled []string
	}{{"recording off", []string{"health"}}, {"recording on", []string{"health", "recording"}}} {
		t.Run(tc.name, func(t *testing.T) {
			ext := &healthOwnership{}
			s, b, statuses := startHealthManager(t, assistant.ModuleSwitch{Enabled: tc.enabled}, ext)
			readHealthReport(t, statuses)
			// A request just before the claim leaves the unclaimed answer in the gates' short-lived copy.
			w := httptest.NewRecorder()
			s.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/assistant/health/intake", nil))
			if w.Code != http.StatusNotFound {
				t.Fatalf("intake before the claim = %d", w.Code)
			}
			ext.set(true, false)
			b.PublishManagerStatus()
			if got := readHealthReport(t, statuses); got != (healthReport{flag: true, capabilities: 4, phone: true}) {
				t.Fatalf("after the claim: %+v", got)
			}
			// Ownership that moves between any two reads still gives a report that agrees with itself.
			ext.set(false, true)
			for i := range 4 {
				b.PublishManagerStatus()
				if got := readHealthReport(t, statuses); got.capabilities != 0 && got.capabilities != 4 || got.flag != (got.capabilities == 4) {
					t.Fatalf("report %d mixes two readings: %+v", i, got)
				}
			}
		})
	}
}
