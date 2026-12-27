package models

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// A new provider takes the new defaults; one saved before scopes reads as it worked then.
func TestProviderScopeDefaults(t *testing.T) {
	s, _ := scopeService(t)
	v := addProviderM7(t, s, `{"name":"fresh","base_url":"https://gw.example.com","model":"m1","api_key":"sk-test-fresh-0000"}`)
	if v.Share != ShareAll || v.Delivery != proto.DeliveryOnDemand || v.OwnService != proto.OwnServiceSkip || v.LegacyScope {
		t.Fatalf("new provider's scope: %+v", v)
	}
	v = addProviderM7(t, s, `{"name":"assigned","base_url":"https://gw.example.com","model":"m1","api_key":"sk-test-assigned-00","assign":["agent.new"]}`)
	if v.OwnService != proto.OwnServiceUse {
		t.Fatalf("a provider assigned on adding skips computers with their own service: %+v", v)
	}
	stored := s.StoredLaunchers(context.Background())
	stored = append(stored, StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "old", BaseURL: "https://gw.example.com", Model: "m1"}})
	putLaunchers(t, s, stored...)
	r := request(s, "GET", "/api/v1/launchers/old", "")
	var got struct {
		Launcher LauncherView `json:"launcher"`
	}
	_ = json.Unmarshal(r.Body.Bytes(), &got)
	if !got.Launcher.LegacyScope || got.Launcher.Share != ShareAll || got.Launcher.Delivery != proto.DeliveryPush || got.Launcher.OwnService != proto.OwnServiceUse {
		t.Fatalf("legacy provider's scope: %+v", got.Launcher)
	}
	// An edit without scope fields keeps it legacy; one with them makes it explicit as it read.
	if r := request(s, "PUT", "/api/v1/launchers/old", `{"base_url":"https://gw.example.com","model":"m2"}`); r.Code != 200 {
		t.Fatalf("edit: %d %s", r.Code, r.Body)
	}
	if l, _ := s.ManagedNamed(context.Background(), "old"); l.Share != "" {
		t.Fatalf("an edit without scope fields changed the scope: %+v", l)
	}
	if r := request(s, "PUT", "/api/v1/launchers/old", `{"base_url":"https://gw.example.com","model":"m2","delivery":"on_demand"}`); r.Code != 200 {
		t.Fatalf("edit: %d %s", r.Code, r.Body)
	}
	if l, _ := s.ManagedNamed(context.Background(), "old"); l.Share != ShareAll || l.Delivery != proto.DeliveryOnDemand || l.OwnService != proto.OwnServiceUse {
		t.Fatalf("explicit scope: %+v", l)
	}
}

func TestProviderScopeValidation(t *testing.T) {
	s, _ := scopeService(t)
	for _, body := range []string{
		`{"name":"a","base_url":"https://gw.example.com","model":"m1","api_key":"k","share":"selected"}`,
		`{"name":"a","base_url":"https://gw.example.com","model":"m1","api_key":"k","share":"everyone"}`,
		`{"name":"a","base_url":"https://gw.example.com","model":"m1","api_key":"k","delivery":"later"}`,
		`{"name":"a","base_url":"https://gw.example.com","model":"m1","api_key":"k","own_service":"maybe"}`,
		`{"name":"a","base_url":"https://gw.example.com","model":"m1","api_key":"k","share":"selected","scope_machines":["nowhere"]}`,
		`{"name":"a","base_url":"https://gw.example.com","model":"m1","api_key":"k","machine_keys":{"nowhere":"k2"}}`,
	} {
		if r := request(s, "POST", "/api/v1/launchers", body); r.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", body, r.Code, r.Body)
		}
	}
	if len(s.StoredLaunchers(context.Background())) != 0 {
		t.Fatal("a refused provider was saved")
	}
}

