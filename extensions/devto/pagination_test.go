package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	pageCapIndex = 5
	itemCap      = 250
)

func oversizedServer(t *testing.T, n int) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		items := make([]article, n)
		for i := range items {
			items[i] = article{ID: int64(i + 1), Title: "Article", URL: "https://dev.to/example/a"}
		}
		_ = json.NewEncoder(w).Encode(items)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestOversizedFirstPageIsCappedAndChecksView(t *testing.T) {
	srv, _ := oversizedServer(t, 320)
	a := &app{client: newClient(srv.URL)}
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("CheckView rejected the uncapped list: %v", err)
	}
	if v.Sections[0].Footer == "" {
		t.Fatal("missing truncation footer for an oversized response")
	}
	if len(v.Sections[0].Items) > itemCap+1 {
		t.Fatalf("items=%d exceed cap %d", len(v.Sections[0].Items), itemCap+1)
	}
}

func TestDuplicatePageStopsEarly(t *testing.T) {
	var page3 atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		page := r.URL.Query().Get("page")
		if page == "3" {
			page3.Add(1)
		}
		var items []article
		switch page {
		case "1":
			for i := range 30 {
				items = append(items, article{ID: int64(100 + i), Title: "A", URL: "https://dev.to/x"})
			}
		case "2":
			for i := range 30 { // identical IDs: a live feed shifted nothing
				items = append(items, article{ID: int64(100 + i), Title: "A", URL: "https://dev.to/x"})
			}
		default:
			items = []article{{ID: 999, Title: "Should not be fetched", URL: "https://dev.to/x"}}
		}
		_ = json.NewEncoder(w).Encode(items)
	}))
	defer srv.Close()
	a := &app{client: newClient(srv.URL)}
	_, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Page: 2})
	if err != nil {
		t.Fatal(err)
	}
	if got := page3.Load(); got != 0 {
		t.Fatalf("fetched a page after a fully duplicate batch: %d calls", got)
	}
}

func fullPagesServer(t *testing.T, reactions int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		items := make([]article, 30)
		for i := range items {
			items[i] = article{
				ID:             int64((page-1)*30 + i + 1),
				Title:          "A",
				URL:            "https://dev.to/x",
				ReactionsCount: reactions,
			}
		}
		_ = json.NewEncoder(w).Encode(items)
	}))
}

func TestPageCapHidesMoreAndFooterTrilingual(t *testing.T) {
	srv := fullPagesServer(t, 0)
	defer srv.Close()
	a := &app{client: newClient(srv.URL)}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{Page: pageCapIndex})
		if err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
		if v.Sections[0].More != nil {
			t.Fatalf("%s: More must be hidden at the page cap", locale)
		}
		if v.Sections[0].Footer == "" {
			t.Fatalf("%s: expected a page-limit footer", locale)
		}
		for _, banned := range []string{"Load more", "さらに読み込む", "加载更多"} {
			if strings.Contains(v.Sections[0].Footer, banned) {
				t.Fatalf("%s footer must not promise more: %q", locale, v.Sections[0].Footer)
			}
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s CheckView: %v", locale, err)
		}
	}
}

func TestZeroVisibleRowsAtCapUsesCountlessFooter(t *testing.T) {
	srv := fullPagesServer(t, 0)
	defer srv.Close()
	a := &app{client: newClient(srv.URL), cfg: config{MinReactions: 100}}
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Page: pageCapIndex})
	if err != nil {
		t.Fatal(err)
	}
	sec := v.Sections[0]
	if sec.Footer == "" {
		t.Fatal("expected a countless truncation footer when no row survives filtering")
	}
	if strings.ContainsAny(sec.Footer, "0123456789") {
		t.Fatalf("countless footer must not contain a count: %q", sec.Footer)
	}
	if len(sec.Items) != 1 || sec.Items[0].Type != wire.ComponentEmpty {
		t.Fatalf("expected the normal empty-state component, got %+v", sec.Items)
	}
	if sec.More != nil {
		t.Fatal("More must be hidden at the cap")
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
}

func TestMoreActionRejectedAtPageCap(t *testing.T) {
	f := newFakeDEV(t)
	a := f.app()
	r := &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "more", State: ext.EncodeState(pageState{Page: pageCapIndex}),
	}}
	if _, err := a.action(t.Context(), r); err == nil {
		t.Fatal("more at the hard page cap must be rejected, not clamped")
	}
}
