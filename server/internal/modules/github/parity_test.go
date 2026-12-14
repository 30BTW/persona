package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	gh "github.com/nwverse/persona/server/extensions/github"
)

func TestHistoricalGitHubHost(t *testing.T) {
	for _, tc := range []struct{ host, override, wantHost, api string }{
		{"", "", "github.com", "https://api.github.com"},
		{"GitHub.COM", "", "github.com", "https://api.github.com"},
		{"Git.Example.COM:8443", "", "git.example.com:8443", "https://git.example.com:8443/api/v3"},
		{" Git.Example.COM ", "https://api.example.com/test", " git.example.com ", "https://api.example.com/test"},
	} {
		c := New(Config{Auth: AuthConfig{Host: tc.host}, APIRoot: tc.override}, "", nil)
		if c.api != tc.api || c.web != "https://"+tc.wantHost || c.Manifest().Hosts[0] != tc.wantHost {
			t.Errorf("host %q: api=%q web=%q hosts=%q", tc.host, c.api, c.web, c.Manifest().Hosts)
		}
	}
}

func TestHistoricalThreadNumbers(t *testing.T) {
	for _, tc := range []struct {
		ref         string
		read, write bool
	}{
		{"Owner.Name/Repo_-#7", true, true}, {"a/b#007", true, false}, {"a/b#0", true, false},
		{"a/b#18446744073709551616", true, false}, {"a/..#1", false, false}, {"./b#1", false, false},
		{"a/b/c#1", false, false}, {"a/b#+1", false, false}, {"a/b#1x", false, false}, {"a/b?x#1", false, false},
	} {
		if _, _, got := gh.ParseThread(tc.ref, ValidRepo); got != tc.read {
			t.Errorf("read %q: %v", tc.ref, got)
		}
		args, _ := json.Marshal(map[string]string{"chat": tc.ref, "text": "example", "ref": tc.ref})
		_, writeErr := gh.ParseWrite("github_comment", args, ValidRepo)
		_, _, recallErr := recallTarget(args)
		if (writeErr == nil) != tc.write || (recallErr == nil) != tc.write {
			t.Errorf("%q: write=%v recall=%v", tc.ref, writeErr, recallErr)
		}
	}
}

func TestHistoricalSearchPaths(t *testing.T) {
	for _, tc := range []struct {
		kind  string
		limit int
		want  string
	}{
		{"code", 50, "/search/code?per_page=50&q=+a%2Fb+%2B+%23+%26+"},
		{"code", 51, "/search/code?per_page=20&q=+a%2Fb+%2B+%23+%26+"},
		{"other", -1, "/search/issues?per_page=20&q=+a%2Fb+%2B+%23+%26+&sort=updated"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.RequestURI != tc.want {
				t.Errorf("got %q want %q", r.RequestURI, tc.want)
			}
			_, _ = w.Write([]byte(`{"total_count":0,"items":[]}`))
		}))
		c := New(Config{APIRoot: srv.URL}, "", func(context.Context, string) (string, error) { return "example", nil })
		args, _ := json.Marshal(map[string]any{"query": " a/b + # & ", "kind": tc.kind, "limit": tc.limit})
		_, _, err := c.CallJSON(t.Context(), "github_search", args)
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestHistoricalAccountSpelling(t *testing.T) {
	c := New(Config{}, "", nil)
	c.adopt(0, "Owner", nil)
	c.adopt(0, "OWNER", nil)
	if c.acct.Epoch() != 0 || c.acct.Login() != "OWNER" {
		t.Error("case-only login change retired the account or lost its spelling")
	}
	c.adopt(0, "other", nil)
	if c.acct.Epoch() != 1 {
		t.Fatal("account change did not advance the epoch")
	}
}

func recallTarget(raw json.RawMessage) (string, int, error) {
	return gh.RecallTarget(raw, ValidRepo)
}