// Each computer is named only the providers in its scope, without their secrets; an older node gets the same with
// them; nothing reaches a computer out of scope.
func TestProviderCatalogFollowsScope(t *testing.T) {
	s, f := scopeService(t)
	addProviderM7(t, s, `{"name":"box","base_url":"https://gw.example.com","model":"m1","api_key":"sk-test-box-000000","share":"selected","scope_machines":["server"]}`)
	addProviderM7(t, s, `{"name":"shared","base_url":"https://gw.example.com","model":"m1","api_key":"sk-test-shared-0000"}`)
	addProviderM7(t, s, `{"name":"hubonly","base_url":"https://gw.example.com","model":"m1","api_key":"sk-test-hub-000000","share":"none"}`)
	f.mu.Lock()
	server, mac, work := f.catalog["server"], f.catalog["mac"], f.catalog["work"]
	f.mu.Unlock()
	if !slices.Equal(namesM7(server), []string{"box", "shared"}) || !slices.Equal(namesM7(mac), []string{"shared"}) || !slices.Equal(namesM7(work), []string{"shared"}) {
		t.Fatalf("catalogs: server %v mac %v work %v", namesM7(server), namesM7(mac), namesM7(work))
	}
	for _, l := range append(server, mac...) {
		if l.APIKey != "" || !l.Withheld || l.Rev == "" {
			t.Fatalf("a catalog entry carried its secrets or no rev: %+v", l)
		}
	}
	// A node from before the catalog: launchers.managed, scoped, keys included.
	f.mu.Lock()
	f.catalogNodes = false
	f.managed = map[string][]proto.ManagedLauncher{}
	f.mu.Unlock()
	s.PushManaged(context.Background(), "")
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(namesM7(f.managed["server"]), []string{"box", "shared"}) || !slices.Equal(namesM7(f.managed["mac"]), []string{"shared"}) {
		t.Fatalf("older nodes: server %v mac %v", namesM7(f.managed["server"]), namesM7(f.managed["mac"]))
	}
	if !slices.Equal(namesM7(f.managed["work"]), []string{"shared"}) {
		t.Fatalf("legacy work computer got %v", namesM7(f.managed["work"]))
	}
	if f.managed["server"][0].APIKey != "sk-test-box-000000" {
		t.Fatal("an older node in scope did not get the key")
	}
	// The connection's configuration: the catalog with launchers.managed to fall back to.
	f.mu.Unlock()
	calls := s.ManagedNodeCalls(context.Background(), "mac")
	f.mu.Lock()
	if len(calls) != 1 || calls[0].Method != DeviceLaunchersCatalog || calls[0].Fallback == nil || calls[0].Fallback.Method != assistantwire.DeviceLaunchersManaged {
		t.Fatalf("node calls: %+v", calls)
	}
	if strings.Contains(string(calls[0].Params), "sk-test") || strings.Contains(string(calls[0].Params), "box") {
		t.Fatalf("mac's catalog: %s", calls[0].Params)
	}
}

// Model configuration says why the main chat's provider does not run on its computer.
func TestModelConfigExplainsAnOutOfScopeProvider(t *testing.T) {
	s, _ := scopeService(t)
	addProviderM7(t, s, `{"name":"box","base_url":"https://gw.example.com","model":"m1","api_key":"sk-test-box-000000","share":"selected","scope_machines":["mac"]}`)
	// Not one to pick for the main chat on its computer; one picked before the scope changed stays and is explained.
	if r := modelRequest(s, "PUT", "assistant", `{"revision":0,"provider":"launcher.box","model":"m1"}`); r.Code != http.StatusBadRequest {
		t.Fatalf("binding the main chat to a provider out of its computer's scope: %d %s", r.Code, r.Body)
	}
	if err := s.PutSetting(context.Background(), ModelRecordKey("assistant"), ModelRecord{Binding: assistantwire.ModelBinding{Provider: "launcher.box", Model: "m1"}}); err != nil {
		t.Fatal(err)
	}
	p := purposeOf(t, s, "assistant")
	if p.MachineID != "server" || !strings.Contains(p.Status, "server") || slices.Contains(p.ProviderIDs, "launcher.box") {
		t.Fatalf("assistant purpose: machine %q status %q providers %v", p.MachineID, p.Status, p.ProviderIDs)
	}
}

// ownServiceHangs is a host whose machines never answer launchers.own_service before the call gives up.
type ownServiceHangs struct {
	*serviceHost
	onStart func()
}

