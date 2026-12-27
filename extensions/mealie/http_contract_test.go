package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHardeningReadNullBodyFailsClosed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch strings.TrimPrefix(r.URL.Path, "/api") {
		case "/null":
			_, _ = w.Write([]byte("null"))
		case "/empty":
			w.WriteHeader(http.StatusOK)
		case "/no-content":
			w.WriteHeader(http.StatusNoContent)
		case "/write-empty":
			w.WriteHeader(http.StatusOK)
		case "/write-no-content":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := newClient(srv.URL, testToken)
	for _, p := range []string{"/null", "/empty", "/no-content"} {
		var out recipePage
		if err := c.do(context.Background(), http.MethodGet, p, nil, nil, &out, false); err == nil {
			t.Fatalf("read %s accepted an empty/null response", p)
		}
	}

	// Write endpoints may return an empty body or 204; the caller validates the slug.
	for _, p := range []string{"/write-empty", "/write-no-content"} {
		var slug string
		if err := c.do(context.Background(), http.MethodPost, p, nil, map[string]string{"url": "https://example.com"}, &slug, true); err != nil {
			t.Fatalf("write %s rejected an empty response: %v", p, err)
		}
	}
}

func TestHardeningContextCanceledPreservesChain(t *testing.T) {
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"items":[]}`))
		flusher, _ := w.(http.Flusher)
		if flusher != nil {
			flusher.Flush()
		}
		close(started)
		<-r.Context().Done()
	}))
	defer srv.Close()

	c := newClient(srv.URL, testToken)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		var out recipePage
		done <- c.do(ctx, http.MethodGet, "/recipes", nil, nil, &out, false)
	}()
	<-started
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled request error = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled request did not return")
	}
}
