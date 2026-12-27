package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestListTruncationUsesFooter(t *testing.T) {
	f := newMoreGoodLinks(t, true)
	v, err := f.app().page(t.Context(),
		&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}},
		pageState{View: "unread", Offset: 200})
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Sections) == 0 {
		t.Fatal("no section")
	}
	if v.Sections[0].Footer == "" {
		t.Fatal("missing truncation footer when the 250-row cap is reached")
	}
	if !strings.Contains(v.Sections[0].Footer, "250") {
		t.Fatalf("footer %q should name the real shown count 250", v.Sections[0].Footer)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
}

// capLinks serves fixed rows and a configurable precise probe at offset 250.
type capLinks struct {
	srv           *httptest.Server
	titlesEmpty   bool
	hasMoreAt200  bool
	probeNonEmpty bool
	probeCalls    atomic.Int32
	requests      atomic.Int32
}

func newCapLinks(t *testing.T, titlesEmpty, hasMoreAt200, probeNonEmpty bool) *capLinks {
	c := &capLinks{titlesEmpty: titlesEmpty, hasMoreAt200: hasMoreAt200, probeNonEmpty: probeNonEmpty}
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		c.requests.Add(1)
		if r.URL.Path != "/api/v1/lists/unread" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if offset >= 250 {
			c.probeCalls.Add(1)
			if c.probeNonEmpty {
				_ = json.NewEncoder(w).Encode(linkPage{Data: []link{{ID: "probe", Title: "Probe"}}})
			} else {
				_ = json.NewEncoder(w).Encode(linkPage{Data: []link{}})
			}
			return
		}
		rows := makeCapRows(offset, 50, c.titlesEmpty)
		hasMore := true
		if offset == 200 {
			hasMore = c.hasMoreAt200
		}
		_ = json.NewEncoder(w).Encode(linkPage{Data: rows, HasMore: hasMore})
	}))
	t.Cleanup(c.srv.Close)
	return c
}

func makeCapRows(offset, n int, emptyTitles bool) []link {
	rows := make([]link, n)
	for i := range rows {
		id := offset + i + 1
		title := "article"
		if emptyTitles {
			title = ""
		}
		rows[i] = link{ID: "row-" + strconv.Itoa(id), Title: title}
	}
	return rows
}

func TestExactCapWithoutMoreDoesNotProbeOrReportTruncation(t *testing.T) {
	c := newCapLinks(t, false, false, false)
	a := &app{client: newClient(c.srv.URL, testToken), receipts: newWriteStore("")}
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}},
		pageState{View: "unread", Offset: 200})
	if err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].Footer != "" {
		t.Fatalf("exactly 250 rows with hasMore=false must not disclose truncation: %q", v.Sections[0].Footer)
	}
	if c.probeCalls.Load() != 0 {
		t.Fatalf("server already said no more; probe calls=%d want 0", c.probeCalls.Load())
	}
}

func TestExactCapWithEmptyProbeDoesNotReportTruncation(t *testing.T) {
	// State-machine level: exactly 250 rows, last batch claims more, probe empty.
	sm := newCapLinks(t, false, true, false)
	smApp := &app{client: newClient(sm.srv.URL, testToken), receipts: newWriteStore("")}
	_, more, truncated, err := smApp.collectLinks(t.Context(), smApp.client, "unread", "", 200)
	if err != nil {
		t.Fatal(err)
	}
	if more || truncated {
		t.Fatalf("more=%v truncated=%v want both false after empty probe", more, truncated)
	}
	if sm.probeCalls.Load() != 1 {
		t.Fatalf("probe calls=%d want 1", sm.probeCalls.Load())
	}

	// Page level: no dead Load more button and no truncation footer.
	c := newCapLinks(t, false, true, false)
	a := &app{client: newClient(c.srv.URL, testToken), receipts: newWriteStore("")}
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}},
		pageState{View: "unread", Offset: 200})
	if err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].Footer != "" {
		t.Fatalf("empty probe must not report truncation: %q", v.Sections[0].Footer)
	}
	if v.Sections[0].More != nil {
		t.Fatal("exactly 250 rows with no successor must not offer a dead Load more button")
	}
}

