package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func newFullArchiveServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("auth_token") != testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		items := make([]bookmark, pageSize)
		for i := range items {
			items[i] = bookmark{
				Href:        fmt.Sprintf("https://example.com/%s-%d", r.URL.Query().Get("start"), i),
				Description: fmt.Sprintf("Bookmark %d", i),
			}
		}
		_ = json.NewEncoder(w).Encode(items)
	}))
}

func TestArchiveCapHidesMoreAndShowsLimitFooter(t *testing.T) {
	srv := newFullArchiveServer(t)
	defer srv.Close()
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}

	// A normal page still offers Load more and has no cap footer.
	normal, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6,
		State: ext.EncodeState(pageState{Mode: "archive", Start: 0}),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if normal.Sections[0].More == nil {
		t.Fatal("expected Load more on a non-final page")
	}
	if normal.Sections[0].Footer != "" {
		t.Fatalf("unexpected footer on a normal page: %q", normal.Sections[0].Footer)
	}

	// At the archive cap the page is full but another page would be rejected.
	// The dead More button must be hidden and a trilingual limit footer shown.
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		for _, ui := range []int{1, 3, 6} {
			v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: locale, UIVersion: ui,
				State: ext.EncodeState(pageState{Mode: "archive", Start: maxArchiveStart}),
			}})
			if err != nil {
				t.Fatalf("%s ui%d: %v", locale, ui, err)
			}
			if v.Sections[0].More != nil {
				t.Fatalf("%s ui%d: More shown at the archive cap", locale, ui)
			}
			if v.Sections[0].Footer == "" {
				t.Fatalf("%s ui%d: missing archive limit footer", locale, ui)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s ui%d CheckView: %v", locale, ui, err)
			}
		}
	}
}

func TestPinboardAllNextStartRespectsArchiveCap(t *testing.T) {
	srv := newFullArchiveServer(t)
	defer srv.Close()
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}

	normal, err := a.callTool(t.Context(), "pinboard_all", json.RawMessage(`{"start":0}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(normal, "Next start: 50") {
		t.Fatalf("normal page should suggest next start 50: %s", normal)
	}

	capped, err := a.callTool(t.Context(), "pinboard_all",
		json.RawMessage(fmt.Sprintf(`{"start":%d}`, maxArchiveStart)))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(capped, fmt.Sprintf("Next start: %d", maxArchiveStart+pageSize)) {
		t.Fatalf("capped page suggested an out-of-range next start: %s", capped)
	}
	if !strings.Contains(capped, "Archive limit reached") {
		t.Fatalf("capped page should state the archive limit was reached: %s", capped)
	}
}
