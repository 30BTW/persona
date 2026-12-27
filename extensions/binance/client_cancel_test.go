package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

// TestPublicCallPreservesCanceledChain ensures a canceled caller keeps
// errors.Is(err, context.Canceled) through the transport layer.
func TestPublicCallPreservesCanceledChain(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	c := newClient(srv.Client(), nil)
	c.hostURL = func(string) string {
		return srv.URL + "/" + "data-api.binance.vision"
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var out struct{}
	err := c.public(ctx, hostPublic, "/api/v3/ping", url.Values{}, &out)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled in chain, got %v", err)
	}
}
