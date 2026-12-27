package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

const contributionArgs = `{"repo":"example-org/example-repo","from":"2026-06-01","through":"2026-06-30"}`

func workServer(t *testing.T, onStep func(*Connector, int)) (*Connector, *atomic.Int32) {
	t.Helper()
	machine := &machine{tokens: []string{oldToken, newToken}}
	c := New(Config{Auth: AuthConfig{FromMachine: "mac"}}, "Computer", machine.fetch)
	c.scopesKnown = true
	c.scopes = []string{"notifications"}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer "+oldToken {
			t.Error("unexpected method or session")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		step := int(calls.Add(1))
		if onStep != nil {
			onStep(c, step)
		}
		switch r.URL.Path {
		case "/user":
			fmt.Fprint(w, `{"id":91,"login":"private-login"}`)
		case "/search/issues":
			if r.URL.Query().Get("q") != "repo:example-org/example-repo is:pr author:@me created:2026-06-01..2026-06-30" {
				t.Error("search scope")
			}
			fmt.Fprint(w, `{"incomplete_results":false,"total_count":1,"items":[{"id":400,"number":27,"draft":false,"state":"open","repository_url":"https://api.github.com/repos/example-org/example-repo","user":{"id":91},"title":"private subject","created_at":"2026-06-24T12:00:00Z","updated_at":"2026-06-24T12:00:00Z","pull_request":{"url":"https://api.github.com/repos/example-org/example-repo/pulls/27","merged_at":null}}]}`)
		default:
			t.Errorf("unrequested path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	c.api = server.URL
	return c, &calls
}

func fetchContributions(ctx context.Context, c *Connector, catalog bool) (string, error) {
	if catalog {
		return c.CatalogCall(ctx, "work_report", json.RawMessage(contributionArgs))
	}
	return c.Call(ctx, "github_work_report", json.RawMessage(contributionArgs))
}

func TestWorkReportIsReadOnlyOnBothSurfaces(t *testing.T) {
	c, calls := workServer(t, nil)
	text, err := fetchContributions(t.Context(), c, false)
	if err != nil || strings.Contains(text, "private") || !strings.Contains(text, `"number":27`) {
		t.Fatal(text, err)
	}
	catalog, err := fetchContributions(t.Context(), c, true)
	if err != nil || catalog != text || calls.Load() != 8 {
		t.Fatal(err, catalog)
	}
	for _, name := range []string{"work_report/extra", "work_report_v2", "github_work_report"} {
		if _, err := c.CatalogCall(t.Context(), name, json.RawMessage(contributionArgs)); err == nil {
			t.Fatal(name)
		}
	}
	if calls.Load() != 8 || len(c.Actions()) != 0 {
		t.Fatal("extra request or write permission")
	}
}

func TestWorkReportRefusesAccountChangesAtAnyStep(t *testing.T) {
	for _, catalog := range []bool{false, true} {
		for _, mode := range []string{"account", "session"} {
			for step := 1; step <= 4; step++ {
				c, calls := workServer(t, func(c *Connector, n int) {
					if step != n {
						return
					}
					if mode == "account" {
						c.resetAuthState()
						return
					}
					c.mu.Lock()
					c.token = newToken
					c.mu.Unlock()
				})
				result, err := fetchContributions(t.Context(), c, catalog)
				if result != "" || !errors.Is(err, ErrAccountChanged) || int(calls.Load()) != step {
					t.Fatal(catalog, mode, step, err, calls.Load())
				}
			}
		}
	}
}