func (h ownServiceHangs) Call(ctx context.Context, device, method string, params, out any) error {
	if method == DeviceLaunchersOwnService {
		if h.onStart != nil {
			h.onStart()
		}
		<-ctx.Done()
		return ctx.Err()
	}
	return h.serviceHost.Call(ctx, device, method, params, out)
}

// ownServiceFails answers launchers.own_service with a real node RPC error.
type ownServiceFails struct{ *serviceHost }

func (h ownServiceFails) Call(ctx context.Context, device, method string, params, out any) error {
	if method == DeviceLaunchersOwnService {
		return errors.New("node rpc failed")
	}
	return h.serviceHost.Call(ctx, device, method, params, out)
}

func TestPickerOwnServiceKeepsTheLastAnswerWhenTimeRunsOut(t *testing.T) {
	s, f := scopeService(t)
	s.host = ownServiceHangs{serviceHost: f}
	previous := proto.OwnServiceState{Agent: "claude", Known: true, Own: true, Via: "login"}
	s.ModelsConfigState().OwnMu.Lock()
	s.ModelsConfigState().Own = map[string]OwnSeen{"mac/claude": {St: previous, At: time.Now().Add(-2 * OwnServiceFresh)}}
	s.ModelsConfigState().OwnMu.Unlock()
	for _, tc := range []struct {
		name   string
		budget time.Duration
	}{
		{name: "deadline already expired", budget: -time.Second},
		{name: "shortened probe times out", budget: 50 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.WithValue(t.Context(), PickerDiscoveryDeadline{}, time.Now().Add(tc.budget))
			if got := s.OwnService(ctx, "mac", "claude"); got != previous {
				t.Fatalf("own service = %+v, want last answer %+v", got, previous)
			}
			if got, fresh := s.OwnServiceCached("mac", "claude"); got != previous || fresh {
				t.Fatalf("cached own service = %+v, fresh=%v, want the original stale answer", got, fresh)
			}
		})
	}
	current := proto.OwnServiceState{Agent: "claude", Known: true}
	f.mu.Lock()
	f.ownServices = map[string]proto.OwnServiceState{"mac/claude": current}
	f.mu.Unlock()
	s.host = f
	if got := s.OwnService(t.Context(), "mac", "claude"); got != current {
		t.Fatalf("own service after a successful probe = %+v, want %+v", got, current)
	}
	if got, fresh := s.OwnServiceCached("mac", "claude"); got != current || !fresh {
		t.Fatalf("updated own service = %+v, fresh=%v, want the new answer", got, fresh)
	}
}

func seedStaleOwnService(s *Component) (proto.OwnServiceState, time.Time) {
	previous := proto.OwnServiceState{Agent: "claude", Known: true, Own: true, Via: "login"}
	at := time.Now().Add(-2 * OwnServiceFresh)
	m := s.ModelsConfigState()
	m.OwnMu.Lock()
	m.Own = map[string]OwnSeen{"mac/claude": {St: previous, At: at}}
	m.OwnMu.Unlock()
	return previous, at
}

func requireOwnServiceUnchanged(t *testing.T, s *Component, want proto.OwnServiceState, wantAt time.Time) {
	t.Helper()
	m := s.ModelsConfigState()
	m.OwnMu.Lock()
	seen, ok := m.Own["mac/claude"]
	m.OwnMu.Unlock()
	if !ok || seen.St != want || !seen.At.Equal(wantAt) {
		t.Fatalf("cached own service = %+v, present=%v, want %+v at %v untouched", seen, ok, want, wantAt)
	}
	if got, fresh := s.OwnServiceCached("mac", "claude"); got != want || fresh {
		t.Fatalf("OwnServiceCached = %+v, fresh=%v, want the original stale answer", got, fresh)
	}
}

