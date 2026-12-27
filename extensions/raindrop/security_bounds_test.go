package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func auditInit(dir, token string) *ext.Init {
	return &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config:    json.RawMessage(`{"default_collection":"0"}`),
			Secrets:   map[string]string{"access_token": token},
			Extension: &wire.ExtensionInfo{ID: connectorID, Version: about.Version, DataDir: dir},
		},
	}
}

func auditRequest(action string, state pageState, values map[string]string) *ext.UIRequest {
	return &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: action,
		State: ext.EncodeState(state), Values: values,
	}}
}

func TestHardeningReadStateDraftAndPageBounds(t *testing.T) {
	a := newApp()
	longDraft := strings.Repeat("d", 126) // "ui:" prefix would make the receipt id 129 bytes
	if _, err := a.readState(auditRequest("", pageState{Mode: "form", DraftID: longDraft}, nil)); err == nil {
		t.Fatal("readState accepted a DraftID that overflows the 128-byte receipt id")
	}
	if _, err := a.readState(auditRequest("", pageState{Mode: "list", Pages: searchPagesMost}, nil)); err == nil {
		t.Fatalf("readState accepted Pages=%d beyond the hard page cap %d", searchPagesMost, searchPagesMost-1)
	}
}

func auditCollectionsServer(t *testing.T, n int, count int) *httptest.Server {
	t.Helper()
	items := make([]collection, n)
	for i := range items {
		items[i] = collection{ID: int64(1000 + i), Title: fmt.Sprintf("Col %03d", i)}
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/rest/v1/collections":
			_ = json.NewEncoder(w).Encode(map[string]any{"result": true, "items": items})
		case "/rest/v1/collections/childrens":
			_ = json.NewEncoder(w).Encode(map[string]any{"result": true, "items": []collection{}})
		case "/rest/v1/raindrops/0":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": true, "count": count, "page": 0,
				"items": []raindrop{{ID: 1, Title: "x", Link: "https://example.com/x"}},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

func TestHardeningSaveViewChoicesCapAndPreserveSelection(t *testing.T) {
	srv := auditCollectionsServer(t, 120, 0)
	defer srv.Close()
	a := &app{api: newAPIClient(srv.URL, syntheticToken), receipts: newSaveStore("")}
	selected := int64(1119) // last collection, beyond the first page of options
	v, err := a.saveView(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}},
		pageState{Mode: "form", Save: saveArgs{CollectionID: selected}})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("CheckView: %v", err)
	}
	var field *wire.Component
	for i := range v.Sections[0].Items {
		if v.Sections[0].Items[i].Kind == "choice" && v.Sections[0].Items[i].Name == "collection" {
			field = &v.Sections[0].Items[i]
		}
	}
	if field == nil {
		t.Fatal("collection choice field missing")
	}
	if len(field.Choices) > wire.MultiChoicesMost {
		t.Fatalf("save form exposes %d choices, want at most %d", len(field.Choices), wire.MultiChoicesMost)
	}
	found := false
	for _, c := range field.Choices {
		if c.Value == fmt.Sprint(selected) {
			found = true
		}
	}
	if !found {
		t.Fatalf("selected collection %d was dropped when choices were truncated", selected)
	}
}

func TestHardeningStrictArgsRejectDuplicateAndFoldedKeys(t *testing.T) {
	a := newFakeRaindrop(t).app()
	bad := map[string]string{
		"search duplicate": `{"query":"go","query":"rust"}`,
		"search folded":    `{"query":"go","Query":"rust"}`,
		"read duplicate":   `{"id":"9007199254740993","ID":"1"}`,
	}
	for name, raw := range bad {
		tool := "raindrop_search"
		if name == "read duplicate" {
			tool = "raindrop_read"
		}
		if _, err := a.callTool(t.Context(), tool, json.RawMessage(raw)); err == nil {
			t.Fatalf("%s accepted duplicate/folded keys: %s", name, raw)
		}
	}
	// Connector envelope must reject duplicate top-level keys too.
	if _, err := a.connector(t.Context(), "status", json.RawMessage(`{"contribution":"raindrop","contribution":"raindrop"}`)); err == nil {
		t.Fatal("connector accepted duplicate envelope key")
	}
}

