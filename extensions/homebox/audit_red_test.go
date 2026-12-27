package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type countingHub struct {
	mu     sync.Mutex
	calls  int
	lastUI string
	inval  chan string
}

func (h *countingHub) Invalidate(ui string) error {
	h.mu.Lock()
	h.calls++
	h.lastUI = ui
	if h.inval != nil {
		select {
		case h.inval <- ui:
		default:
		}
	}
	h.mu.Unlock()
	return nil
}

func (h *countingHub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.calls
}

func waitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func waitHubCount(t *testing.T, h *countingHub, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if h.count() == want {
			return
		}
		select {
		case <-h.inval:
		case <-time.After(10 * time.Millisecond):
		}
	}
	if got := h.count(); got != want {
		t.Fatalf("hub invalidations=%d, want %d", got, want)
	}
}

// gatedWriteServer returns a Homebox-like server whose POST /entities blocks
// until release is closed and records how many creates arrived.
func gatedWriteServer(t *testing.T, status int, body string) (srv *httptest.Server, entered, release, finished chan struct{}, creates *atomic.Int64) {
	t.Helper()
	entered = make(chan struct{})
	release = make(chan struct{})
	finished = make(chan struct{})
	var n atomic.Int64
	creates = &n
	var once sync.Once
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/entities" || r.Method != http.MethodPost {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		creates.Add(1)
		once.Do(func() { close(entered) })
		<-release
		w.Header().Set("Content-Type", "application/json")
		if status == http.StatusNoContent {
			w.WriteHeader(http.StatusNoContent)
		} else {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
		close(finished)
	}))
	t.Cleanup(srv.Close)
	return
}

const redCreateArgs = `{"entity_type_id":"` + typeID + `","location_id":"` + locationID + `","name":"Spare reader","quantity":1}`

// R1: distinct request ids must run concurrently; the old global mutex across
// the whole network write serializes unrelated requests.
func TestAuditIndependentIDsRunConcurrently(t *testing.T) {
	dir := t.TempDir()
	s, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })

	leaderDone := make(chan struct{})
	go func() {
		defer close(leaderDone)
		_, _ = s.commit("leader-id", "leader-key", func() (string, error) {
			close(started)
			<-release
			return "leader", nil
		})
	}()
	waitSignal(t, started, "leader start")

	done := make(chan string, 1)
	go func() {
		text, err := s.commit("other-id", "other-key", func() (string, error) { return "other", nil })
		if err != nil {
			done <- "ERR:" + err.Error()
			return
		}
		done <- text
	}()
	select {
	case got := <-done:
		if got != "other" {
			t.Fatalf("independent id result=%q, want other", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("independent request id was blocked by the in-flight leader")
	}
	releaseOnce.Do(func() { close(release) })
	waitSignal(t, leaderDone, "leader finish")
}

// R3: a done-cache replay must not record sync or invalidate the hub again.
func TestAuditReplayDoesNotRepeatSideEffects(t *testing.T) {
	srv, _, release, _, _ := gatedWriteServer(t, http.StatusCreated, `{"id":"523e4567-e89b-42d3-a456-426614174000","name":"Spare reader"}`)
	close(release)
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	hub := &countingHub{inval: make(chan string, 8)}
	a.hub = hub

	for i := range 2 {
		if _, err := a.doAction(context.Background(), "replay-id", "homebox_create_item", []byte(redCreateArgs)); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	if got := hub.count(); got != 1 {
		t.Fatalf("hub invalidations=%d, want exactly 1 (replay must not repeat)", got)
	}
}

// R2: cancelling the leader's wait must not lose the write success side effects
// when the detached write completes; waiters/replays trigger them zero times.
func TestAuditLeaderCancelKeepsWriteSideEffects(t *testing.T) {
	srv, entered, release, finished, creates := gatedWriteServer(t, http.StatusCreated, `{"id":"523e4567-e89b-42d3-a456-426614174000","name":"Spare reader"}`)
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	hub := &countingHub{inval: make(chan string, 8)}
	a.hub = hub

	ctx, cancel := context.WithCancel(context.Background())
	leaderErr := make(chan error, 1)
	go func() {
		_, err := a.doAction(ctx, "cancel-id", "homebox_create_item", []byte(redCreateArgs))
		leaderErr <- err
	}()
	waitSignal(t, entered, "POST entered")
	cancel()
	close(release)
	waitSignal(t, finished, "server finished")
	if got := creates.Load(); got != 1 {
		t.Fatalf("creates=%d, want 1", got)
	}
	waitHubCount(t, hub, 1)
	if _, ok := a.status()["last_sync"]; !ok {
		t.Fatal("successful detached write did not record last_sync")
	}
	// Replay after the detached completion is a done-cache hit: no extra effect.
	if _, err := a.doAction(context.Background(), "cancel-id", "homebox_create_item", []byte(redCreateArgs)); err != nil {
		t.Fatalf("replay: %v", err)
	}
	if got := hub.count(); got != 1 {
		t.Fatalf("replay invalidated hub again: %d calls", got)
	}
	<-leaderErr
}

// R4: read endpoints must fail closed on an empty/blank/null 200 body.
func TestAuditReadEmptyOrNullBodyRejected(t *testing.T) {
	for _, body := range []string{"null", "   ", ""} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(body))
		}))
		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
		_, err := a.callTool(context.Background(), "homebox_search", json.RawMessage(`{}`))
		srv.Close()
		if err == nil {
			t.Fatalf("body %q was accepted as a valid read response", body)
		}
	}
}

