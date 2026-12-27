package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// cursorSearchServer returns pages of 50 links following the numeric cursor.
func cursorSearchServer(t *testing.T, total int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/search" {
			fmt.Fprint(w, `{"response":[]}`)
			return
		}
		cursor, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
		if cursor < 0 {
			cursor = 0
		}
		end := min(cursor+50, total)
		var b strings.Builder
		b.WriteString(`{"data":{"links":[`)
		for id := cursor + 1; id <= end; id++ {
			if id > cursor+1 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, `{"id":%d,"name":"L%d","url":"https://example.com/%d"}`, id, id, id)
		}
		b.WriteString(`],"nextCursor":`)
		if end < total {
			fmt.Fprintf(&b, "%d", end)
		} else {
			b.WriteString("null")
		}
		b.WriteString(`}}`)
		_, _ = w.Write([]byte(b.String()))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func uiRequest(locale string, ui int) *ext.UIRequest {
	return &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: ui}}
}

func TestFirstPageOffersMoreWithoutFooter(t *testing.T) {
	srv := cursorSearchServer(t, 1000)
	a := &app{client: newClient(srv.URL, testKey), receipts: newWriteStore("")}
	v, err := a.page(context.Background(), uiRequest("en", 6), pageState{Mode: "list", Pages: 0})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].More == nil {
		t.Fatal("expected Load more while pages remain")
	}
	if v.Sections[0].Footer != "" {
		t.Fatalf("footer unexpectedly set while More is available: %q", v.Sections[0].Footer)
	}
}

func TestHardPageCapHidesMoreAndShowsFooter(t *testing.T) {
	srv := cursorSearchServer(t, 1000)
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		for _, ui := range []int{3, 6} {
			a := &app{client: newClient(srv.URL, testKey), receipts: newWriteStore("")}
			v, err := a.page(context.Background(), uiRequest(locale, ui), pageState{Mode: "list", Pages: maxSearchPages - 1})
			if err != nil {
				t.Fatalf("%s ui%d: %v", locale, ui, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s ui%d CheckView: %v", locale, ui, err)
			}
			if v.Sections[0].More != nil {
				t.Fatalf("%s ui%d: More must be hidden at the hard cap", locale, ui)
			}
			if v.Sections[0].Footer == "" {
				t.Fatalf("%s ui%d: expected truncation footer", locale, ui)
			}
			if !strings.Contains(v.Sections[0].Footer, "250") {
				t.Fatalf("%s ui%d footer %q should state the shown count 250", locale, ui, v.Sections[0].Footer)
			}
		}
	}
}

func TestLastPageHasNoMoreOrFooter(t *testing.T) {
	srv := cursorSearchServer(t, 60)
	a := &app{client: newClient(srv.URL, testKey), receipts: newWriteStore("")}
	v, err := a.page(context.Background(), uiRequest("en", 6), pageState{Mode: "list", Pages: 1})
	if err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].More != nil {
		t.Fatal("More shown after the final page")
	}
	if v.Sections[0].Footer != "" {
		t.Fatalf("footer set without truncation: %q", v.Sections[0].Footer)
	}
}

func TestMoreActionAdvancesPageState(t *testing.T) {
	srv := cursorSearchServer(t, 1000)
	a := &app{client: newClient(srv.URL, testKey), receipts: newWriteStore("")}
	res, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "more",
		State: ext.EncodeState(pageState{Mode: "list", Pages: 0}),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if res.View == nil || res.View.Sections[0].More == nil {
		t.Fatal("more action did not render the next page with More")
	}
	var st pageState
	if err := json.Unmarshal([]byte(res.View.State), &st); err != nil {
		t.Fatal(err)
	}
	if st.Pages != 1 {
		t.Fatalf("Pages=%d want 1", st.Pages)
	}
}