func TestHardeningInitTypedNilHubAndEmptyReinitClearsState(t *testing.T) {
	f := newFakeRaindrop(t)
	a := newApp()
	dir := t.TempDir()
	if _, err := a.init(t.Context(), auditInit(dir, syntheticToken), nil); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	a.lastErr = errBadToken
	a.mu.Unlock()
	// Re-initialising without credentials must clear stale error/state.
	if _, err := a.init(t.Context(), auditInit(dir, ""), nil); err != nil {
		t.Fatal(err)
	}
	st := a.status()
	if st["state"] != "not_configured" || st["error"] != nil {
		t.Fatalf("empty re-init kept stale credential state: %v", st)
	}
	// A typed-nil *ext.Hub must not be stored in the notifier interface.
	if a.hub != nil {
		t.Fatal("init stored typed-nil (*ext.Hub)(nil) in hubNotifier")
	}
	// A successful write must not panic through the typed-nil hub.
	a.mu.Lock()
	a.api = newAPIClient(f.server.URL, syntheticToken)
	a.mu.Unlock()
	item, err := a.saveOnce(t.Context(), "typed-nil-hub-audit", json.RawMessage(`{"url":"https://example.com/ok"}`))
	if err != nil || item.ID != 501 {
		t.Fatalf("save after nil-hub init: item=%+v err=%v", item, err)
	}
}

func TestHardeningConcurrentInitCallsAndStatusRace(t *testing.T) {
	f := newFakeRaindrop(t)
	a := f.app()
	dir := t.TempDir()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(4)
		go func(idx int) {
			defer wg.Done()
			_, _ = a.init(t.Context(), auditInit(dir, ""), nil)
			a.mu.Lock()
			a.api = newAPIClient(f.server.URL, syntheticToken)
			a.mu.Unlock()
			_ = idx
		}(i)
		go func() { defer wg.Done(); _ = a.status() }()
		go func() {
			defer wg.Done()
			_, _ = a.callTool(t.Context(), "raindrop_search", json.RawMessage(`{"query":"go"}`))
		}()
		go func() {
			defer wg.Done()
			_, _ = a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "list"})
		}()
	}
	wg.Wait()
}

func TestHardeningStoreUnrelatedRequestsRunConcurrently(t *testing.T) {
	s, err := openSaveStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	entered1 := make(chan struct{})
	entered2 := make(chan struct{})
	release := make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, err := s.commit(ctx, "req-A", "k-A", func(context.Context) (raindrop, error) {
			close(entered1)
			select {
			case <-release:
				return raindrop{ID: 1, Link: "https://example.com/a"}, nil
			case <-ctx.Done():
				return raindrop{}, ctx.Err()
			}
		})
		if err != nil {
			t.Errorf("A: %v", err)
		}
	}()
	<-entered1
	go func() {
		defer wg.Done()
		_, err := s.commit(ctx, "req-B", "k-B", func(context.Context) (raindrop, error) {
			close(entered2)
			return raindrop{ID: 2, Link: "https://example.com/b"}, nil
		})
		if err != nil {
			t.Errorf("B: %v", err)
		}
	}()
	select {
	case <-entered2:
	case <-time.After(2 * time.Second):
		close(release)
		wg.Wait()
		t.Fatal("unrelated request B was blocked by in-flight request A (coarse store lock)")
	}
	close(release)
	wg.Wait()
}

