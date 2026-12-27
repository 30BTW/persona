package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func atoiQuery(r *http.Request, key string) int {
	n, _ := strconv.Atoi(r.URL.Query().Get(key))
	return n
}

func TestTruncatedFooterAllLocales(t *testing.T) {
	f := newMoreJellyfin(t, 300)
	a := f.app()
	for _, locale := range []string{"en", "ja", "zh-Hans"} {
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}},
			pageState{StartIndex: 270})
		if err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
		if len(v.Sections[0].Items) != 250 || v.Sections[0].Footer == "" || v.Sections[0].More != nil {
			t.Fatalf("%s: items=%d footer=%q more=%v", locale, len(v.Sections[0].Items), v.Sections[0].Footer, v.Sections[0].More)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s: CheckView: %v", locale, err)
		}
	}
}

// When truncation hides every row, the empty component keeps the plain
// no-items title and the count-free truncation notice moves to the footer.
func TestTruncatedEmptyUsesNoItemsTitleAndFooter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/Users/Me" {
			_ = json.NewEncoder(w).Encode(user{ID: userID})
			return
		}
		items := make([]mediaItem, 30)
		for i := range items {
			items[i] = mediaItem{ID: "not-a-uuid", Name: "", Type: "Movie"}
		}
		_ = json.NewEncoder(w).Encode(itemPage{Items: items, TotalRecordCount: 100000})
	}))
	defer srv.Close()
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{StartIndex: 240})
	if err != nil {
		t.Fatal(err)
	}
	sec := v.Sections[0]
	if len(sec.Items) != 1 || sec.Items[0].Type != wire.ComponentEmpty {
		t.Fatalf("expected one empty component, got %+v", sec.Items)
	}
	txt := textsFor("en")
	if sec.Items[0].Title != txt.noItems {
		t.Fatalf("empty title=%q, want plain no-items %q", sec.Items[0].Title, txt.noItems)
	}
	if sec.Footer != txt.listTruncatedEmpty {
		t.Fatalf("footer=%q, want count-free truncation %q", sec.Footer, txt.listTruncatedEmpty)
	}
	if sec.More != nil {
		t.Fatal("truncated empty list must hide More")
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
}

// An empty page after earlier batches must clear canMore instead of rendering
// a dead Load more that points past the end.
func TestEmptyPageClearsCanMore(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		start := atoiQuery(r, "startIndex")
		if start == 0 {
			items := make([]mediaItem, 30)
			for i := range items {
				items[i] = mediaItem{ID: moreMediaID(i + 1), Name: "x", Type: "Movie"}
			}
			_ = json.NewEncoder(w).Encode(itemPage{Items: items, TotalRecordCount: 100000, StartIndex: 0})
			return
		}
		_ = json.NewEncoder(w).Encode(itemPage{Items: nil, TotalRecordCount: 100000, StartIndex: start})
	}))
	defer srv.Close()
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	items, _, truncated, more, err := a.collectItems(t.Context(), a.client, userID, "resume", "", 30)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 30 {
		t.Fatalf("items=%d", len(items))
	}
	if more {
		t.Fatal("empty trailing page still reports more")
	}
	if truncated {
		t.Fatal("an empty page is the end, not truncation")
	}
}

// Reaching exactly the record cap with more server records must still report
// truncation so the footer explains the cut.
func TestExactRecordCapReportsTruncation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		start := atoiQuery(r, "startIndex")
		n := 30
		if start == 240 {
			n = 10
		}
		items := make([]mediaItem, n)
		for i := range items {
			items[i] = mediaItem{ID: moreMediaID(start + i + 1), Name: fmt.Sprintf("m%d", start+i), Type: "Movie"}
		}
		_ = json.NewEncoder(w).Encode(itemPage{Items: items, TotalRecordCount: 100000, StartIndex: start})
	}))
	defer srv.Close()
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	_, _, truncated, more, err := a.collectItems(t.Context(), a.client, userID, "resume", "", 240)
	if err != nil {
		t.Fatal(err)
	}
	if !truncated {
		t.Fatal("exact 250-record cap with more records is not reported truncated")
	}
	if more {
		t.Fatal("More must be hidden at the record cap")
	}
}

// A page cap reached before the record cap must also report truncation.
func TestPageCapReportsTruncation(t *testing.T) {
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		start := atoiQuery(r, "startIndex")
		items := make([]mediaItem, 12)
		for i := range items {
			items[i] = mediaItem{ID: moreMediaID(start + i + 1), Name: "x", Type: "Movie"}
		}
		mu.Lock()
		_ = json.NewEncoder(w).Encode(itemPage{Items: items, TotalRecordCount: 100000, StartIndex: start})
		mu.Unlock()
	}))
	defer srv.Close()
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	_, _, truncated, more, err := a.collectItems(t.Context(), a.client, userID, "resume", "", maxStartIndex)
	if err != nil {
		t.Fatal(err)
	}
	if !truncated {
		t.Fatal("page cap reached without truncation notice")
	}
	if more {
		t.Fatal("More must be hidden at the page cap")
	}
}

func TestTruncationCopyOmitsLoadMore(t *testing.T) {
	for _, locale := range []string{"en", "ja", "zh-Hans"} {
		ts := textsFor(locale)
		for _, msg := range []string{ts.listTruncated, ts.listTruncatedEmpty} {
			for _, banned := range []string{"load more", "Load more", "さらに読み込", "加载更多"} {
				if strings.Contains(msg, banned) {
					t.Fatalf("%s copy contains misleading load-more wording %q: %q", locale, banned, msg)
				}
			}
		}
	}
}
