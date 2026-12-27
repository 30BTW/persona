package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestJSONReadsRejectEmptyNullAndNoContent(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		call   func(*client) error
	}{
		{"articles empty 200", http.StatusOK, "", func(c *client) error { _, e := c.articles(context.Background(), "", 1); return e }},
		{"articles whitespace 200", http.StatusOK, "  \n", func(c *client) error { _, e := c.articles(context.Background(), "", 1); return e }},
		{"articles null 200", http.StatusOK, "null", func(c *client) error { _, e := c.articles(context.Background(), "", 1); return e }},
		{"articles created 201", http.StatusCreated, "[]", func(c *client) error { _, e := c.articles(context.Background(), "", 1); return e }},
		{"articles 204", http.StatusNoContent, "", func(c *client) error { _, e := c.articles(context.Background(), "", 1); return e }},
		{"article null 200", http.StatusOK, "null", func(c *client) error { _, e := c.article(context.Background(), 101); return e }},
		{"article 204", http.StatusNoContent, "", func(c *client) error { _, e := c.article(context.Background(), 101); return e }},
		{"comments null 200", http.StatusOK, "null", func(c *client) error { _, e := c.comments(context.Background(), 101); return e }},
		{"comments 204", http.StatusNoContent, "", func(c *client) error { _, e := c.comments(context.Background(), 101); return e }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			c := newClient(srv.URL)
			if err := tc.call(c); err == nil {
				t.Fatal("empty/null/non-200 JSON response accepted as a value")
			}
		})
	}
}

func TestCanceledReadPreservesChainAndSkipsRecord(t *testing.T) {
	entered := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	}))
	defer srv.Close()
	c := newClient(srv.URL)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := c.articles(ctx, "", 1)
		done <- err
	}()
	select {
	case <-entered:
	case <-t.Context().Done():
		t.Fatal("request never reached server")
	}
	cancel()
	var err error
	select {
	case err = <-done:
	case <-t.Context().Done():
		t.Fatal("canceled read did not return")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v want wrapped context.Canceled", err)
	}

	a := &app{client: c}
	_, gen := a.snapshot()
	a.record(gen, err)
	if _, present := a.status()["error"]; present {
		t.Fatalf("canceled read polluted status: %v", a.status())
	}
}

func TestStatusRedactsURLUserInfoAndAuth(t *testing.T) {
	a := newApp()
	a.mu.Lock()
	a.lastErr = errors.New(`Get "https://proxyuser:proxypass@dev.to/api/x": Authorization: Bearer secret-token`)
	a.mu.Unlock()
	out := a.status()
	msg, _ := out["error"].(string)
	for _, leak := range []string{"proxyuser", "proxypass", "secret-token"} {
		if strings.Contains(msg, leak) {
			t.Fatalf("status error leaks %q: %s", leak, msg)
		}
	}
	if !strings.Contains(msg, "[REDACTED]") {
		t.Fatalf("expected redaction marker: %s", msg)
	}
	if len([]rune(msg)) > 200 {
		t.Fatalf("status error %d runes exceeds 200", len([]rune(msg)))
	}
}

func TestRedactURLUserInfoAndHeaderForms(t *testing.T) {
	for _, raw := range []string{
		`https://user:p@ssword@dev.to/api`,
		`https://proxyuser:proxypass@127.0.0.1:1/`,
	} {
		got := redactURLUserInfo(raw)
		if strings.Contains(got, "ssword") || strings.Contains(got, "proxypass") {
			t.Fatalf("userinfo password leaked in %q -> %q", raw, got)
		}
		if !strings.Contains(got, "[REDACTED]@") {
			t.Fatalf("userinfo not redacted in %q -> %q", raw, got)
		}
	}
	got := redactSecrets("header: Proxy-Authorization: Basic dXNlcjpwYXNz and Authorization: Bearer tok-123")
	for _, leak := range []string{"dXNlcjpwYXNz", "tok-123"} {
		if strings.Contains(got, leak) {
			t.Fatalf("header credential leaked: %s in %s", leak, got)
		}
	}
}