// Without a picker discovery deadline, the caller's own cancellation is still not a full probe timeout: it keeps the
// last answer and neither replaces nor renews it.
func TestOwnServiceCallerCancellationKeepsTheLastAnswer(t *testing.T) {
	for _, tc := range []struct {
		name          string
		context       func(context.Context) (context.Context, context.CancelFunc)
		cancelOnStart bool
	}{
		{
			name: "already cancelled",
			context: func(parent context.Context) (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithCancel(parent)
				cancel()
				return ctx, cancel
			},
		},
		{
			name: "cancelled while calling",
			context: func(parent context.Context) (context.Context, context.CancelFunc) {
				return context.WithCancel(parent)
			},
			cancelOnStart: true,
		},
		{
			name: "deadline while calling without picker discovery deadline",
			context: func(parent context.Context) (context.Context, context.CancelFunc) {
				return context.WithTimeout(parent, 50*time.Millisecond)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := scopeService(t)
			previous, at := seedStaleOwnService(s)
			ctx, cancel := tc.context(t.Context())
			defer cancel()
			host := ownServiceHangs{serviceHost: f}
			if tc.cancelOnStart {
				host.onStart = cancel
			}
			s.host = host

			if got := s.OwnService(ctx, "mac", "claude"); got != previous {
				t.Fatalf("own service = %+v, want last answer %+v", got, previous)
			}
			requireOwnServiceUnchanged(t, s, previous, at)
		})
	}
}

// A live caller whose node really fails still records unknown for the retry interval; only a caller giving up keeps
// the previous answer.
func TestOwnServiceActiveCallerRPCErrorStillCachesUnknown(t *testing.T) {
	s, f := scopeService(t)
	previous, _ := seedStaleOwnService(s)
	s.host = ownServiceFails{serviceHost: f}

	got := s.OwnService(t.Context(), "mac", "claude")
	if got == previous || got.Known || got.Agent != "claude" {
		t.Fatalf("own service = %+v, want unknown for claude", got)
	}
	cached, fresh := s.OwnServiceCached("mac", "claude")
	if !fresh || cached.Known || cached.Agent != "claude" {
		t.Fatalf("cached own service = %+v, fresh=%v, want fresh unknown", cached, fresh)
	}
}

const errScopeUnknownMachineKey = "assistant-models_launchers.err_scope_unknown_machine"

func scopeMessageKey(t *testing.T, err error) string {
	t.Helper()
	var msg *i18n.Message
	if !errors.As(err, &msg) {
		t.Fatalf("want an i18n.Message, got %T: %v", err, err)
	}
	return msg.Key
}

func scopeDeviceList(ids ...string) []assistantwire.Device {
	out := make([]assistantwire.Device, 0, len(ids))
	for _, id := range ids {
		out = append(out, assistantwire.Device{ID: id, Name: id, Online: true, Reachable: true})
	}
	return out
}

// A computer whose entry the hub no longer lists can still be removed: nil, "" and whitespace values are deletions,
// so the device-existence check must not block them. Non-empty values remain writes and stay checked.
func TestScopeCheckClearsEntriesForMachinesOutsideInventory(t *testing.T) {
	s, f := scopeService(t)
	f.devices = scopeDeviceList("server", "mac", "work")
	gone := "retired-pc"
	strPtr := func(v string) *string { return &v }

	clearCases := map[string]scopeInput{
		"machine_base_urls nil":         {MachineBaseURLs: map[string]*string{gone: nil}},
		"machine_base_urls empty":       {MachineBaseURLs: map[string]*string{gone: strPtr("")}},
		"machine_base_urls whitespace":  {MachineBaseURLs: map[string]*string{gone: strPtr(" \t\n")}},
		"machine_keys nil":              {MachineKeys: map[string]*string{gone: nil}},
		"machine_keys empty":            {MachineKeys: map[string]*string{gone: strPtr("")}},
		"machine_keys whitespace":       {MachineKeys: map[string]*string{gone: strPtr("  ")}},
		"machine_key_references nil":    {MachineKeyReferences: map[string]*string{gone: nil}},
		"machine_key_references empty":  {MachineKeyReferences: map[string]*string{gone: strPtr("")}},
		"machine_key_references spaces": {MachineKeyReferences: map[string]*string{gone: strPtr("\t")}},
		"all three maps cleared together": {
			MachineBaseURLs:      map[string]*string{gone: strPtr("")},
			MachineKeys:          map[string]*string{gone: strPtr("")},
			MachineKeyReferences: map[string]*string{gone: strPtr("")},
		},
		"known machine base url cleared": {MachineBaseURLs: map[string]*string{"mac": strPtr("")}},
	}
	for name, in := range clearCases {
		t.Run(name, func(t *testing.T) {
			if err := s.checkScope(context.Background(), in); err != nil {
				t.Fatalf("a clearing value for %q was refused: %v", gone, err)
			}
		})
	}

	writeCases := map[string]scopeInput{
		"machine_base_urls":      {MachineBaseURLs: map[string]*string{gone: strPtr("https://gw.example.com")}},
		"machine_keys":           {MachineKeys: map[string]*string{gone: strPtr("sk-test-retired-000000")}},
		"machine_key_references": {MachineKeyReferences: map[string]*string{gone: strPtr("exv://Example/item/x")}},
		"mixed maps one write": {
			MachineBaseURLs:      map[string]*string{gone: strPtr("")},
			MachineKeys:          map[string]*string{gone: strPtr("sk-test-retired-000000")},
			MachineKeyReferences: map[string]*string{"mac": strPtr("")},
		},
		"scope_machines": {ScopeMachines: &[]string{gone}},
	}
	for name, in := range writeCases {
		t.Run(name, func(t *testing.T) {
			err := s.checkScope(context.Background(), in)
			if err == nil {
				t.Fatalf("a non-empty write for %q was accepted", gone)
			}
			if key := scopeMessageKey(t, err); key != errScopeUnknownMachineKey {
				t.Fatalf("error key = %q, want %q", key, errScopeUnknownMachineKey)
			}
		})
	}
}

