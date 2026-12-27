package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestWriteStoreRollsBackToPendingWhenDonePersistFails(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	var writes atomic.Int32
	store.writeFn = func(path string, data []byte) error {
		if writes.Add(1) == 2 {
			return errors.New("injected done-write failure")
		}
		return os.WriteFile(path, data, 0o600)
	}
	_, _, err = store.commitCtx(context.Background(), "rb", "k", func(context.Context) (string, error) {
		return "ok", nil
	})
	if err == nil || !strings.Contains(err.Error(), "may have completed") {
		t.Fatalf("want done-write failure, got %v", err)
	}
	store.mu.Lock()
	got := store.entries["rb"]
	store.mu.Unlock()
	if got.Status != "pending" {
		t.Fatalf("memory status=%q want pending", got.Status)
	}
	reloaded, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if disk := reloaded.entries["rb"]; disk.Status != "pending" || disk.Text != "" {
		t.Fatalf("disk receipt=%+v want pending without text", disk)
	}
}

func TestWaiterCancelDoesNotStopLeader(t *testing.T) {
	store := newWriteStore("")
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	waited := make(chan struct{}, 1)
	store.onWait = func() {
		select {
		case waited <- struct{}{}:
		default:
		}
	}
	var calls atomic.Int32
	leaderDone := make(chan string, 1)
	go func() {
		text, _, err := store.commitCtx(context.Background(), "w", "k", func(ctx context.Context) (string, error) {
			calls.Add(1)
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
			return "leader-ok", nil
		})
		if err != nil {
			leaderDone <- "ERR:" + err.Error()
			return
		}
		leaderDone <- text
	}()
	waitEntered(t, entered, "leader")

	waiterCtx, cancelWaiter := context.WithCancel(context.Background())
	waiterDone := make(chan error, 1)
	go func() {
		_, _, err := store.commitCtx(waiterCtx, "w", "k", func(context.Context) (string, error) {
			t.Error("waiter ran the write")
			return "", nil
		})
		waiterDone <- err
	}()
	waitEntered(t, waited, "waiter")
	cancelWaiter()
	select {
	case err := <-waiterDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("waiter err=%v want Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiter did not return on cancellation")
	}
	close(release)
	select {
	case text := <-leaderDone:
		if text != "leader-ok" {
			t.Fatalf("leader result=%q", text)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("leader did not finish after release")
	}
	if calls.Load() != 1 {
		t.Fatalf("write calls=%d want 1", calls.Load())
	}
}

func TestRecordGenerationGuardAndCancelSkip(t *testing.T) {
	a := &app{client: newClient("http://127.0.0.1:1", "old")}
	old := a.client
	a.record(old, nil)
	next := newClient("http://127.0.0.1:1", "new")
	a.client = next

	a.record(old, errToken)
	if _, present := a.status()["error"]; present {
		t.Fatal("stale client error leaked into status")
	}
	a.record(next, context.Canceled)
	if _, present := a.status()["error"]; present {
		t.Fatal("canceled result was recorded")
	}
	a.record(next, errToken)
	if a.status()["state"] != "not_signed_in" {
		t.Fatalf("current client error not recorded: %v", a.status())
	}
}

func TestEmptyTruncatedListUsesCountLessFooterInAllLocales(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		items := make([]timesheet, 0, 126)
		for i := 0; i < 126; i++ {
			items = append(items, timesheet{ID: 0})
		}
		_ = json.NewEncoder(w).Encode(items)
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6, State: ext.EncodeState(pageState{View: "recent"})}}
		v, err := a.page(t.Context(), r, pageState{View: "recent"})
		if err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s CheckView: %v", locale, err)
		}
		want := textsFor(locale).listTruncatedEmpty
		if v.Sections[0].Footer != want {
			t.Fatalf("%s footer=%q want count-less %q", locale, v.Sections[0].Footer, want)
		}
	}
}

func TestStrictJSONDepthSizeAndEnvelope(t *testing.T) {
	f := newFakeKimai(t)
	a := f.app()

	deep := `{"page":` + strings.Repeat(`{"a":`, 80) + `1` + strings.Repeat(`}`, 80) + `}`
	if _, err := a.callTool(t.Context(), "kimai_timesheets", []byte(deep)); err == nil {
		t.Fatal("accepted over-deep JSON")
	}
	big := `{"project_id":7,"activity_id":3,"begin":"2026-11-10T10:00:00Z","description":"` + strings.Repeat("d", 2<<20) + `"}`
	if _, err := describeAction("kimai_create_timesheet", []byte(big)); err == nil {
		t.Fatal("accepted oversized arguments")
	}
	// Additive envelope fields are allowed; null/empty envelopes are valid.
	raw := []byte(`{"name":"kimai_projects","extra_hub_field":true,"request_id":"r1"}`)
	if _, err := a.connector(t.Context(), "tools.list", raw); err != nil {
		t.Fatalf("additive envelope field rejected: %v", err)
	}
	if _, err := a.connector(t.Context(), "status", []byte("null")); err != nil {
		t.Fatalf("null envelope rejected: %v", err)
	}
}

func TestDraftIDLengthLeavesRequestIDRoom(t *testing.T) {
	if !validDraftID(strings.Repeat("a", maxDraftIDLen)) {
		t.Fatal("draft at the allowed max was rejected")
	}
	if validDraftID(strings.Repeat("a", maxDraftIDLen+1)) {
		t.Fatal("oversized draft accepted")
	}
	if err := validRequestID(uiCreatePrefix + strings.Repeat("a", maxDraftIDLen)); err != nil {
		t.Fatalf("max-length UI request id rejected: %v", err)
	}
}
