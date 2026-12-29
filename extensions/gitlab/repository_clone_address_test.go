package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// cloneAddressProblem holds a clone address to what Persona stores: https or ssh on the instance's host, the git user
// only, no query or fragment, and a plain path of segments. It returns "" when the address fits.
func cloneAddressProblem(raw string) string {
	if len(raw) == 0 || len(raw) > 2048 || strings.ContainsAny(raw, " \t\r\n\\?#") {
		return "whitespace, query or fragment"
	}
	if rest, ok := strings.CutPrefix(raw, "git@"); ok && !strings.Contains(raw, "://") {
		host, path, ok := strings.Cut(rest, ":")
		if !ok || host == "" || host != strings.ToLower(host) || strings.ContainsAny(host, "/@[]") {
			return "non-canonical host"
		}
		return plainClonePathProblem(path)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" {
		return "not a plain URL"
	}
	host := u.Hostname()
	if host == "" || host != strings.ToLower(host) || strings.HasSuffix(u.Host, ":") || u.Scheme == "ssh" && (u.User == nil || u.User.String() != "git") {
		return "non-canonical host or user"
	}
	if u.Scheme == "https" && u.User != nil {
		return "https credentials"
	}
	if u.Scheme != "ssh" && u.Scheme != "https" {
		return "unexpected scheme"
	}
	return plainClonePathProblem(u.Path)
}

func plainClonePathProblem(path string) string {
	trimmed := strings.TrimPrefix(path, "/")
	if trimmed == "" || strings.HasPrefix(trimmed, "/") || strings.HasSuffix(trimmed, "/") {
		return "empty path segments"
	}
	for _, part := range strings.Split(trimmed, "/") {
		if part == "" || part == "." || part == ".." {
			return "empty or dot path segments"
		}
	}
	return ""
}

// An ssh clone address is answered in canonical form whatever the case of its host or the slashes around its path.
func TestSSHCloneAddressIsCanonical(t *testing.T) {
	a, asked := gitlabAt(t, "https://gitlab.com", testToken, nil)
	for input, want := range map[string]string{
		"ssh://git@GitLab.com/group/app.git":     "ssh://git@gitlab.com/group/app.git",
		"git@GitLab.com:group/app.git":           "git@gitlab.com:group/app.git",
		"ssh://git@GitLab.com:443/group/app.git": "ssh://git@gitlab.com:443/group/app.git",
		"ssh://git@gitlab.com/group/app.git/":    "ssh://git@gitlab.com/group/app.git",
		"ssh://git@gitlab.com//group/app.git":    "ssh://git@gitlab.com/group/app.git",
		"ssh://git@gitlab.com:/group/app.git":    "ssh://git@gitlab.com/group/app.git",
		"git@gitlab.com:group/app.git/":          "git@gitlab.com:group/app.git",
	} {
		got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": input})
		if code != "" {
			t.Errorf("%s: refused with %q", input, code)
			continue
		}
		if got.CloneURL != want || got.Path != "group/app" || got.CanonicalURL != "https://gitlab.com/group/app" || got.InstanceURL != "https://gitlab.com" {
			t.Errorf("%s: got %+v, want clone %q", input, got, want)
		}
		if problem := cloneAddressProblem(got.CloneURL); problem != "" {
			t.Errorf("%s: clone address %q: %s", input, got.CloneURL, problem)
		}
		raw, _ := json.Marshal(got)
		if err := wire.ValidateJSON("RepoParseResult", raw); err != nil {
			t.Errorf("%s: answer breaks the protocol schema: %v", input, err)
		}
	}
	if len(*asked) != 0 {
		t.Errorf("reading an ssh address asked GitLab: %v", *asked)
	}
}

// An ssh address with a query, fragment or a user other than git is not a clone address.
func TestSSHAddressWithQueryOrForeignUserIsRefused(t *testing.T) {
	a, asked := gitlabAt(t, "https://gitlab.com", testToken, nil)
	for _, input := range []string{
		"ssh://git@gitlab.com/group/app.git?x=1",
		"ssh://git@gitlab.com/group/app.git?",
		"ssh://git@gitlab.com/group/app.git#frag",
		"ssh://git@gitlab.com/group/app.git#",
		"ssh://alice@gitlab.com/group/app.git",
		"ssh://gitlab.com/group/app.git",
		"git@gitlab.com:group/app.git?x=1",
		"git@gitlab.com:group/app.git#frag",
		"git@gitlab.com/x:group/app.git",
		"git@gitlab.com@evil.test:group/app.git",
	} {
		if got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": input}); code != "refused" {
			t.Errorf("%s: got %+v %q, want refused", input, got, code)
		}
	}
	if len(*asked) != 0 {
		t.Errorf("refused addresses asked GitLab: %v", *asked)
	}
}

// An instance on an IPv6 literal keeps its brackets in the instance and canonical addresses.
func TestIPv6InstanceOriginIsBracketed(t *testing.T) {
	a, asked := gitlabAt(t, "https://[2001:db8::1]", testToken, nil)
	got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": "https://[2001:db8::1]/group/app"})
	if code != "" || got.InstanceURL != "https://[2001:db8::1]" || got.CanonicalURL != "https://[2001:db8::1]/group/app" || got.Path != "group/app" {
		t.Fatalf("parse = %+v %q", got, code)
	}
	if u, err := url.Parse(got.InstanceURL); err != nil || u.Hostname() != "2001:db8::1" {
		t.Fatalf("instance_url %q is not a valid address: %v", got.InstanceURL, err)
	}
	if len(*asked) != 0 {
		t.Errorf("reading an address asked GitLab: %v", *asked)
	}
}

