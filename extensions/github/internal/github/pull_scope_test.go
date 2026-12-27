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

func pullScopeServer(t *testing.T, interrupt func(*Connector, int)) (*Connector, *atomic.Int32) {
	t.Helper()
	m := &machine{tokens: []string{oldToken, newToken}}
	c := New(Config{Auth: AuthConfig{FromMachine: "mac"}}, "Computer", m.fetch)
	c.scopesKnown = true
	c.scopes = []string{"notifications"}
	var calls atomic.Int32
	base, head := strings.Repeat("a", 40), strings.Repeat("e", 40)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer "+oldToken {
			t.Error("scope used a write or changed credentials")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		step := int(calls.Add(1))
		if interrupt != nil {
			interrupt(c, step)
		}
		switch r.URL.RequestURI() {
		case "/user":
			fmt.Fprint(w, `{"id":41,"login":"private-login"}`)
		case comparisonPull:
			fmt.Fprintf(w, `{"id":180,"number":17,"state":"open","merged":false,"draft":true,
               "head":{"sha":%q},"base":{"sha":%q,"ref":"stable/next#1","repo":{"full_name":"example-org/example-repo"}},
               "changed_files":42,"additions":120,"deletions":90,"body":"private-body"}`, head, strings.Repeat("b", 40))
		case comparisonRepo + "/git/ref/heads/stable/next%231":
			fmt.Fprintf(w, `{"ref":"refs/heads/stable/next#1","object":{"type":"commit","sha":%q,"url":"https://example.com/private-link"}}`, base)
		case comparisonRepo + "/compare/" + base + "..." + head + "?per_page=1&page=1":
			fmt.Fprintf(w, `{"status":"ahead","base_commit":{"sha":%q},"merge_base_commit":{"sha":%q},
                "ahead_by":1,"behind_by":0,"files":[{"filename":"src/example.go","status":"modified",
                "additions":8,"deletions":1,"patch":"private-patch"}]}`, base, base)
		default:
			t.Errorf("unexpected path %s", r.URL.RequestURI())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	c.api = srv.URL
	return c, &calls
}

func scopeReadForTest(ctx context.Context, c *Connector, catalog bool) (string, error) {
	if catalog {
		return c.CatalogCall(ctx, "pull_scope", json.RawMessage(comparisonArgs))
	}
	return c.Call(ctx, "github_pull_scope", json.RawMessage(comparisonArgs))
}

func TestScopeAssistantAndCatalogUseIdenticalReadOnlyEvidence(t *testing.T) {
	c, calls := pullScopeServer(t, nil)
	model, err := scopeReadForTest(t.Context(), c, false)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := scopeReadForTest(t.Context(), c, true)
	if err != nil || catalog != model || !json.Valid([]byte(model)) || strings.Contains(model, "private-") ||
		!strings.Contains(model, `"count_comparison":"different_totals"`) ||
		!strings.Contains(model, `"state":"draft"`) || !strings.Contains(model, "src/example.go") {
		t.Fatal(catalog, model, err)
	}
	for _, alias := range []string{"pull_scope/extra", "github_pull_scope", "pull_scope_v2"} {
		if _, err := c.CatalogCall(t.Context(), alias, json.RawMessage(comparisonArgs)); err == nil {
			t.Fatal(alias)
		}
	}
	if calls.Load() != 14 || len(c.Actions()) != 0 {
		t.Fatal("unexpected request count or writes", calls.Load())
	}
}

func TestScopeRefusesCredentialChangesThroughoutTheComparison(t *testing.T) {
	for _, catalog := range []bool{true, false} {
		for step := 1; step <= 7; step++ {
			c, calls := pullScopeServer(t, func(c *Connector, n int) {
				if n != step {
					return
				}
				if catalog {
					c.resetAuthState()
					return
				}
				c.mu.Lock()
				c.token = newToken
				c.mu.Unlock()
			})
			result, err := scopeReadForTest(t.Context(), c, catalog)
			if result != "" || !errors.Is(err, ErrAccountChanged) || int(calls.Load()) != step {
				t.Fatal("accepted mixed credentials", step, catalog, calls.Load(), err)
			}
		}
	}
}
