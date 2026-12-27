package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func pageReq(locale string) *ext.UIRequest {
	return &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}
}

func TestListCapDisclosesTruncationAndHidesMore(t *testing.T) {
	f := newMoreMiniflux(t, 1000)
	a := f.app()
	v, err := a.page(t.Context(), pageReq("en"), pageState{View: "unread", Offset: 200})
	if err != nil {
		t.Fatal(err)
	}
	sec := v.Sections[0]
	if len(sec.Items) != maxViewEntries {
		t.Fatalf("rows=%d want %d", len(sec.Items), maxViewEntries)
	}
	if sec.More != nil {
		t.Fatalf("More must be hidden at the hard cap: %+v", sec.More)
	}
	if sec.Footer == "" || !strings.Contains(sec.Footer, "250") {
		t.Fatalf("footer=%q want disclosure mentioning 250", sec.Footer)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
}

func TestTruncationNoticeLocalized(t *testing.T) {
	f := newMoreMiniflux(t, 1000)
	a := f.app()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		v, err := a.page(t.Context(), pageReq(locale), pageState{View: "unread", Offset: 200})
		if err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
		if v.Sections[0].Footer == "" {
			t.Fatalf("%s: missing localized truncation footer", locale)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
	}
}

func TestPageDepthCapDisclosesLimitAndHidesMore(t *testing.T) {
	f := newMoreMiniflux(t, 50000)
	a := f.app()
	v, err := a.page(t.Context(), pageReq("en"), pageState{View: "unread", Offset: maxStateOffset})
	if err != nil {
		t.Fatal(err)
	}
	sec := v.Sections[0]
	if sec.More != nil {
		t.Fatal("More must be hidden at the page-depth cap")
	}
	if sec.Footer == "" {
		t.Fatal("page-depth cap must be disclosed in the footer")
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
}

// When every upstream entry is filtered out but the cap was reached, the view
// must not claim the queue is empty and must not fabricate a count of one.
func TestZeroShownTruncatedUsesCountlessNotice(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		out := entryPage{Total: 5000}
		for n := 0; n < 50; n++ {
			out.Entries = append(out.Entries, entry{ID: int64(offset + n + 1), Title: ""})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer srv.Close()
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}

	v, err := a.page(t.Context(), pageReq("en"), pageState{View: "unread", Offset: 200})
	if err != nil {
		t.Fatal(err)
	}
	sec := v.Sections[0]
	if sec.Title != "0 entries" {
		t.Fatalf("title=%q want real shown count 0", sec.Title)
	}
	if len(sec.Items) != 1 || sec.Items[0].Type != wire.ComponentEmpty {
		t.Fatalf("expected a single empty component, got %+v", sec.Items)
	}
	emptyTitle := sec.Items[0].Title
	if emptyTitle == textsFor("en").noEntries {
		t.Fatalf("truncated empty view reused the generic no-entries message: %q", emptyTitle)
	}
	if strings.ContainsAny(emptyTitle, "0123456789") {
		t.Fatalf("countless truncated notice must not include a number: %q", emptyTitle)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
}

func TestUIActionRejectsDraftIDThatWouldExceedRequestID(t *testing.T) {
	f := newFakeMiniflux(t)
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := f.app()
	a.receipts = store

	// Longest UI prefix is "ui-bookmark:" (12 bytes); draft 117 => 129.
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "bookmark"}}
	r.State = ext.EncodeState(pageState{
		Mode: "detail", EntryID: 42, DraftID: strings.Repeat("d", maxDraftIDBytes+1),
	})
	if _, err := a.action(t.Context(), r); err == nil {
		t.Fatal("oversized draft id accepted by UI action")
	}
	if len(store.entries) != 0 {
		t.Fatalf("rejected action reserved receipts: %+v", store.entries)
	}
	if _, err := openWriteStore(dir); err != nil {
		t.Fatalf("receipt store unloadable after rejected action: %v", err)
	}
}

func TestNormalDraftIDReadSucceedsAndStoreReloads(t *testing.T) {
	f := newFakeMiniflux(t)
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := f.app()
	a.receipts = store

	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "read"}}
	r.State = ext.EncodeState(pageState{Mode: "detail", EntryID: 42, DraftID: randomID()})
	res, err := a.action(t.Context(), r)
	if err != nil || res == nil || !res.Pop {
		t.Fatalf("normal draft read failed: %v %+v", err, res)
	}
	if _, err := openWriteStore(dir); err != nil {
		t.Fatalf("receipt store unloadable: %v", err)
	}
}
