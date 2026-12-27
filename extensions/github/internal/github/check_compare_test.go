package github

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
)

func checkCompareServer(t *testing.T, interrupt func(*Connector, int)) (*Connector, *atomic.Int32) {
	t.Helper()
	m := &machine{tokens: []string{oldToken, newToken}}
	c := New(Config{Auth: AuthConfig{FromMachine: "mac"}}, "Computer", m.fetch)
	c.scopesKnown, c.scopes = true, []string{"notifications"}
	var requests atomic.Int32
	target, head := strings.Repeat("c", 40), strings.Repeat("d", 40)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer "+oldToken {
			t.Error("unexpected mutation or credential")
			w.WriteHeader(403)
			return
		}
		step := int(requests.Add(1))
		if interrupt != nil {
			interrupt(c, step)
		}
		switch path := r.URL.RequestURI(); path {
		case "/user":
			fmt.Fprint(w, `{"id":39,"login":"private-viewer"}`)
		case comparisonPull:
			fmt.Fprintf(w, `{"id":8,"number":17,"draft":true,"state":"open","merged":false,"title":"private-pull","changed_files":1,"additions":3,"deletions":2,"head":{"sha":%q},"base":{"repo":{"full_name":"example-org/example-repo"},"ref":"main","sha":%q}}`, head, target)
		case comparisonRepo + "/git/ref/heads/main":
			fmt.Fprintf(w, `{"ref":"refs/heads/main","object":{"type":"commit","sha":%q}}`, target)
		default:
			for _, id := range []string{head, target} {
				prefix := comparisonRepo + "/commits/" + id + "/"
				switch path {
				case prefix + "check-runs?filter=latest&per_page=100&page=1":
					number, conclusion := 101, "success"
					if id == head {
						number, conclusion = 102, "cancelled"
					}
					fmt.Fprintf(w, `{"total_count":1,"check_runs":[{"id":%d,"app":{"id":3},"name":"Package","head_sha":%q,"status":"completed","conclusion":%q,"output":{"summary":"private-result"}}]}`, number, id, conclusion)
					return
				case prefix + "status?per_page=100&page=1":
					fmt.Fprintf(w, `{"sha":%q,"repository":{"full_name":"example-org/example-repo"},"total_count":0,"statuses":[],"state":"pending"}`, id)
					return
				}
			}
			t.Errorf("unexpected endpoint %s", path)
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	c.api = srv.URL
	return c, &requests
}

func TestCheckComparisonInAssistantAndCatalog(t *testing.T) {
	c, requests := checkCompareServer(t, nil)
	args := json.RawMessage(comparisonArgs)
	assistant, err := c.Call(t.Context(), "github_check_compare", args)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := c.CatalogCall(t.Context(), "check_compare", args)
	if err != nil || catalog != assistant || !json.Valid([]byte(assistant)) || strings.Contains(assistant, "private-") ||
		!strings.Contains(assistant, `"cancelled":1`) || !strings.Contains(assistant, `"state":"draft"`) ||
		strings.Contains(assistant, `"pending":1`) || requests.Load() != 28 {
		t.Fatal(assistant, catalog, err, requests.Load())
	}
	for _, name := range []string{"github_check_compare", "check_compare/logs", "check_compare_v1", "ci_snapshot_v1"} {
		if _, err := c.CatalogCall(t.Context(), name, args); !errors.Is(err, connector.ErrUnknownCatalogTool) {
			t.Fatal(name, err)
		}
	}
	if len(c.Actions()) != 0 || requests.Load() != 28 {
		t.Fatal("unexpected write or alias")
	}
}

func TestCheckComparisonStopsAfterAccountOrQuotaChange(t *testing.T) {
	for _, step := range []int{1, 3, 4, 7, 11, 14} {
		c, calls := checkCompareServer(t, func(c *Connector, n int) {
			if n == step {
				c.resetAuthState()
			}
		})
		text, err := c.CatalogCall(t.Context(), "check_compare", json.RawMessage(comparisonArgs))
		if text != "" || !errors.Is(err, ErrAccountChanged) || int(calls.Load()) != step {
			t.Fatal(step, calls.Load(), text, err)
		}
	}
	c, calls := checkCompareServer(t, nil)
	c.mu.Lock()
	c.rateLow, c.rateReset = true, time.Now().Add(time.Minute)
	c.mu.Unlock()
	if text, err := c.Call(t.Context(), "github_check_compare", json.RawMessage(comparisonArgs)); !errors.Is(err, errLowCheckQuota) || text != "" || calls.Load() != 0 {
		t.Fatal(text, err, calls.Load())
	}
}