// The path an address answers with stays within the protocol's plain path: at most 20 segments and 512 bytes.
func TestRepositoryPathHoldsToAnswerBounds(t *testing.T) {
	a, _ := gitlabAt(t, "https://gitlab.com", testToken, nil)
	twenty := strings.TrimSuffix(strings.Repeat("a/", 20), "/")
	if got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": "https://gitlab.com/" + twenty}); code != "" || got.Path != twenty {
		t.Errorf("20 segments: %+v %q", got, code)
	}
	if got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": "https://gitlab.com/" + twenty + "/b"}); code != "refused" {
		t.Errorf("21 segments: %+v %q, want refused", got, code)
	}
	long := strings.Repeat("a", 200) + "/" + strings.Repeat("b", 200) + "/" + strings.Repeat("c", 200)
	if got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": "https://gitlab.com/" + long}); code != "refused" {
		t.Errorf("path over 512 bytes: %+v %q, want refused", got, code)
	}
	if got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": "git@gitlab.com:" + strings.Repeat("a", 508) + "/b.git"}); code != "refused" {
		t.Errorf("clone path over 512 bytes: %+v %q, want refused", got, code)
	}

	self, _ := gitlabAt(t, "https://git.example.test/code", testToken, nil)
	if got, code := repo[wire.RepoParseResult](t, self, "parse", map[string]any{"url": "https://git.example.test/code/" + twenty}); code != "refused" {
		t.Errorf("instance root plus 20 segments: %+v %q, want refused", got, code)
	}
	nineteen := strings.TrimSuffix(strings.Repeat("a/", 19), "/")
	if got, code := repo[wire.RepoParseResult](t, self, "parse", map[string]any{"url": "https://git.example.test/code/" + nineteen}); code != "" || got.Path != "code/"+nineteen {
		t.Errorf("instance root plus 19 segments: %+v %q", got, code)
	}
}

// With a local http instance in the settings, its token is not used to answer questions about gitlab.com.
func TestRepositoryCallsRefuseWhenConfiguredInstanceIsLocalHTTP(t *testing.T) {
	a, asked := gitlabAt(t, "http://127.0.0.1:8080", testToken, map[string]string{
		"/projects/group%2Fapp":                  `{"id": 1, "path_with_namespace": "group/app"}`,
		"/projects/group%2Fapp/issues/3":         `{"iid": 3, "title": "It breaks", "state": "opened"}`,
		"/projects/group%2Fapp/merge_requests/7": `{"iid": 7, "title": "Fix", "state": "opened", "sha": "abcdef0"}`,
	})
	if _, code := repo[wire.Empty](t, a, "check", map[string]any{"canonical_url": "https://gitlab.com/group/app"}); code != "refused" {
		t.Errorf("check on gitlab.com: %q, want refused", code)
	}
	if _, code := repo[wire.RepoDescribeResult](t, a, "describe", map[string]any{"canonical_url": "https://gitlab.com/group/app/-/issues/3"}); code != "refused" {
		t.Errorf("describe on gitlab.com: %q, want refused", code)
	}
	if _, code := repo[wire.RepoPRStatusResult](t, a, "pr_status", map[string]any{"canonical_url": "https://gitlab.com/group/app/-/merge_requests/7"}); code != "refused" {
		t.Errorf("pr_status on gitlab.com: %q, want refused", code)
	}
	if len(*asked) != 0 {
		t.Errorf("local instance answered questions about gitlab.com: %v", *asked)
	}
}

// A repository call that finishes after the credentials were rotated must not change the new client's status.
func TestRepositoryStatusIgnoresStaleClientAfterReinit(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		code   string
	}{
		{"stale error", http.StatusUnauthorized, "", "not_signed_in"},
		{"stale success", http.StatusOK, `{"id": 17, "path_with_namespace": "group/app"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newApp()
			old := newClient("https://gitlab.com/api/v4", "old-token")
			old.http.Transport = roundTrip(func(*http.Request) *http.Response {
				if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
					Config:    json.RawMessage(`{"instance_url":"https://gitlab.com"}`),
					Secrets:   map[string]string{"access_token": "new-token"},
					Extension: &wire.ExtensionInfo{DataDir: t.TempDir()},
				}}, nil); err != nil {
					t.Fatalf("re-init during repository call: %v", err)
				}
				w := httptest.NewRecorder()
				w.WriteHeader(tc.status)
				_, _ = w.WriteString(tc.body)
				return w.Result()
			})
			a.mu.Lock()
			a.client = old
			a.mu.Unlock()

			if _, code := repo[wire.Empty](t, a, "check", map[string]any{"canonical_url": "https://gitlab.com/group/app"}); code != tc.code {
				t.Fatalf("check code = %q, want %q", code, tc.code)
			}
			st := a.status()
			if st["state"] != "ok" {
				t.Fatalf("stale repository result poisoned status: %v", st)
			}
			if _, ok := st["last_sync"]; ok {
				t.Fatalf("stale repository success set last_sync: %v", st)
			}
		})
	}
}
