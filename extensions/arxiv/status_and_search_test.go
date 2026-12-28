package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

// TestNonUpstreamErrorsDoNotPoisonConnectorStatus verifies that caller
// cancellation, local input validation failures, and missing-paper lookups do
// not flip connector.status to "error", while real upstream failures still do.
func TestNonUpstreamErrorsDoNotPoisonConnectorStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/atom+xml")
		if r.URL.Query().Get("id_list") == "2501.99999" {
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><feed xmlns="http://www.w3.org/2005/Atom"></feed>`))
			return
		}
		_, _ = w.Write([]byte(sampleAtom))
	}))
	defer srv.Close()

	a := &app{client: newClient(srv.URL)}

	// Prime healthy state.
	if _, err := a.callTool(t.Context(), "arxiv_search", json.RawMessage(`{"recent":true}`)); err != nil {
		t.Fatal(err)
	}
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("initial status = %+v, want ok", st)
	}

	// 1. Canceled request must not poison health.
	cctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := a.callTool(cctx, "arxiv_search", json.RawMessage(`{"query":"llm"}`)); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled call err = %v, want context.Canceled", err)
	}
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("status poisoned by context.Canceled: %+v", st)
	}
	a.record(context.Canceled)
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("a.record(context.Canceled) poisoned status: %+v", st)
	}

	// 2. Local validation errors must not poison health.
	for _, tc := range []struct {
		tool, args string
	}{
		{"arxiv_search", `{"start":-5}`},
		{"arxiv_paper", `{"paper_id":"not-a-valid-id"}`},
	} {
		if _, err := a.callTool(t.Context(), tc.tool, json.RawMessage(tc.args)); err == nil {
			t.Fatalf("%s(%s) unexpectedly succeeded", tc.tool, tc.args)
		}
		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("%s(%s) poisoned status: %+v", tc.tool, tc.args, st)
		}
	}

	// 3. Valid paper ID that does not exist on arXiv must not poison health.
	if _, err := a.callTool(t.Context(), "arxiv_paper", json.RawMessage(`{"paper_id":"2501.99999"}`)); err == nil {
		t.Fatal("missing paper unexpectedly succeeded")
	}
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("missing paper lookup poisoned status: %+v", st)
	}

	// 4. Real upstream outage MUST still mark connector.status as error.
	srv.Close()
	if _, err := a.callTool(t.Context(), "arxiv_search", json.RawMessage(`{"query":"llm"}`)); err == nil {
		t.Fatal("expected outage error")
	}
	if st := a.status(); st["state"] != "error" {
		t.Fatalf("status during outage = %+v, want error", st)
	}
}

// TestWhitespaceSearchFallsBackToRecent verifies that whitespace-only queries
// in both the UI search action and arxiv_search fall back to recent papers
// instead of failing with "search text is required" and poisoning status.
func TestWhitespaceSearchFallsBackToRecent(t *testing.T) {
	srv, queries := newStrictArxiv(t)
	a := &app{client: newClient(srv.URL)}

	res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale:    "en",
		UIVersion: 6,
		Action:    "search",
		Values:    map[string]string{"q": "   \t  "},
	}})
	if err != nil || res.View == nil {
		t.Fatalf("UI whitespace search failed: view=%v err=%v", res, err)
	}
	if res.View.Search == nil || res.View.Search.Value != "" {
		t.Fatalf("UI whitespace search left untrimmed query: %+v", res.View.Search)
	}

	text, err := a.callTool(t.Context(), "arxiv_search", json.RawMessage(`{"query":"   \t\n  "}`))
	if err != nil || !strings.Contains(text, "Preserving Reading Context") {
		t.Fatalf("tool whitespace search failed: err=%v text=%q", err, text)
	}
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("whitespace search poisoned status: %+v", st)
	}
	for _, q := range queries() {
		if q != allCategories {
			t.Fatalf("sent search_query %q, want %q", q, allCategories)
		}
	}
}

// TestConnectorHealthAndWhitespaceQueryProperty checks across arbitrary
// sequences of successes, cancellations, validation errors, missing papers,
// whitespace searches, and upstream faults that status["state"] reflects only
// upstream health.
func TestConnectorHealthAndWhitespaceQueryProperty(t *testing.T) {
	var failNext atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failNext.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/atom+xml")
		if r.URL.Query().Get("id_list") == "2501.99999" {
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><feed xmlns="http://www.w3.org/2005/Atom"></feed>`))
			return
		}
		_, _ = w.Write([]byte(sampleAtom))
	}))
	defer srv.Close()

	rapid.Check(t, func(rt *rapid.T) {
		a := &app{client: newClient(srv.URL)}
		wantErr := false
		steps := rapid.IntRange(1, 12).Draw(rt, "steps")
		for i := 0; i < steps; i++ {
			failNext.Store(false)
			switch rapid.IntRange(0, 5).Draw(rt, "op") {
			case 0: // success (including random whitespace query)
				spaces := strings.Repeat(" ", rapid.IntRange(0, 4).Draw(rt, "spaces"))
				args, _ := json.Marshal(map[string]any{"query": spaces})
				if _, err := a.callTool(t.Context(), "arxiv_search", args); err != nil {
					rt.Fatalf("step %d: blank query failed: %v", i, err)
				}
				wantErr = false
			case 1: // canceled in queue/request
				a.record(context.Canceled)
			case 2: // local validation error (negative start)
				_, _ = a.callTool(t.Context(), "arxiv_search", json.RawMessage(`{"start":-1}`))
			case 3: // local validation error (bad arXiv ID)
				_, _ = a.callTool(t.Context(), "arxiv_paper", json.RawMessage(`{"paper_id":"bad/id"}`))
			case 4: // missing paper (404/empty feed)
				_, _ = a.callTool(t.Context(), "arxiv_paper", json.RawMessage(`{"paper_id":"2501.99999"}`))
			case 5: // upstream HTTP 503
				failNext.Store(true)
				_, _ = a.callTool(t.Context(), "arxiv_search", json.RawMessage(`{"query":"llm"}`))
				wantErr = true
			}
			gotState := a.status()["state"]
			wantState := "ok"
			if wantErr {
				wantState = "error"
			}
			if gotState != wantState {
				rt.Fatalf("step %d: status state = %v, want %s", i, gotState, wantState)
			}
		}
	})
}
