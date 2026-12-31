package swarmhttptest_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub"
	"github.com/nwverse/persona/server/internal/hub/updateprogram/upgradetest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/update"
)

const (
	fleetManager = "lookup"
	fleetBus     = "jb_lookup_test_manager"
	fleetOwner   = "lookup-test-owner"
	fleetReader  = "pext_lookup-test-reader"
)

// The non-default manager owns box. Its lookup rows are independent of the lists it publishes.
type fleetFixture struct {
	url     string
	peer    *rpc.Peer
	lookups atomic.Int32
	started atomic.Pointer[proto.Session] // what a start is answered with (start)
	resyncs chan json.RawMessage
}

func fleetDatabase(t *testing.T) string {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	dsn, drop, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	if dsn == base {
		t.Skip("requires a disposable Hub database")
	}
	store, err := db.Open(t.Context(), dsn, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	sum := sha256.Sum256([]byte(fleetBus))
	manager := db.BusIdentity{ID: fleetManager, Role: bus.RoleManager, Name: fleetManager}
	if err := store.SaveBusIdentity(t.Context(), manager, hex.EncodeToString(sum[:])); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(t.Context(), "managers.machines", map[string]string{"other": assistantwire.AssistantID}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(t.Context(), "sessions.deleted", map[string]time.Time{"box/removed": time.Unix(100, 0).UTC()}); err != nil {
		t.Fatal(err)
	}
	return dsn
}

func newFleetFixture(t *testing.T, rows ...proto.Session) *fleetFixture {
	t.Helper()
	home, addr := t.TempDir(), upgradetest.Address(t)
	config, err := json.Marshal(map[string]any{
		"listen": addr, "database_url": fleetDatabase(t), "token": fleetOwner, "devices_owner": fleetManager,
		"assistant": map[string]bool{"external": true},
		"machines": []map[string]string{
			{"id": "box", "name": "Box", "kind": "local"},
			{"id": "other", "name": "Other", "kind": "link"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "hub.json"), config, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_HOME", home)
	t.Setenv("PERSONA_DATABASE_URL", "")
	t.Setenv("PERSONA_LISTEN", "")
	runCtx := t.Context()
	done := make(chan error, 1)
	go func() { done <- hub.Run(runCtx, update.Build{Version: "v0.0.0-test"}) }()
	t.Cleanup(func() {
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Hub stopped with an error: %v", err)
			}
		case <-time.After(20 * time.Second):
			t.Error("Hub did not stop")
		}
	})

	f := &fleetFixture{url: "http://" + addr, resyncs: make(chan json.RawMessage, 2)}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	ws, err := bus.Dial(ctx, f.url, fleetBus, nil)
	for err != nil {
		select {
		case stopped := <-done:
			done <- stopped
			t.Fatalf("Hub stopped during startup: %v", stopped)
		case <-ctx.Done():
			t.Fatalf("connect manager: %v", err)
		case <-tick.C:
			ws, err = bus.Dial(ctx, f.url, fleetBus, nil)
		}
	}
	conn := bus.NewConn(runCtx, ws)
	f.peer = rpc.New("manager", conn)
	f.peer.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case extwire.MethodAuthorize:
			return extwire.Authorized{OK: true, Extension: "reader", Owner: extwire.OwnerThirdParty, Scopes: []string{extwire.ScopeAgentsRead}}, nil
		case assistantwire.MethodFleetSessionLookup:
			var p assistantwire.FleetSessionLookupParams
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			f.lookups.Add(1)
			if p.SessionID == "legacy" {
				return nil, &rpc.Error{Code: bus.CodeUnknownMethod, Message: method}
			}
			for _, row := range rows {
				if row.MachineID == string(p.MachineID) && row.SessionID == string(p.SessionID) {
					return assistantwire.FleetSessionLookupResult{Found: true, Session: &row, Archived: row.Archived}, nil
				}
			}
			return assistantwire.FleetSessionLookupResult{}, nil
		case assistantwire.MethodHTTP:
			body, err := json.Marshal(map[string]any{"session": f.started.Load()})
			return assistantwire.HTTPResponse{Status: http.StatusOK, Body: body}, err
		}
		return struct{}{}, nil
	}
	f.peer.OnEvent = func(event string, raw json.RawMessage) {
		if event == assistantwire.EventFleetSessionsResync {
			select {
			case f.resyncs <- raw:
			default:
				t.Error("too many pending resyncs")
			}
		}
	}
	var manager sync.WaitGroup
	manager.Go(func() { _ = f.peer.Serve(runCtx, conn) })
	t.Cleanup(func() {
		_ = ws.CloseNow()
		manager.Wait()
	})
	if err := f.peer.Call(ctx, assistantwire.MethodHello, map[string]string{"id": fleetManager}, nil); err != nil {
		t.Fatal(err)
	}
	f.send(t, devicewire.EventState, devicewire.States{Machines: []devicewire.State{{
		Connected: true, ConnectedAt: time.Now().UTC(), Machine: proto.Machine{ID: "box", Name: "Box", Online: true},
	}}})
	f.wantResyncs(t, 0)
	return f
}

func (f *fleetFixture) send(t *testing.T, event string, params any) {
	t.Helper()
	if err := f.peer.Notify(event, params); err != nil {
		t.Fatal(err)
	}
}

// wantResyncs checks the requests since the previous call. Exact reads send their request asynchronously.
func (f *fleetFixture) wantResyncs(t *testing.T, want int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for range want {
		select {
		case raw := <-f.resyncs:
			var p assistantwire.FleetSessionsResync
			if err := json.Unmarshal(raw, &p); err != nil || p.MachineID != "box" {
				t.Fatalf("unexpected resync: %s", raw)
			}
		case <-ctx.Done():
			t.Fatal("missing resync for box")
		}
	}
	// Both peers process events in order. Ping drains prior events in both directions.
	if err := f.peer.Call(ctx, bus.MethodPing, nil, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case raw := <-f.resyncs:
		t.Fatalf("extra resync: %s", raw)
	default:
	}
}

func (f *fleetFixture) sessions(t *testing.T, token, query string, wantStatus int) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	return f.request(ctx, t, token, http.MethodGet, "/api/v1/sessions?"+query, wantStatus)
}

