package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestCollectWorkPackagesBoundsFetchesForCraftedOffset(t *testing.T) {
	var mu sync.Mutex
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/hal+json")
		var out collection[workPackage]
		// An abnormal server keeps advertising a next page while returning no
		// elements. Without a page cap a crafted huge offset would fan out
		// unbounded sequential requests.
		out.Links.NextByOffset = link{Href: "/api/v3/work_packages?offset=2"}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)

	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	items, more, truncated, err := a.collectWorkPackages(context.Background(), 42, 100000)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 {
		t.Fatalf("unexpected items: %d", len(items))
	}
	if !truncated {
		t.Fatal("expected the page bound to be reported as truncated")
	}
	if more {
		t.Fatal("Load more must not be offered after the fetch bound")
	}
	mu.Lock()
	got := requests
	mu.Unlock()
	if got != maxViewWorkPackages/workPackagePageSize {
		t.Fatalf("fetched %d pages, want exactly %d", got, maxViewWorkPackages/workPackagePageSize)
	}
}