func TestHardeningStorePanicIsContained(t *testing.T) {
	s, err := openSaveStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	panicked := false
	func() {
		defer func() {
			if r := recover(); r != nil {
				panicked = true
			}
		}()
		_, err = s.commit(context.Background(), "panic-1", "k", func(context.Context) (raindrop, error) { panic("boom") })
	}()
	if panicked {
		t.Fatal("panic escaped commit instead of being contained")
	}
	if err == nil {
		t.Fatal("panic should surface as an unknown-outcome error")
	}
	// Pending receipt remains so a retry cannot duplicate the external write.
	_, err = s.commit(context.Background(), "panic-1", "k", func(context.Context) (raindrop, error) {
		t.Fatal("retry re-ran the write after a panic")
		return raindrop{}, nil
	})
	if err == nil || !strings.Contains(err.Error(), "check Raindrop") {
		t.Fatalf("pending receipt not preserved after panic: %v", err)
	}
}

func TestHardeningStorePhaseTwoFailureRollsBackToPending(t *testing.T) {
	dir := t.TempDir()
	s, err := openSaveStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.commit(context.Background(), "rb-1", "k-rb", func(context.Context) (raindrop, error) {
		// Force the second atomic replace to fail deterministically: turn the
		// destination file into a directory after the pending write.
		if err := os.Remove(s.path); err != nil {
			return raindrop{}, err
		}
		if err := os.Mkdir(s.path, 0o700); err != nil {
			return raindrop{}, err
		}
		return raindrop{ID: 7, Link: "https://example.com/done"}, nil
	})
	if err == nil || !strings.Contains(err.Error(), "may have been saved") {
		t.Fatalf("expected phase-2 persist failure, got %v", err)
	}
	s.mu.Lock()
	got := s.entries["rb-1"]
	s.mu.Unlock()
	if got.Status != "pending" {
		t.Fatalf("memory receipt = %q, want pending after failed done write", got.Status)
	}
}

func TestHardeningCanceledQueuedSaveDoesNotPoisonReceipt(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"result":true,"item":{"_id":9,"link":"https://example.com/x"}}`)
	}))
	defer srv.Close()
	store, err := openSaveStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := &app{api: newAPIClient(srv.URL, syntheticToken), receipts: store}
	args := json.RawMessage(`{"url":"https://example.com/cancel"}`)

	leaderDone := make(chan error, 1)
	go func() {
		_, err := a.saveOnce(context.Background(), "leader-cancel", args)
		leaderDone <- err
	}()
	<-entered

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	queuedDone := make(chan error, 1)
	go func() {
		_, err := a.saveOnce(canceled, "canceled-queued", args)
		queuedDone <- err
	}()
	// Releasing the leader lets the queued call acquire the store lock; a
	// correct implementation observes the already-canceled context there and
	// never persists a receipt for a write that cannot be sent.
	close(release)
	<-leaderDone
	select {
	case <-queuedDone:
	case <-time.After(5 * time.Second):
		t.Fatal("canceled queued save never returned after the leader finished")
	}

	a.receipts.mu.Lock()
	_, poisoned := a.receipts.entries["canceled-queued"]
	a.receipts.mu.Unlock()
	if poisoned {
		t.Fatal("a request canceled before its write was persisted created a blocking receipt")
	}
}

func TestHardeningStoreRejectsSymlinkedDirectory(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if _, err := openSaveStore(link); err == nil {
		t.Fatal("openSaveStore accepted a symlinked data directory")
	}
}

func TestHardeningStoreParentPathIsRegularFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openSaveStore(filepath.Join(file, "data")); err == nil {
		t.Fatal("openSaveStore accepted a path whose parent is a regular file")
	}
}

func TestHardeningListHardCapDisclosesTruncation(t *testing.T) {
	f := newFakeRaindrop(t)
	f.count = 1000
	a := f.app()
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}},
		pageState{Mode: "list", Pages: searchPagesMost - 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("CheckView: %v", err)
	}
	if v.Sections[0].Footer == "" {
		t.Fatal("the hard page cap silently dropped remaining bookmarks without a disclosure")
	}
	if !strings.Contains(v.Sections[0].Footer, "200") {
		t.Fatalf("footer %q should disclose the real shown count 200", v.Sections[0].Footer)
	}
}
