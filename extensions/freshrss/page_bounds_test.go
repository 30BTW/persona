package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestArticleCapDisclosesTruncation(t *testing.T) {
	for _, total := range []int{250, 251, 300} {
		f := newMoreFreshRSS(t, total)
		a := f.app()
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{})
		if err != nil {
			t.Fatal(err)
		}
		for v.Sections[0].More != nil {
			v = loadMore(t, a, v)
		}
		rows := len(articleRows(v))
		if rows != maxViewArticles {
			t.Fatalf("total=%d rows=%d want %d", total, rows, maxViewArticles)
		}
		wantNotice := total > maxViewArticles
		footer := v.Sections[0].Footer
		if wantNotice {
			if footer == "" || !strings.Contains(footer, itoaTest(maxViewArticles)) {
				t.Fatalf("total=%d footer=%q, want disclosure with %d", total, footer, maxViewArticles)
			}
		} else if footer != "" {
			t.Fatalf("total=%d unexpected footer %q", total, footer)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("total=%d CheckView: %v", total, err)
		}
	}
}

func TestTruncationNoticeLocalized(t *testing.T) {
	f := newMoreFreshRSS(t, 251)
	a := f.app()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{})
		if err != nil {
			t.Fatal(err)
		}
		for v.Sections[0].More != nil {
			v = loadMore(t, a, v)
		}
		if v.Sections[0].Footer == "" {
			t.Fatalf("%s: missing localized truncation notice", locale)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
	}
}

func TestSubscriptionsCapDisclosesTruncation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/accounts/ClientLogin":
			_, _ = w.Write([]byte("Auth=reader/0123456789abcdef0123456789abcdef\n"))
		case "/reader/api/0/subscription/list":
			var b strings.Builder
			b.WriteString(`{"subscriptions":[`)
			for i := range 320 {
				if i > 0 {
					b.WriteByte(',')
				}
				b.WriteString(`{"id":"feed/` + itoaTest(i+1) + `","title":"Feed ` + itoaTest(i+1) + `"}`)
			}
			b.WriteString(`]}`)
			_, _ = w.Write([]byte(b.String()))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, "reader", "pass"), receipts: newWriteStore("")}
	v, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{Mode: "subscriptions"}),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Sections[0].Items) != maxViewSubscriptions {
		t.Fatalf("shown=%d want %d", len(v.Sections[0].Items), maxViewSubscriptions)
	}
	if !strings.Contains(v.Sections[0].Footer, itoaTest(maxViewSubscriptions)) {
		t.Fatalf("footer=%q", v.Sections[0].Footer)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
}

func TestUIActionRejectsOversizedDraftID(t *testing.T) {
	f := newFakeFreshRSS(t)
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := f.app()
	a.receipts = store

	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "read"}}
	r.State = ext.EncodeState(pageState{
		Mode: "detail", View: "unread", ArticleID: itemID, DraftID: strings.Repeat("d", 128),
	})
	if _, err := a.action(t.Context(), r); err == nil {
		t.Fatal("oversized draft id accepted by UI action")
	}
	if _, err := openWriteStore(dir); err != nil {
		t.Fatalf("receipt store unloadable after rejected action: %v", err)
	}
}

func TestUIActionNormalDraftIDMarksRead(t *testing.T) {
	f := newFakeFreshRSS(t)
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := f.app()
	a.receipts = store

	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "read"}}
	r.State = ext.EncodeState(pageState{
		Mode: "detail", View: "unread", ArticleID: itemID, DraftID: randomID(),
	})
	res, err := a.action(t.Context(), r)
	if err != nil || res == nil || !res.Pop {
		t.Fatalf("normal draft read failed: %v %+v", err, res)
	}
	if _, err := openWriteStore(dir); err != nil {
		t.Fatalf("receipt store unloadable: %v", err)
	}
}

