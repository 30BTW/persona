package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestMoreActionRejectsPagePastCap(t *testing.T) {
	f := newMoreHomebox(t, 31)
	a := f.app()
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "more", State: ext.EncodeState(pageState{Page: 1}), Values: map[string]string{"page": "100"}}}
	if _, err := a.action(t.Context(), r); err == nil {
		t.Fatal("more action accepted a page beyond the hard cap")
	}
}

func TestCollectEntitiesStopsOnDuplicateAndEmptyPage(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		page := 1
		fmt.Sscanf(r.URL.Query().Get("page"), "%d", &page)
		if page >= 2 {
			// Simulate a server that repeats page one, then an empty page on a later call.
			if page == 3 {
				_ = json.NewEncoder(w).Encode(entityPage{Items: []entity{}, Page: page, PageSize: 30, Total: 300})
				return
			}
		}
		items := make([]entity, 30)
		for i := range items {
			items[i] = entity{ID: moreEntityID(i + 1), Name: fmt.Sprintf("item %d", i+1), Quantity: 1}
		}
		_ = json.NewEncoder(w).Encode(entityPage{Items: items, Page: 1, PageSize: 30, Total: 300})
	}))
	defer srv.Close()
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	c, _, _ := a.snapshot()

	if _, more, _, err := a.collectEntities(t.Context(), c, "", 3); err != nil {
		t.Fatal(err)
	} else if more {
		t.Fatal("more offered after duplicate/empty early stop")
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("requests=%d, want early stop after duplicate page", got)
	}
}

func TestCreateChoicesFooterWhenMoreThanTwenty(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/entities":
			_ = json.NewEncoder(w).Encode(entityPage{Items: []entity{}, Page: 1, PageSize: 30, Total: 0})
		case "/api/v1/entity-types":
			_ = json.NewEncoder(w).Encode([]entityType{{ID: typeID, Name: "Item", IsLocation: false}})
		case "/api/v1/entities/tree":
			tree := make([]treeItem, 25)
			for i := range tree {
				tree[i] = treeItem{ID: fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1), Name: fmt.Sprintf("Place %d", i+1), Type: "location"}
			}
			_ = json.NewEncoder(w).Encode(tree)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{})
	if err != nil {
		t.Fatal(err)
	}
	if got := len(v.Sections[1].Items); got != 20 {
		t.Fatalf("choice items=%d, want 20", got)
	}
	if v.Sections[1].Footer == "" {
		t.Fatal("missing choices truncation footer")
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
}

func TestTruncatedListWithNoVisibleRowsUsesCountlessMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/entity-types":
			_ = json.NewEncoder(w).Encode([]entityType{{ID: typeID, Name: "Item", IsLocation: false}})
			return
		case "/api/v1/entities/tree":
			_ = json.NewEncoder(w).Encode([]treeItem{{ID: locationID, Name: "Study", Type: "location"}})
			return
		}
		page := 1
		fmt.Sscanf(r.URL.Query().Get("page"), "%d", &page)
		items := make([]entity, 30)
		for i := range items {
			n := (page-1)*30 + i + 1
			items[i] = entity{ID: moreEntityID(n), Name: "archived", Archived: true, Quantity: 1}
		}
		_ = json.NewEncoder(w).Encode(entityPage{Items: items, Page: page, PageSize: 30, Total: 300})
	}))
	defer srv.Close()
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Page: maxInventoryPage})
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Sections[0].Items) != 1 {
		t.Fatalf("items=%d, want a single empty component", len(v.Sections[0].Items))
	}
	// The empty component keeps the ordinary no-match title; the countless
	// truncation notice belongs in the section footer.
	if got := v.Sections[0].Items[0].Title; got != textsFor("en").noItems {
		t.Fatalf("empty title=%q, want %q", got, textsFor("en").noItems)
	}
	wantFooter := textsFor("en").listTruncatedEmpty
	if got := v.Sections[0].Footer; got != wantFooter {
		t.Fatalf("footer=%q, want %q", got, wantFooter)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
}
