package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestStoredReceiptRejectsFoldedAndUnknownFields(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "write-receipts.json")
	valid := `{"r1":{"key":"k","status":"done","started_at":"2026-12-27T00:00:00Z","text":"ok"}}`

	for _, raw := range []string{
		`{"r1":{"KEY":"k","status":"done"}}`,
		`{"r1":{"key":"k","status":"done","unknown":true}}`,
	} {
		if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir); err == nil {
			t.Fatalf("accepted invalid receipt: %s", raw)
		}
	}

	if err := os.WriteFile(path, []byte(valid), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := store.entries["r1"]; got.Key != "k" || got.Status != "done" {
		t.Fatalf("valid receipt changed: %+v", got)
	}

	// Top-level receipt ids remain case-sensitive map keys.
	caseSensitive := `{"r1":{"key":"lower","status":"done"},"R1":{"key":"upper","status":"done"}}`
	if err := os.WriteFile(path, []byte(caseSensitive), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err = openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(store.entries) != 2 || store.entries["r1"].Key != "lower" || store.entries["R1"].Key != "upper" {
		t.Fatalf("case-sensitive receipt ids were folded: %+v", store.entries)
	}
}

func TestRequestIDAndDraftIDRejectWhitespaceAndControls(t *testing.T) {
	for _, id := range []string{"has space", "tab\tid", "newline\nid", "bidi‮id"} {
		if err := validRequestID(id); err == nil {
			t.Fatalf("accepted invalid request id %q", id)
		}
	}

	for _, draft := range []string{"has space", "tab\tdraft", "bidi‮draft"} {
		req := &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{DraftID: draft}),
		}}
		if _, err := readState(req); err == nil {
			t.Fatalf("accepted invalid draft id %q", draft)
		}
	}
}

func TestWriteActionsExplicitlyRequireDraftID(t *testing.T) {
	a := newFakeReader(t).app()
	for _, action := range []string{"save", "shortlist"} {
		req := &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, Action: action,
			State: ext.EncodeState(pageState{Mode: "save", DocumentID: "doc-1", DraftID: ""}),
		}}
		if _, err := a.action(t.Context(), req); err == nil {
			t.Fatalf("%s accepted empty draft id", action)
		}
	}
}

func TestEnvelopeKnownFieldsRejectFoldedSpellingButAllowAdditive(t *testing.T) {
	a := newApp()
	for _, raw := range []string{
		`{"NAME":"tools.list"}`,
		`{"Request_ID":"x"}`,
		`{"ARGS":{}}`,
	} {
		if _, err := a.connector(context.Background(), "tools.list", json.RawMessage(raw)); err == nil {
			t.Fatalf("accepted folded envelope key: %s", raw)
		}
	}
	if _, err := a.connector(context.Background(), "tools.list", json.RawMessage(`{"future_field":true}`)); err != nil {
		t.Fatalf("additive envelope field rejected: %v", err)
	}
}

func TestOpenWriteStoreReturnsOpenErrorBeforeStat(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	original := openReceiptFile
	openReceiptFile = func(string) (*os.File, error) {
		return nil, errors.New("injected open failure")
	}
	t.Cleanup(func() { openReceiptFile = original })

	if _, err := openWriteStore(dir); err == nil || strings.Contains(err.Error(), "nil") {
		t.Fatalf("open error was not returned safely: %v", err)
	}
}

func TestReadQueueUsesPageSnapshotClient(t *testing.T) {
	good := newMoreReader(t, 1)
	goodClient := good.app().client
	badServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer badServer.Close()
	a := &app{client: newClient(badServer.URL, testToken)}

	page, err := a.readQueue(context.Background(), goodClient, pageState{Location: "new"})
	if err != nil {
		t.Fatalf("readQueue used the replaced app client: %v", err)
	}
	if len(page.Results) != 1 {
		t.Fatalf("results=%d, want 1", len(page.Results))
	}
}

func TestCanceledContextDoesNotPersistPendingReceipt(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ran := false
	_, _, err = store.commitCtx(ctx, "canceled-before-pending", "k", func() (string, error) {
		ran = true
		return "ok", nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error=%v, want context.Canceled", err)
	}
	if ran {
		t.Fatal("write ran after canceled context")
	}
	reloaded, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.entries) != 0 {
		t.Fatalf("canceled commit persisted %d receipts", len(reloaded.entries))
	}
}
