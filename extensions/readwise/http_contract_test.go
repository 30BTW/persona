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

func TestHTTPReadResponsesFailClosed(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/empty":
			w.WriteHeader(http.StatusOK)
		case "/whitespace":
			_, _ = w.Write([]byte(" \n\t"))
		case "/null":
			_, _ = w.Write([]byte("null"))
		case "/no-content":
			w.WriteHeader(http.StatusNoContent)
		case "/valid":
			_, _ = w.Write([]byte(`{"id":"doc-1"}`))
		case "/write-empty":
			w.WriteHeader(http.StatusOK)
		case "/write-no-content":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	c := newClient(server.URL, testToken)
	for _, path := range []string{"/empty", "/whitespace", "/null", "/no-content"} {
		var out document
		if err := c.do(context.Background(), http.MethodGet, path, nil, nil, &out); err == nil {
			t.Fatalf("read path %s accepted an empty response", path)
		}
	}
	var out document
	if err := c.do(context.Background(), http.MethodGet, "/valid", nil, nil, &out); err != nil || out.ID != "doc-1" {
		t.Fatalf("valid read failed: %+v %v", out, err)
	}
	for _, path := range []string{"/write-empty", "/write-no-content"} {
		if err := c.do(context.Background(), http.MethodPatch, path, nil, nil, nil); err != nil {
			t.Fatalf("write path %s rejected empty response: %v", path, err)
		}
	}
}

func TestHTTPContextCanceledIsNotWrapped(t *testing.T) {
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
	}))
	defer server.Close()

	c := newClient(server.URL, testToken)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		var out document
		done <- c.do(ctx, http.MethodGet, "/slow", nil, nil, &out)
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

func TestStatusRedactsURLUserInfoAndToken(t *testing.T) {
	a := newApp()
	a.client.token = "secret-token"
	a.mu.Lock()
	a.lastErr = errors.New("fetch failed: https://user:pass@example.com/path?token=secret-token")
	a.mu.Unlock()

	status := a.status()
	msg, _ := status["error"].(string)
	if msg == "" {
		t.Fatal("missing error message")
	}
	if strings.Contains(msg, "pass") || strings.Contains(msg, "secret-token") {
		t.Fatalf("status leaked credentials: %q", msg)
	}
}

func TestRedactURLUserInfoCoversAtSignInPassword(t *testing.T) {
	raw := "https://user:p@ss@example.com/path?x=1"
	got := redactSecrets(raw, "")
	if strings.Contains(got, "p@ss") || strings.Contains(got, "user:") {
		t.Fatalf("userinfo leaked: %q", got)
	}
}