// The endpoint path the clients use: after a computer leaves the inventory, PUT explicit empty strings to drop its
// per-computer Base URL, including an id never stored (idempotent), while a new non-empty override is still refused.
func TestMachineBaseURLsRemovalAfterComputerLeavesInventory(t *testing.T) {
	s, f := scopeService(t)
	addProviderM7(t, s, `{"name":"gate","base_url":"https://gw.example.com","model":"m1","api_key":"sk-test-gate-00000",`+
		`"machine_base_urls":{"mac":"https://mac-gw.example.com","work":"https://work-gw.example.com"}}`)
	f.devices = scopeDeviceList("server")

	// Clear every stored override, with a whitespace value and an id that never existed: all deletions must apply.
	body := `{"base_url":"https://gw.example.com","model":"m1",` +
		`"machine_base_urls":{"mac":"","work":"   ","retired-pc":""}}`
	if r := request(s, "PUT", "/api/v1/launchers/gate", body); r.Code != http.StatusOK {
		t.Fatalf("clear removed machines: %d %s", r.Code, r.Body)
	}
	l, _ := s.ManagedNamed(context.Background(), "gate")
	if len(l.MachineBaseURLs) != 0 {
		t.Fatalf("cleared overrides remain: %+v", l.MachineBaseURLs)
	}

	// Repeating the same deletions is idempotent.
	if r := request(s, "PUT", "/api/v1/launchers/gate", body); r.Code != http.StatusOK {
		t.Fatalf("repeat clear: %d %s", r.Code, r.Body)
	}

	// A non-empty override for a machine outside the inventory stays a 400 with the unknown-machine key.
	if r := request(s, "PUT", "/api/v1/launchers/gate",
		`{"base_url":"https://gw.example.com","model":"m1","machine_base_urls":{"mac":"https://mac-gw.example.com"}}`); r.Code != http.StatusBadRequest {
		t.Fatalf("write to removed machine: %d %s", r.Code, r.Body)
	}

	// Writes for a computer still listed keep working.
	if r := request(s, "PUT", "/api/v1/launchers/gate",
		`{"base_url":"https://gw.example.com","model":"m1","machine_base_urls":{"server":"https://server-gw.example.com"}}`); r.Code != http.StatusOK {
		t.Fatalf("write to known machine: %d %s", r.Code, r.Body)
	}
	l, _ = s.ManagedNamed(context.Background(), "gate")
	if got := l.MachineBaseURLs["server"]; got != "https://server-gw.example.com" {
		t.Fatalf("server override = %q, want its URL", got)
	}
}

