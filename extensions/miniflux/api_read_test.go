package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestReadRejectsBlankAndNullBodies(t *testing.T) {
	for _, body := range []string{"", "   ", "\n\t ", "null", "  null  "} {
		t.Run(body, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(body))
			}))
			defer srv.Close()
			c := newClient(srv.URL, "tok")
			if _, err := c.entries(context.Background(), "unread", "", 0, 0); err == nil {
				t.Fatalf("read accepted blank/null body %q", body)
			}
		})
	}
}

func TestReadAcceptsRealJSONBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"total":1,"entries":[{"id":7,"title":"ok"}]}`))
	}))
	defer srv.Close()
	c := newClient(srv.URL, "tok")
	page, err := c.entries(context.Background(), "unread", "", 0, 0)
	if err != nil || len(page.Entries) != 1 || page.Entries[0].ID != 7 {
		t.Fatalf("valid JSON rejected: page=%+v err=%v", page, err)
	}
}
