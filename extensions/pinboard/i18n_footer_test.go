package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestTruncationFooterChecksInAllLocalesAndUIVersions(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("auth_token") != testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		items := make([]bookmark, 320)
		for i := range items {
			items[i] = bookmark{Href: fmt.Sprintf("https://example.com/%d", i), Description: fmt.Sprintf("B%d", i)}
		}
		_ = json.NewEncoder(w).Encode(items)
	}))
	defer srv.Close()

	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		for _, ui := range []int{1, 3, 6} {
			v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: ui}})
			if err != nil {
				t.Fatalf("%s ui%d: %v", locale, ui, err)
			}
			if v.Sections[0].Footer == "" {
				t.Fatalf("%s ui%d: missing footer", locale, ui)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s ui%d CheckView: %v", locale, ui, err)
			}
		}
	}
}