func TestMoreActionEnforcesHardPageCap(t *testing.T) {
	f := newMoreFreshRSS(t, 1000)
	a := f.app()
	// A forged state already carrying the maximum allowed stored continuations.
	state := pageState{View: "unread", Continuation: "270", Pages: make([]string, maxViewPages-1)}
	for i := range state.Pages {
		state.Pages[i] = itoaTest(30 * (i + 1))
	}
	r := &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "more",
		State: ext.EncodeState(state), Values: map[string]string{"continuation": "270"},
	}}
	if _, err := a.action(t.Context(), r); err == nil {
		t.Fatal("more accepted at the hard page cap")
	}
}

// A sparse feed keeps returning a continuation after the hard page limit; the
// hidden remainder must be disclosed even though the article component cap was
// not reached.
func TestPageCapDisclosesHiddenRemainder(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/accounts/ClientLogin" {
			_, _ = w.Write([]byte("Auth=reader/0123456789abcdef0123456789abcdef\n"))
			return
		}
		n := 0
		if c := r.URL.Query().Get("c"); c != "" {
			n, _ = strconv.Atoi(c)
		}
		resp := articlePage{Items: []article{{ID: moreArticleID(n + 1), Title: "sparse " + itoaTest(n+1)}}}
		if n < 12 {
			resp.Continuation = itoaTest(n + 1)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, "reader", "pass"), receipts: newWriteStore("")}
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{})
	if err != nil {
		t.Fatal(err)
	}
	steps := 0
	for v.Sections[0].More != nil && steps < 20 {
		steps++
		v = loadMore(t, a, v)
	}
	if steps != maxViewPages-1 {
		t.Fatalf("more steps=%d, want %d", steps, maxViewPages-1)
	}
	if v.Sections[0].Footer == "" || !strings.Contains(v.Sections[0].Footer, itoaTest(maxViewPages)) {
		t.Fatalf("footer=%q, want disclosure of %d shown rows", v.Sections[0].Footer, maxViewPages)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
}

// When every loaded row is filtered out but the server still reports more pages
// at the hard cap, the empty list must still disclose the truncation.
func TestEmptyTruncatedListShowsLocalizedNotice(t *testing.T) {
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/accounts/ClientLogin" {
				_, _ = w.Write([]byte("Auth=reader/0123456789abcdef0123456789abcdef\n"))
				return
			}
			n := 0
			if c := r.URL.Query().Get("c"); c != "" {
				n, _ = strconv.Atoi(c)
			}
			// An id that fails validItemID is filtered from the rendered rows.
			resp := articlePage{Items: []article{{ID: "not-a-reader-id", Title: "ignored"}}}
			if n < 12 {
				resp.Continuation = strconv.Itoa(n + 1)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(resp)
		}))
		t.Cleanup(srv.Close)
		a := &app{client: newClient(srv.URL, "reader", "pass"), receipts: newWriteStore("")}
		locReq := func(action string, state string, values map[string]string) *ext.UIRequest {
			return &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6, Action: action, State: state, Values: values}}
		}
		v, err := a.page(t.Context(), locReq("", "", nil), pageState{})
		if err != nil {
			t.Fatalf("%s initial: %v", locale, err)
		}
		steps := 0
		for v.Sections[0].More != nil && steps < 20 {
			steps++
			res, aerr := a.action(t.Context(), locReq("more", v.State, v.Sections[0].More.Action.Values))
			if aerr != nil || res.View == nil {
				t.Fatalf("%s more: %v %+v", locale, aerr, res)
			}
			v = res.View
		}
		if steps != maxViewPages-1 {
			t.Fatalf("%s steps=%d want %d", locale, steps, maxViewPages-1)
		}
		if len(v.Sections[0].Items) != 1 || v.Sections[0].Items[0].Type != wire.ComponentEmpty {
			t.Fatalf("%s expected only the empty component, got %+v", locale, v.Sections[0].Items)
		}
		want := textsFor(locale).listTruncatedEmpty
		if v.Sections[0].Footer != want {
			t.Fatalf("%s footer=%q want %q", locale, v.Sections[0].Footer, want)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s CheckView: %v", locale, err)
		}
	}
}
