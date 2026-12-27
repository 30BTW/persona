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

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRedactSecretsScansOriginalBytes(t *testing.T) {
	c := newClient("http://127.0.0.1:9428", "secret-token")
	c.http.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New(`Get "http://proxyuser:proxypass@127.0.0.1:9428/x": Bearer secret-token`)
	})
	err := c.do(context.Background(), http.MethodGet, "/x", nil, nil, nil, true)
	if err == nil {
		t.Fatal("expected transport error")
	}
	msg := err.Error()
	for _, leak := range []string{"secret-token", "proxypass", "proxyuser"} {
		if strings.Contains(msg, leak) {
			t.Fatalf("error leaks %q: %s", leak, msg)
		}
	}
	if !strings.Contains(msg, "[REDACTED]") {
		t.Fatalf("expected redaction marker: %s", msg)
	}

	t.Setenv("HTTP_PROXY", "http://envuser:envpass@proxy.example:8080")
	got := redactSecrets("dial http://envuser:envpass@proxy.example:8080", "")
	if strings.Contains(got, "envpass") || strings.Contains(got, "envuser") {
		t.Fatalf("proxy credentials leaked: %s", got)
	}
}

func TestRedactURLUserInfoStopsAtAuthorityTerminators(t *testing.T) {
	for _, raw := range []string{
		`http://user:pass@host/path`,
		`http://user:pass@host)tail`,
		`http://user:pass@host]tail`,
		"http://user:pass@host\\tail",
		"http://user:pass@host\ntail",
		"http://user:pass@host\rtail",
	} {
		got := redactURLUserInfo(raw)
		if strings.Contains(got, "pass") {
			t.Fatalf("userinfo password leaked in %q -> %q", raw, got)
		}
		if !strings.Contains(got, "[REDACTED]@") {
			t.Fatalf("userinfo not redacted in %q -> %q", raw, got)
		}
	}
}

func TestRedactAuthorizationHeaderWithoutBearerPrefix(t *testing.T) {
	got := redactSecrets(`header: Authorization: raw-secret-value and Bearer another-token`, "")
	if strings.Contains(got, "raw-secret-value") || strings.Contains(got, "another-token") {
		t.Fatalf("authorization values leaked: %s", got)
	}
}

func responseClient(t *testing.T, status int, body string) *client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return newClient(srv.URL, testToken)
}

func TestJSONReadsRejectEmptyOrNullResponses(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		call   func(*client) error
	}{
		{"links empty 200", http.StatusOK, "", func(c *client) error { _, e := c.links(context.Background(), "unread", "", 0); return e }},
		{"links whitespace 200", http.StatusOK, "   \n", func(c *client) error { _, e := c.links(context.Background(), "unread", "", 0); return e }},
		{"links null 200", http.StatusOK, "null", func(c *client) error { _, e := c.links(context.Background(), "unread", "", 0); return e }},
		{"links 204", http.StatusNoContent, "", func(c *client) error { _, e := c.links(context.Background(), "unread", "", 0); return e }},
		{"link null 200", http.StatusOK, "null", func(c *client) error { _, e := c.link(context.Background(), "link-1"); return e }},
		{"link 204", http.StatusNoContent, "", func(c *client) error { _, e := c.link(context.Background(), "link-1"); return e }},
		{"highlights empty 200", http.StatusOK, "", func(c *client) error { _, e := c.highlights(context.Background(), "link-1", 0); return e }},
		{"highlights 204", http.StatusNoContent, "", func(c *client) error { _, e := c.highlights(context.Background(), "link-1", 0); return e }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := responseClient(t, tc.status, tc.body)
			if err := tc.call(c); err == nil {
				t.Fatal("empty/null JSON read response was accepted as a zero value")
			}
		})
	}
}

func TestTextAndWriteCallsAcceptEmptyResponses(t *testing.T) {
	// Plain-text content may be empty and 204 is normal.
	for _, tc := range []struct {
		name   string
		status int
	}{{"content empty 200", http.StatusOK}, {"content 204", http.StatusNoContent}} {
		t.Run(tc.name, func(t *testing.T) {
			c := responseClient(t, tc.status, "")
			text, err := c.content(context.Background(), "link-1")
			if err != nil || text != "" {
				t.Fatalf("content = %q err=%v", text, err)
			}
		})
	}
	// Write acknowledgements may be empty or 204.
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{{"update empty 200", http.StatusOK, ""}, {"update 204", http.StatusNoContent, ""}, {"update null 200", http.StatusOK, "null"}} {
		t.Run(tc.name, func(t *testing.T) {
			c := responseClient(t, tc.status, tc.body)
			if _, err := c.update(context.Background(), "link-1", map[string]any{"read": true}); err != nil {
				t.Fatalf("write ack rejected: %v", err)
			}
		})
	}
}

func TestCanceledReadPreservesContextErrorAndSkipsRecord(t *testing.T) {
	entered := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	c := newClient(srv.URL, testToken)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	var readErr error
	go func() {
		_, err := c.links(ctx, "unread", "", 0)
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("request never reached server")
	}
	cancel()
	select {
	case readErr = <-done:
		if !errors.Is(readErr, context.Canceled) {
			t.Fatalf("err=%v want wrapped context.Canceled", readErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled read did not return")
	}

	a := &app{client: c, receipts: newWriteStore("")}
	a.record(c, readErr)
	if _, present := a.status()["error"]; present {
		t.Fatalf("canceled read polluted lastErr: %v", a.status())
	}
}