// R5: a write endpoint may answer 204 with no body.
func TestAuditWriteAllowsEmpty204(t *testing.T) {
	srv, _, release, _, _ := gatedWriteServer(t, http.StatusNoContent, "")
	close(release)
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	if _, err := a.doAction(context.Background(), "empty204-id", "homebox_create_item", []byte(redCreateArgs)); err != nil {
		t.Fatalf("empty 204 write rejected: %v", err)
	}
}

// R6: cancelling the request preserves context.Canceled in the returned chain.
func TestAuditCancelChainPreserved(t *testing.T) {
	entered := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
	}))
	defer srv.Close()
	c := newClient(srv.URL, testToken)
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := c.entities(ctx, "q", 1)
		errCh <- err
	}()
	waitSignal(t, entered, "request entered")
	cancel()
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error chain does not contain context.Canceled: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("request did not return after cancel")
	}
}

// R7: arguments must use exact top-level keys; case folds and duplicates rejected.
func TestAuditStrictArgumentKeys(t *testing.T) {
	a := &app{client: newClient("https://example.invalid", testToken), receipts: newWriteStore("")}
	bad := []string{
		`{"entity_type_id":"` + typeID + `","location_id":"` + locationID + `","Name":"x","quantity":1}`,
		`{"entity_type_id":"` + typeID + `","location_id":"` + locationID + `","name":"a","name":"b","quantity":1}`,
		`{"entity_type_id":"` + typeID + `","location_id":"` + locationID + `","name":"x","quantity":1,"unknown":1}`,
	}
	for _, inner := range bad {
		env, _ := json.Marshal(map[string]any{"name": "homebox_create_item", "args": json.RawMessage(inner)})
		if _, err := a.connector(context.Background(), "actions.describe", env); err == nil {
			t.Fatalf("accepted non-exact/ambiguous arguments: %s", inner)
		}
	}
}

// R8: an overlong UI draft id must not produce a request id past 128 bytes and
// brick the receipt file on reopen.
func TestAuditLongDraftIDDoesNotBrickStore(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{client: newClient("https://example.invalid", testToken), receipts: store}
	state := ext.EncodeState(pageState{
		Mode: "review-create", EntityTypeID: typeID, LocationID: locationID,
		Name: "x", Quantity: 1, DraftID: strings.Repeat("d", 128),
	})
	_, _ = a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "confirm-create", State: state,
	}})
	if _, err := openWriteStore(dir); err != nil {
		t.Fatalf("receipt store was bricked by overlong draft id: %v", err)
	}
}

// R9: page state caps the accumulated inventory page.
func TestAuditPageStateCapsPage(t *testing.T) {
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(pageState{Page: 100})}}); err == nil {
		t.Fatal("accepted an inventory page past the hard cap")
	}
}

// R10: hitting the 250-row cap discloses truncation in the section footer.
func TestAuditTruncationFooter(t *testing.T) {
	f := newMoreHomebox(t, 300)
	v, err := f.app().page(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Page: 9})
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Sections[0].Items) != 250 {
		t.Fatalf("items=%d, want 250", len(v.Sections[0].Items))
	}
	if v.Sections[0].Footer == "" {
		t.Fatal("truncated inventory list has no footer notice")
	}
}

// R11: replacing/clearing credentials drops the previous client, and a typed-nil
// hub pointer must not panic when the write succeeds.
func TestAuditInitClearsAndNormalizesHub(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/entities" && r.Method == http.MethodPost {
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"523e4567-e89b-42d3-a456-426614174000","name":"x"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	dir := t.TempDir()
	a := newApp()
	info := wire.ExtensionInfo{DataDir: dir}
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Extension: &info,
		Config:    json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, srv.URL)),
		Secrets:   map[string]string{"api_token": testToken},
	}}
	var nilHub *ext.Hub
	if _, err := a.init(context.Background(), in, nilHub); err != nil {
		t.Fatal(err)
	}
	if _, err := a.doAction(context.Background(), "typed-nil-hub", "homebox_create_item", []byte(redCreateArgs)); err != nil {
		t.Fatalf("write with typed-nil hub panicked or failed: %v", err)
	}

	// Clearing both settings must drop the old configured client.
	in2 := &ext.Init{InitializeParams: wire.InitializeParams{Extension: &info, Config: json.RawMessage(`{}`)}}
	if _, err := a.init(context.Background(), in2, nil); err != nil {
		t.Fatal(err)
	}
	if got := a.status()["state"]; got != "not_configured" {
		t.Fatalf("state=%v after clearing credentials, want not_configured", got)
	}
}

// R12: status output must not echo a token embedded in a stored error.
func TestAuditStatusRedactsToken(t *testing.T) {
	a := newApp()
	c := newClient("https://homebox.example", testToken)
	a.client = c
	a.record(c, errors.New("failure for token "+testToken))
	out := a.status()
	msg, _ := out["error"].(string)
	if strings.Contains(msg, testToken) {
		t.Fatalf("status leaked token: %q", msg)
	}
}

// R13: receipt file loading rejects unknown fields and symlinks.
func TestAuditOpenStoreRejectsUnknownAndSymlink(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	store.entries["id1"] = writeReceipt{Key: "k", Status: "done", Text: "t"}
	if err := store.write(); err != nil {
		t.Fatal(err)
	}
	// Add an unknown field to the single receipt object.
	raw := `{"id1":{"key":"k","status":"done","text":"t","mystery":1}}`
	if err := os.WriteFile(store.path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("accepted receipt with unknown field")
	}

	// A symlinked receipt file must be refused.
	real := filepath.Join(dir, "real.json")
	if err := os.WriteFile(real, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(store.path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, store.path); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("accepted symlinked receipt file")
	}
}
