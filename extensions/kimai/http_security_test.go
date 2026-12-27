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

func bodyServer(t *testing.T, status int, body string, path func(*http.Request) bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if path != nil && !path(r) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestJSONReadsRejectEmptyOrNull(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"empty 200", http.StatusOK, ""},
		{"whitespace 200", http.StatusOK, "   \n"},
		{"null 200", http.StatusOK, "null"},
		{"204", http.StatusNoContent, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := bodyServer(t, tc.status, tc.body, func(r *http.Request) bool {
				return r.URL.Path == "/api/timesheets/active"
			})
			c := newClient(srv.URL, testToken)
			if _, err := c.timesheets(context.Background(), "active", 1); err == nil {
				t.Fatal("empty/null JSON read was accepted")
			}
		})
	}
}

func TestWriteAcceptsEmptyAcknowledgement(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/users/me":
			_ = jsonEncode(w, map[string]any{"timezone": "Asia/Shanghai"})
		case "/api/timesheets":
			w.WriteHeader(http.StatusCreated)
			// Empty body: some Kimai versions acknowledge creates without JSON.
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	_, err := a.doAction(context.Background(), "empty-write-1", "kimai_create_timesheet",
		[]byte(`{"project_id":7,"activity_id":3,"begin":"2026-11-10T10:00:00Z"}`))
	if err != nil {
		t.Fatalf("empty 201 write acknowledgement rejected: %v", err)
	}
}

func TestCanceledTransportErrorKeepsCancelChain(t *testing.T) {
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
	go func() {
		_, err := c.timesheets(ctx, "active", 1)
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("request never reached server")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err=%v does not preserve context.Canceled chain", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled request did not return")
	}
}

func TestStatusRedactsSecretsAndClips(t *testing.T) {
	a := &app{client: newClient("https://kimai.example.com", "secret-token")}
	a.lastErr = errors.New(`Get "http://proxyuser:proxypass@127.0.0.1:9/proxy": Authorization: Bearer secret-token`)
	st := a.status()
	msg, _ := st["error"].(string)
	for _, leak := range []string{"secret-token", "proxypass", "proxyuser"} {
		if strings.Contains(msg, leak) {
			t.Fatalf("status error leaks %q: %s", leak, msg)
		}
	}
	if !strings.Contains(msg, "[REDACTED]") {
		t.Fatalf("expected redaction marker, got %q", msg)
	}
}
