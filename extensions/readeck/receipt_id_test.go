package main

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestUIActionRejectsOversizedDraftID keeps the composed receipt request id
// within the store's 128-byte key limit. Otherwise a long draft id writes a
// receipt that openWriteStore rejects on the next launch, failing init.
func TestUIActionRejectsOversizedDraftID(t *testing.T) {
	f := newFakeReadeck(t)
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := f.app()
	a.receipts = store

	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "confirm-save"}}
	r.State = ext.EncodeState(pageState{
		Mode:    "review-save",
		DraftID: strings.Repeat("d", 128),
		URL:     "https://articles.example.com/new",
		Title:   "T",
	})
	if _, err := a.action(t.Context(), r); err == nil {
		t.Fatal("oversized draft id was accepted by the UI action")
	}
	if _, err := openWriteStore(dir); err != nil {
		t.Fatalf("receipt store became unloadable after rejected action: %v", err)
	}
}

// doAction is the direct write entry point and must enforce the same request
// id bounds as the connector, including ids that bypass the page draft prefix.
func TestDoActionValidatesRequestID(t *testing.T) {
	f := newFakeReadeck(t)
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := f.app()
	a.receipts = store

	if _, err := a.doAction(t.Context(), strings.Repeat("x", 129), "readeck_save_bookmark",
		[]byte(`{"url":"https://articles.example.com/new"}`)); err == nil {
		t.Fatal("oversized request id accepted")
	}
	if len(store.entries) != 0 {
		t.Fatalf("invalid request id reserved a receipt: %+v", store.entries)
	}
	if _, err := openWriteStore(dir); err != nil {
		t.Fatalf("store unloadable: %v", err)
	}

	// Whitespace-only and empty ids are rejected too.
	for _, id := range []string{"", "   "} {
		if _, err := a.doAction(t.Context(), id, "readeck_save_bookmark",
			[]byte(`{"url":"https://articles.example.com/new"}`)); err == nil {
			t.Fatalf("empty request id %q accepted", id)
		}
	}
}

// A normal random draft id still completes the save and persists a reloadable
// receipt (regression guard for the id-bound change).
func TestUIActionNormalDraftIDStillSaves(t *testing.T) {
	f := newFakeReadeck(t)
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := f.app()
	a.receipts = store

	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "confirm-save"}}
	r.State = ext.EncodeState(pageState{
		Mode: "review-save", DraftID: randomID(),
		URL: "https://articles.example.com/new", Title: "T",
	})
	res, err := a.action(t.Context(), r)
	if err != nil || res == nil || !res.Pop {
		t.Fatalf("normal draft save failed: %v %+v", err, res)
	}
	if _, err := openWriteStore(dir); err != nil {
		t.Fatalf("receipt store unloadable after save: %v", err)
	}
}
