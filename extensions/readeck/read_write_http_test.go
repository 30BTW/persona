package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Reads must fail closed when the server answers 200 with an empty or empty
// object body: a missing bookmark must not render as a fabricated empty row.
func TestReadFailClosedOnEmptySuccessBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/bookmarks":
			w.WriteHeader(http.StatusOK) // empty body, no JSON array
		case "/api/bookmarks/bm_empty":
			w.WriteHeader(http.StatusOK) // empty body
		case "/api/bookmarks/bm_null":
			_, _ = w.Write([]byte(`null`))
		case "/api/bookmarks/bm_obj":
			_, _ = w.Write([]byte(`{}`))
		case "/api/bookmarks/bm_empty/annotations":
			w.WriteHeader(http.StatusOK) // empty body
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := newClient(srv.URL, testToken)
	ctx := context.Background()

	if _, err := c.bookmarks(ctx, "unread", "", 0); err == nil {
		t.Fatal("bookmarks accepted an empty 200 body")
	}
	for _, id := range []string{"bm_empty", "bm_null", "bm_obj"} {
		if _, err := c.bookmark(ctx, id); err == nil {
			t.Fatalf("bookmark %q accepted an empty/empty-object 200 body", id)
		}
	}
	if _, err := c.highlights(ctx, "bm_empty"); err == nil {
		t.Fatal("highlights accepted an empty 200 body")
	}
}

// Writes must still accept legal empty success responses: 204 and an empty 200.
func TestWriteAcceptsEmptySuccessResponses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodPatch && r.URL.Path == "/api/bookmarks/bm_42":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPatch && r.URL.Path == "/api/bookmarks/bm_43":
			w.WriteHeader(http.StatusOK) // empty 200
		case r.Method == http.MethodPost && r.URL.Path == "/api/bookmarks":
			w.Header().Set("Bookmark-Id", "bm_new")
			w.WriteHeader(http.StatusOK) // empty 200 body
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := newClient(srv.URL, testToken)
	ctx := context.Background()

	progress := 10
	if err := c.updateReading(ctx, "bm_42", &progress, nil, nil); err != nil {
		t.Fatalf("204 update rejected: %v", err)
	}
	if err := c.updateReading(ctx, "bm_43", &progress, nil, nil); err != nil {
		t.Fatalf("empty 200 update rejected: %v", err)
	}
	if id, err := c.save(ctx, "https://example.com/a", "", nil); err != nil || id != "bm_new" {
		t.Fatalf("empty 200 create failed: id=%q err=%v", id, err)
	}
}
