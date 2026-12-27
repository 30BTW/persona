package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// truncationEdgeServer serves assigned work packages with controllable page
// shapes: oversized returns one page larger than the view cap with no next
// link; short returns fewer than pageSize items per page with a next link;
// empty returns no items while still advertising a next page.
type truncationEdgeServer struct {
	srv      *httptest.Server
	mu       sync.Mutex
	requests int
	mode     string
}

func newTruncationEdgeServer(t *testing.T, mode string) *truncationEdgeServer {
	t.Helper()
	f := &truncationEdgeServer{mode: mode}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.requests++
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/hal+json")
		switch r.URL.Path {
		case "/api/v3/users/me":
			_ = json.NewEncoder(w).Encode(currentUser{ID: 42, Name: "Reader"})
		case "/api/v3/work_packages":
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			var out collection[workPackage]
			switch f.mode {
			case "oversized":
				if offset <= 1 {
					for i := 1; i <= 260; i++ {
						out.Embedded.Elements = append(out.Embedded.Elements, workPackage{ID: int64(i), Subject: "Task " + strconv.Itoa(i)})
					}
				}
			case "short":
				for i := 0; i < 10; i++ {
					id := int64((offset-1)*10 + i + 1)
					out.Embedded.Elements = append(out.Embedded.Elements, workPackage{ID: id, Subject: "Task " + strconv.FormatInt(id, 10)})
				}
				out.Links.NextByOffset = link{Href: "/api/v3/work_packages?offset=" + strconv.Itoa(offset+1)}
			case "empty":
				out.Links.NextByOffset = link{Href: "/api/v3/work_packages?offset=" + strconv.Itoa(offset+1)}
			}
			_ = json.NewEncoder(w).Encode(out)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *truncationEdgeServer) app() *app {
	return &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore("")}
}

func capNotice(v *wire.View) (rows int, notice string) {
	for _, c := range v.Sections[0].Items {
		if c.Type == wire.ComponentRow {
			rows++
		}
		if c.Type == wire.ComponentText {
			notice += c.Text + "\n"
		}
	}
	return rows, notice
}

func TestOversizedFinalPageDisclosesTruncation(t *testing.T) {
	f := newTruncationEdgeServer(t, "oversized")
	v, err := f.app().page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Offset: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("CheckView with 250 rows plus notice: %v", err)
	}
	rows, notice := capNotice(v)
	if rows != maxViewWorkPackages {
		t.Fatalf("rows=%d, want %d", rows, maxViewWorkPackages)
	}
	if !strings.Contains(notice, "first 250") {
		t.Fatalf("expected truncation notice for dropped elements, got %q", notice)
	}
	if v.Sections[0].More != nil {
		t.Fatal("no next link must not offer Load more")
	}
}

func TestShortPagesAtFetchCapShowActualCount(t *testing.T) {
	f := newTruncationEdgeServer(t, "short")
	v, err := f.app().page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Offset: 5})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	rows, notice := capNotice(v)
	if rows != 50 {
		t.Fatalf("rows=%d, want 50", rows)
	}
	if strings.Contains(notice, "250") {
		t.Fatalf("notice claimed 250 although only 50 rendered: %q", notice)
	}
	if !strings.Contains(notice, "first 50") {
		t.Fatalf("notice should state the actual 50 shown, got %q", notice)
	}
}

func TestEmptyPagesAtFetchCapDoNotMisstateCount(t *testing.T) {
	f := newTruncationEdgeServer(t, "empty")
	v, err := f.app().page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Offset: 5})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	_, notice := capNotice(v)
	if strings.Contains(notice, "250") || strings.Contains(notice, "first 0") {
		t.Fatalf("empty result must not claim a numeric cap: %q", notice)
	}
	if !strings.Contains(notice, "could not be loaded") {
		t.Fatalf("expected an accurate non-numeric disclosure, got %q", notice)
	}
}

func TestTruncationNoticesPassCheckViewAllLocales(t *testing.T) {
	for _, mode := range []string{"oversized", "short", "empty"} {
		f := newTruncationEdgeServer(t, mode)
		offset := 5
		if mode == "oversized" {
			offset = 1
		}
		for _, locale := range []string{"en", "ja", "zh-Hans"} {
			v, err := f.app().page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{Offset: offset})
			if err != nil {
				t.Fatalf("%s %s: %v", mode, locale, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s %s CheckView: %v", mode, locale, err)
			}
		}
	}
}