// start has the manager answer a start with row, which no list has.
func (f *fleetFixture) start(t *testing.T, row proto.Session) {
	t.Helper()
	f.started.Store(&row)
	f.request(t.Context(), t, fleetOwner, http.MethodPost, "/api/v1/assistant/conversations?manager="+fleetManager, http.StatusOK)
}

func (f *fleetFixture) request(ctx context.Context, t *testing.T, token, method, path string, wantStatus int) []byte {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, method, f.url+path, strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Persona-Client", "cli/dev")
	req.Header.Set("X-Persona-Client-Protocol", strconv.Itoa(proto.MinClientProtocol))
	req.Header.Set("X-Persona-Min-Hub-Protocol", strconv.Itoa(proto.Protocol))
	req.Header.Set("X-Persona-App-Build", strconv.Itoa(max(1, proto.MinAppBuild)))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != wantStatus {
		t.Fatalf("%s: want HTTP %d, got %s %s", path, wantStatus, resp.Status, raw)
	}
	return raw
}

func (f *fleetFixture) page(t *testing.T, token, query string, want int) proto.Session {
	t.Helper()
	raw := f.sessions(t, token, "machine_id=box&"+query, http.StatusOK)
	var page struct {
		Sessions []proto.Session
		Total    int
		Revision string
	}
	if json.Unmarshal(raw, &page) != nil || page.Revision == "" ||
		page.Sessions == nil || page.Total != want || len(page.Sessions) != want {
		t.Fatalf("%s: want a page of %d, got %s", query, want, raw)
	}
	if want == 0 {
		return proto.Session{}
	}
	return page.Sessions[0]
}