func TestProbeFinds251stRowAndDiscloses(t *testing.T) {
	c := newCapLinks(t, false, true, true)
	a := &app{client: newClient(c.srv.URL, testToken), receipts: newWriteStore("")}
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}},
		pageState{View: "unread", Offset: 200})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(v.Sections[0].Footer, "250") {
		t.Fatalf("footer=%q should disclose 250 shown rows", v.Sections[0].Footer)
	}
}

func TestOversizedBatchTruncatesWithoutProbe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		n := 60
		rows := makeCapRows(offset, n, false)
		_ = json.NewEncoder(w).Encode(linkPage{Data: rows, HasMore: true})
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}},
		pageState{View: "unread", Offset: 200})
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Sections[0].Items) != 250 {
		t.Fatalf("rows=%d want 250", len(v.Sections[0].Items))
	}
	if v.Sections[0].Footer == "" {
		t.Fatal("overshoot must be reported as truncation")
	}
}

func TestEmptyPageStopsDespiteHasMore(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		calls.Add(1)
		_ = json.NewEncoder(w).Encode(linkPage{Data: []link{}, HasMore: true})
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	_, more, truncated, err := a.collectLinks(t.Context(), a.client, "unread", "", 200)
	if err != nil {
		t.Fatal(err)
	}
	if more || truncated {
		t.Fatalf("empty page: more=%v truncated=%v want both false", more, truncated)
	}
	if calls.Load() != 1 {
		t.Fatalf("requests=%d want early stop after one empty page", calls.Load())
	}
}

func TestOffsetBoundaryRejected(t *testing.T) {
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{View: "unread", Offset: maxStateOffset}),
	}}); err != nil {
		t.Fatalf("offset at boundary %d rejected: %v", maxStateOffset, err)
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{View: "unread", Offset: maxStateOffset + 1}),
	}}); err == nil {
		t.Fatal("offset above the hard page cap accepted")
	}

	f := newFakeGoodLinks(t)
	a := f.app()
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
	if _, err := a.action(t.Context(), withAction(r, "more", pageState{View: "unread", Offset: maxStateOffset})); err == nil {
		t.Fatal("more at the page cap must be rejected")
	}
	if _, err := a.action(t.Context(), withAction(r, "more", pageState{Mode: "detail", LinkID: "link-1", DraftID: "d", Offset: 0})); err == nil {
		t.Fatal("more must not run in detail mode")
	}
}

func TestPageCapHidesMoreAndFooterIsTrilingual(t *testing.T) {
	// One row per page with more remains: the offset ceiling ends pagination.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		rows := []link{{ID: "row-" + strconv.Itoa(offset), Title: "article"}}
		_ = json.NewEncoder(w).Encode(linkPage{Data: rows, HasMore: true})
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}},
			pageState{View: "unread", Offset: maxStateOffset})
		if err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
		if v.Sections[0].More != nil {
			t.Fatalf("%s: More must be hidden at the page cap", locale)
		}
		if v.Sections[0].Footer == "" {
			t.Fatalf("%s: expected a truncation footer at the page cap", locale)
		}
		want := fmt.Sprintf(textsFor(locale).listTruncated, 10)
		if v.Sections[0].Footer != want {
			t.Fatalf("%s footer=%q want %q", locale, v.Sections[0].Footer, want)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s CheckView: %v", locale, err)
		}
	}
}

func TestZeroVisibleRowsTruncationFooterIsCountlessAndTrilingual(t *testing.T) {
	c := newCapLinks(t, true, true, true)
	a := &app{client: newClient(c.srv.URL, testToken), receipts: newWriteStore("")}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}},
			pageState{View: "unread", Offset: 200})
		if err != nil {
			t.Fatal(err)
		}
		want := textsFor(locale).listTruncatedEmpty
		if v.Sections[0].Footer != want {
			t.Fatalf("%s footer=%q want %q", locale, v.Sections[0].Footer, want)
		}
		if strings.ContainsAny(v.Sections[0].Footer, "0123456789") {
			t.Fatalf("%s countless footer must not contain a count: %q", locale, v.Sections[0].Footer)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s CheckView: %v", locale, err)
		}
	}
}