func TestShownZeroWithMoreUsesCountFreeEmpty(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/search" {
			// All rows are invalid (id <= 0) but the server still reports a cursor.
			fmt.Fprint(w, `{"data":{"links":[{"id":0,"name":"bad"}],"nextCursor":50}}`)
			return
		}
		fmt.Fprint(w, `{"response":[]}`)
	}))
	defer srv.Close()
	a := &app{client: newClient(srv.URL, testKey), receipts: newWriteStore("")}
	v, err := a.page(context.Background(), uiRequest("zh-Hans", 6), pageState{Mode: "list"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	empty := v.Sections[0].Items[len(v.Sections[0].Items)-1]
	if empty.Type != wire.ComponentEmpty {
		t.Fatalf("last item type=%s want empty", empty.Type)
	}
	if strings.Contains(empty.Title, "%d") || strings.Contains(empty.Title, "0 条") {
		t.Fatalf("empty title should be count-free: %q", empty.Title)
	}
	if v.Sections[0].More == nil {
		t.Fatal("More should still be offered to reach valid rows")
	}
}

func TestFinalPageOverViewLimitShowsFooterWithoutMore(t *testing.T) {
	// One final search page carrying more valid links than the view budget,
	// with no nextCursor: the omitted links must still produce a truncation
	// footer, and there must be no dead Load more.
	var body strings.Builder
	body.WriteString(`{"data":{"links":[`)
	for id := 1; id <= maxViewLinks+1; id++ {
		if id > 1 {
			body.WriteByte(',')
		}
		fmt.Fprintf(&body, `{"id":%d,"name":"L%d","url":"https://example.com/%d"}`, id, id, id)
	}
	body.WriteString(`],"nextCursor":null}}`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/search" {
			fmt.Fprint(w, body.String())
			return
		}
		fmt.Fprint(w, `{"response":[]}`)
	}))
	t.Cleanup(srv.Close)

	a := &app{client: newClient(srv.URL, testKey), receipts: newWriteStore("")}
	v, err := a.page(context.Background(), uiRequest("en", 6), pageState{Mode: "list", Pages: 0})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	rows := 0
	for _, item := range v.Sections[0].Items {
		if item.Type == wire.ComponentRow {
			rows++
		}
	}
	if rows != maxViewLinks {
		t.Fatalf("rows=%d want %d", rows, maxViewLinks)
	}
	if v.Sections[0].More != nil {
		t.Fatal("More must be hidden on the final page even when rows were dropped")
	}
	if v.Sections[0].Footer == "" {
		t.Fatal("dropped valid links on the final page must show a truncation footer")
	}
	if !strings.Contains(v.Sections[0].Footer, strconv.Itoa(maxViewLinks)) {
		t.Fatalf("footer %q should state the shown count %d", v.Sections[0].Footer, maxViewLinks)
	}
}

func TestEmptyPageWithNewPositiveCursorContinues(t *testing.T) {
	rec := &cursorRequestRecorder{}
	srv := cursorServer(t, map[int]string{
		0:  `{"data":{"links":[],"nextCursor":50}}`,
		50: `{"data":{"links":[{"id":1},{"id":2}],"nextCursor":null}}`,
	}, rec)
	c := newClient(srv.URL, testKey)

	items, serverMore, err := collectSearch(context.Background(), c, "", 0, maxSearchPages)
	if err != nil {
		t.Fatal(err)
	}
	if serverMore {
		t.Fatal("walk should end after the page carrying a null cursor")
	}
	if len(items) != 2 {
		t.Fatalf("items=%d want 2 bookmarks from the page after the empty one", len(items))
	}
	if len(rec.cursors) != 2 || rec.cursors[0] != 0 || rec.cursors[1] != 50 {
		t.Fatalf("cursors=%v want [0 50] with no early stop", rec.cursors)
	}
}

func TestDraftIDBoundRejectsOverlongUIRequest(t *testing.T) {
	base := pageState{Mode: "detail", LinkID: 101}
	ok := base
	ok.DraftID = strings.Repeat("a", maxDraftIDBytes)
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(ok)}}); err != nil {
		t.Fatalf("maximum draft rejected: %v", err)
	}
	bad := base
	bad.DraftID = strings.Repeat("a", maxDraftIDBytes+1)
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(bad)}}); err == nil {
		t.Fatal("overlong draft accepted")
	}
}
