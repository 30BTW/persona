package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

// TestUpstreamInvalidJSONAndCommentsFailureRecordStatus reproduces two status
// blind spots:
//  1. Upstream HTTP 200 with corrupt/HTML non-JSON ("DEV returned invalid JSON")
//     was silently ignored by app.record because it matched strings.Contains(..., "invalid").
//  2. When article detail succeeds (or hits cache) and comments fail with an
//     upstream error, neither devto_read nor the UI detail page recorded the error.
func TestUpstreamInvalidJSONAndCommentsFailureRecordStatus(t *testing.T) {
	t.Run("upstream_invalid_json_sets_error_status", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html>502 bad gateway</html>"))
		}))
		defer srv.Close()

		a := &app{client: newClient(srv.URL)}
		if _, err := a.callTool(t.Context(), "devto_articles", json.RawMessage(`{}`)); err == nil {
			t.Fatal("expected error for non-JSON upstream body")
		}
		if st := a.status(); st["state"] != "error" {
			t.Fatalf("status after invalid JSON upstream response = %+v, want error", st)
		}
	})

	t.Run("comments_failure_records_status_in_tool_and_ui", func(t *testing.T) {
		var failComments atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if strings.HasPrefix(r.URL.Path, "/api/comments") {
				if failComments.Load() {
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_, _ = w.Write([]byte(`{"id":42,"title":"Go","url":"https://dev.to/u/go","user":{"name":"A","username":"a"}}`))
		}))
		defer srv.Close()

		a := &app{client: newClient(srv.URL + "/api")}
		failComments.Store(true)

		if _, err := a.callTool(t.Context(), "devto_read", json.RawMessage(`{"id":42}`)); err == nil {
			t.Fatal("expected comments failure in devto_read")
		}
		if st := a.status(); st["state"] != "error" {
			t.Fatalf("status after devto_read comments failure = %+v, want error", st)
		}

		// Recover, then fail comments in UI detail view while article hits cache.
		failComments.Store(false)
		if _, err := a.callTool(t.Context(), "devto_read", json.RawMessage(`{"id":42}`)); err != nil {
			t.Fatal(err)
		}
		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("status after recovery = %+v, want ok", st)
		}

		// Clear comments cache entry only, keeping article cached, then fail comments in UI detail.
		a.client.mu.Lock()
		delete(a.client.cache, "/comments?a_id=42")
		a.client.mu.Unlock()
		failComments.Store(true)

		_, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale:    "en",
			UIVersion: 6,
			State:     ext.EncodeState(pageState{Mode: "detail", ArticleID: 42}),
		}})
		if err == nil {
			t.Fatal("expected comments failure in UI detail render")
		}
		if st := a.status(); st["state"] != "error" {
			t.Fatalf("status after UI detail comments failure = %+v, want error", st)
		}
	})
}

// TestRedactSecretsCoversEqualsHeadersAndEscapedProxyPassword verifies that
// equals-delimited auth headers and URL-escaped proxy passwords from env are
// scrubbed before entering status.
func TestRedactSecretsCoversEqualsHeadersAndEscapedProxyPassword(t *testing.T) {
	pass := "p+w/sec=99"
	t.Setenv("HTTPS_PROXY", "http://alice:"+url.QueryEscape(pass)+"@proxy.example:8080")

	raw := "Authorization=Bearer top-secret-eq X-API-Key=key-eq-42 q=" + url.QueryEscape(pass)
	got := redactSecrets(raw)
	for _, leaked := range []string{"top-secret-eq", "key-eq-42", pass, url.QueryEscape(pass)} {
		if strings.Contains(got, leaked) {
			t.Errorf("redactSecrets leaked %q in %q", leaked, got)
		}
	}
}

// TestRecordHealthClassificationProperty verifies across arbitrary sequences
// of upstream failures (including invalid JSON and comments errors) and
// non-upstream errors (cancel, not found, local input validation) that status
// reflects only upstream health.
func TestRecordHealthClassificationProperty(t *testing.T) {
	var mode atomic.Int32 // 0=ok, 1=invalid_json, 2=502, 3=404
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load() {
		case 1:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html>broken</html>"))
		case 2:
			w.WriteHeader(http.StatusBadGateway)
		case 3:
			w.WriteHeader(http.StatusNotFound)
		default:
			w.Header().Set("Content-Type", "application/json")
			if strings.HasPrefix(r.URL.Path, "/api/articles/") {
				_, _ = w.Write([]byte(`{"id":7,"title":"T","url":"https://dev.to/u/t","user":{"name":"U","username":"u"}}`))
			} else if strings.HasPrefix(r.URL.Path, "/api/comments") {
				_, _ = w.Write([]byte(`[]`))
			} else {
				_, _ = w.Write([]byte(`[]`))
			}
		}
	}))
	defer srv.Close()

	rapid.Check(t, func(rt *rapid.T) {
		a := &app{client: newClient(srv.URL + "/api")}
		wantErr := false
		steps := rapid.IntRange(1, 12).Draw(rt, "steps")
		for i := 0; i < steps; i++ {
			// Clear cache so each step hits the server with the selected mode.
			a.client.mu.Lock()
			clear(a.client.cache)
			a.client.mu.Unlock()

			_, gen := a.snapshot()
			switch rapid.IntRange(0, 5).Draw(rt, "op") {
			case 0: // ok
				mode.Store(0)
				if _, err := a.callTool(t.Context(), "devto_articles", json.RawMessage(`{}`)); err != nil {
					rt.Fatalf("step %d: ok call failed: %v", i, err)
				}
				wantErr = false
			case 1: // upstream invalid JSON
				mode.Store(1)
				_, _ = a.callTool(t.Context(), "devto_articles", json.RawMessage(`{}`))
				wantErr = true
			case 2: // upstream 502
				mode.Store(2)
				_, _ = a.callTool(t.Context(), "devto_articles", json.RawMessage(`{}`))
				wantErr = true
			case 3: // 404 not found (must not poison)
				mode.Store(3)
				_, _ = a.callTool(t.Context(), "devto_read", json.RawMessage(`{"id":7}`))
			case 4: // canceled (must not poison)
				a.record(gen, context.Canceled)
			case 5: // local validation error via client.articles (must not poison)
				_, err := a.client.articles(t.Context(), "", 99)
				a.record(gen, err)
			}

			gotState := a.status()["state"]
			wantState := "ok"
			if wantErr {
				wantState = "error"
			}
			if gotState != wantState {
				rt.Fatalf("step %d: status state = %v, want %s (status=%+v)", i, gotState, wantState, a.status())
			}
		}
	})
}