// Removing a per-computer key for a computer that left the inventory succeeds and drops the stored row; a new key for
// that computer is still refused by the same device-existence check.
func TestMachineKeyRemovalAfterComputerLeavesInventory(t *testing.T) {
	s, f := scopeService(t)
	addProviderM7(t, s, `{"name":"anchor","base_url":"https://gw.example.com","model":"m1","api_key":"sk-test-anchor-000"}`)
	addProviderM7(t, s, `{"name":"gw","base_url":"https://gw.example.com","model":"m1","api_key":"sk-test-main-00000","own_service":"use"}`)
	if r := request(s, "PUT", "/api/v1/launchers/gw",
		`{"base_url":"https://gw.example.com","model":"m1","machine_keys":{"mac":"sk-test-mac-000000"}}`); r.Code != http.StatusOK {
		t.Fatalf("set mac key: %d %s", r.Code, r.Body)
	}
	f.devices = scopeDeviceList("server")

	if r := request(s, "PUT", "/api/v1/launchers/gw",
		`{"base_url":"https://gw.example.com","model":"m1","machine_keys":{"mac":""}}`); r.Code != http.StatusOK {
		t.Fatalf("remove key of removed machine: %d %s", r.Code, r.Body)
	}
	keys, err := s.ReadMachineKeys(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		if k.Launcher == "gw" && k.Machine == "mac" {
			t.Fatalf("mac's stored key survived removal: %+v", k)
		}
	}

	if r := request(s, "PUT", "/api/v1/launchers/gw",
		`{"base_url":"https://gw.example.com","model":"m1","machine_keys":{"mac":"sk-test-new-mac-00000"}}`); r.Code != http.StatusBadRequest {
		t.Fatalf("new key for removed machine: %d %s", r.Code, r.Body)
	}
}

// Across generated maps, the check refuses exactly when a non-empty entry names a machine the inventory lacks;
// nil/blank values for unknown ids are deletions and never block. Bounded by rapid's default iteration count.
func TestScopeCheckMachineMapValuesProperty(t *testing.T) {
	s, f := scopeService(t)
	f.devices = scopeDeviceList("server", "mac")
	known := map[string]bool{"server": true, "mac": true}
	ids := []string{"server", "mac", "gone", "retired"}
	baseValues := []*string{nil, ptr(""), ptr("   "), ptr("https://gw.example.com")}
	secretValues := []*string{nil, ptr(""), ptr("  "), ptr("sk-test-000000")}

	rapid.Check(t, func(rt *rapid.T) {
		in := scopeInput{
			MachineBaseURLs:      map[string]*string{},
			MachineKeys:          map[string]*string{},
			MachineKeyReferences: map[string]*string{},
		}
		wantRefusal := false
		for _, id := range ids {
			if !rapid.Bool().Draw(rt, "include-base-url") {
				continue
			}
			v := rapid.SampledFrom(baseValues).Draw(rt, "base-url-value")
			in.MachineBaseURLs[id] = v
			if !known[id] && keyGiven(v) {
				wantRefusal = true
			}
		}
		for _, id := range ids {
			if !rapid.Bool().Draw(rt, "include-machine-key") {
				continue
			}
			v := rapid.SampledFrom(secretValues).Draw(rt, "machine-key-value")
			in.MachineKeys[id] = v
			if !known[id] && keyGiven(v) {
				wantRefusal = true
			}
		}
		for _, id := range ids {
			if !rapid.Bool().Draw(rt, "include-key-reference") {
				continue
			}
			v := rapid.SampledFrom(secretValues).Draw(rt, "key-reference-value")
			in.MachineKeyReferences[id] = v
			if !known[id] && keyGiven(v) {
				wantRefusal = true
			}
		}

		err := s.checkScope(context.Background(), in)
		if wantRefusal {
			if err == nil || scopeMessageKey(t, err) != errScopeUnknownMachineKey {
				t.Fatalf("want unknown-machine refusal, got %v", err)
			}
			return
		}
		if err != nil {
			t.Fatalf("deletion/known-only input refused: %v (input %+v)", err, in)
		}
	})
}
