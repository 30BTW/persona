package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func stateRequest(st pageState, action string, values map[string]string) *ext.UIRequest {
	return &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: action,
		State: ext.EncodeState(st), Values: values,
	}}
}

func TestDraftIDBoundAndCharset(t *testing.T) {
	for _, draft := range []string{strings.Repeat("d", 128), "bad id", "d\nb", "d‮"} {
		r := stateRequest(pageState{DraftID: draft}, "", nil)
		if _, err := readState(r); err == nil {
			t.Fatalf("accepted invalid draft id %q (len=%d)", draft, len(draft))
		}
	}
}

func TestStopRejectsUnsafeDraft(t *testing.T) {
	f := newFakeKimai(t)
	a := f.app()
	r := stateRequest(pageState{Mode: "active", View: "active", DraftID: "bad id"}, "stop", map[string]string{"id": "42"})
	if _, err := a.action(t.Context(), r); err == nil {
		t.Fatal("stop action accepted an unsafe draft id")
	}
	if f.stops != 0 {
		t.Fatalf("stop ran %d times for an invalid draft", f.stops)
	}
}

func TestMoreRejectsOverlargePage(t *testing.T) {
	f := newFakeKimai(t)
	a := f.app()
	r := stateRequest(pageState{View: "timesheets", Page: 1}, "more", map[string]string{"page": "100000"})
	if _, err := a.action(t.Context(), r); err == nil {
		t.Fatal("accepted a page beyond the hard cap")
	}
}

func TestProjectsFooterReportsTruncation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		out := make([]namedResource, 0, 300)
		for i := 1; i <= 300; i++ {
			out = append(out, namedResource{ID: int64(i), Name: "Project", Visible: true})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "projects"})
	if err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].Footer == "" {
		t.Fatal("truncated project list has no footer hint")
	}
	if len(v.Sections[0].Items) != maxCatalogItems {
		t.Fatalf("items=%d want %d", len(v.Sections[0].Items), maxCatalogItems)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
}

func TestHistoryFooterReportsTruncation(t *testing.T) {
	f := newMoreKimai(t, true)
	a := f.app()
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3}}, pageState{View: "timesheets", Page: 6})
	if err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].Footer == "" {
		t.Fatal("truncated history has no footer hint")
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
}
