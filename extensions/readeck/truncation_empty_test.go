package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// allDeletedReadeck serves maxViewPages pages of renderable-id bookmarks that
// are all filtered out (deleted) while every page still offers a next link.
type allDeletedReadeck struct {
	srv *httptest.Server
}

func newAllDeletedReadeck(t *testing.T) *allDeletedReadeck {
	t.Helper()
	f := &allDeletedReadeck{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		offset := 0
		fmt.Sscanf(r.URL.Query().Get("offset"), "%d", &offset)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Link", fmt.Sprintf(`<%s/api/bookmarks?offset=%d&limit=30>; rel="next"`, f.srv.URL, offset+30))
		items := make([]bookmark, 30)
		for i := range items {
			items[i] = bookmark{ID: fmt.Sprintf("del_%d_%d", offset, i), Title: "Deleted", IsDeleted: true}
		}
		_ = json.NewEncoder(w).Encode(items)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *allDeletedReadeck) app() *app {
	return &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore("")}
}

// When every fetched page is filtered out but the page cap is reached with more
// links, the list is truncated with zero visible rows. The notice must not
// claim a fabricated count (it previously rendered "first 1" because the empty
// placeholder component was counted).
func TestAllFilteredPagesTruncationNoticeHasNoFakeCount(t *testing.T) {
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		for _, uiVersion := range []int{1, 3, 6} {
			f := newAllDeletedReadeck(t)
			a := f.app()
			req := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: uiVersion}}
			v, err := a.page(context.Background(), req, pageState{Offset: 270})
			if err != nil {
				t.Fatalf("%s ui=%d: %v", locale, uiVersion, err)
			}
			rows := 0
			hasEmpty := false
			for _, c := range v.Sections[0].Items {
				if c.Action != nil {
					rows++
				}
				if uiVersion >= minEmptyUIVersion {
					if c.Type == wire.ComponentEmpty && c.Title == textsFor(locale).noBookmarks {
						hasEmpty = true
					}
				} else if c.Type == wire.ComponentText && c.Text == textsFor(locale).noBookmarks {
					hasEmpty = true
				}
			}
			if rows != 0 || !hasEmpty {
				t.Fatalf("%s ui=%d: rows=%d hasEmpty=%v, want 0 rows plus empty placeholder", locale, uiVersion, rows, hasEmpty)
			}
			footer := v.Sections[0].Footer
			if footer == "" {
				t.Fatalf("%s ui=%d: missing truncation notice when all pages were filtered", locale, uiVersion)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s ui=%d: CheckView: %v", locale, uiVersion, err)
			}
			if locale == "en" && footer != "More bookmarks exist, but none of the loaded pages can be shown. Search or narrow the view." {
				t.Fatalf("en notice = %q", footer)
			}
		}
	}
}
