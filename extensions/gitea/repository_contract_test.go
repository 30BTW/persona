package main

import (
	"net"
	"net/url"
	"strings"
	"testing"
	"unicode"

	"github.com/nwverse/persona/sdk/go/wire"
)

// plainPathOK mirrors repositorywire.PlainPath: the plain path segments a canonical repository address may hold.
func plainPathOK(path string, most int) bool {
	parts := strings.Split(path, "/")
	if path == "" || len(path) > 512 || len(parts) > most {
		return false
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return false
		}
		for _, r := range part {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-._~", r)) {
				return false
			}
		}
	}
	return true
}

// cloneAddressOK mirrors repositorywire.CloneHost: the credential-free clone address a provider may answer with.
func cloneAddressOK(raw string) bool {
	if len(raw) > 2048 || raw == "" || strings.ContainsAny(raw, " \t\r\n\\") || strings.ContainsFunc(raw, unicode.IsControl) {
		return false
	}
	if strings.HasPrefix(raw, "git@") && !strings.Contains(raw, "://") {
		host, path, ok := strings.Cut(strings.TrimPrefix(raw, "git@"), ":")
		if !ok || host == "" || host != strings.ToLower(host) || strings.ContainsAny(host, "/@[]") || !plainPathOK(strings.TrimPrefix(path, "/"), 64) {
			return false
		}
		return true
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" {
		return false
	}
	switch u.Scheme {
	case "https":
		if u.User != nil {
			return false
		}
	case "ssh":
		if u.User == nil || u.User.String() != "git" {
			return false
		}
	default:
		return false
	}
	host := u.Hostname()
	if host == "" || host != strings.ToLower(host) || strings.HasSuffix(u.Host, ":") || net.ParseIP(host) != nil && strings.Contains(host, ":") {
		return false
	}
	return plainPathOK(strings.TrimPrefix(u.Path, "/"), 64)
}

func TestSSHCloneAddressesAreCanonicalAndValid(t *testing.T) {
	const (
		base   = "https://git.example.test/code"
		origin = "https://git.example.test"
		path   = "code/team/app"
	)
	a, asked := giteaAt(t, base, testToken, nil)
	for _, tc := range []struct{ in, clone string }{
		{"git@git.example.test:team/app.git", "git@git.example.test:team/app.git"},
		{"git@git.example.test:team/app", "git@git.example.test:team/app.git"},
		{"git@git.example.test:/team/app.git", "git@git.example.test:team/app.git"},
		{"git@git.example.test:team/app.git/", "git@git.example.test:team/app.git"},
		{"git@Git.Example.Test:Team/App.GIT", "git@git.example.test:team/app.git"},
		{"ssh://git@git.example.test/team/app.git", "ssh://git@git.example.test/team/app.git"},
		{"ssh://git@git.example.test/team/app", "ssh://git@git.example.test/team/app.git"},
		{"ssh://git@git.example.test/team/app.git/", "ssh://git@git.example.test/team/app.git"},
		{"ssh://git@git.example.test:/team/app.git", "ssh://git@git.example.test/team/app.git"},
		{"ssh://git@Git.Example.Test:2222/Team/App.GIT", "ssh://git@git.example.test:2222/team/app.git"},
		{"ssh://git@git.example.test:02222/team/app.git", "ssh://git@git.example.test:2222/team/app.git"},
	} {
		got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": tc.in})
		if code != "" {
			t.Errorf("%s: code %q", tc.in, code)
			continue
		}
		if got.CloneURL != tc.clone || !cloneAddressOK(got.CloneURL) {
			t.Errorf("%s: clone_url = %q (valid=%v), want %q", tc.in, got.CloneURL, cloneAddressOK(got.CloneURL), tc.clone)
		}
		if got.InstanceURL != origin || got.Path != path || got.CanonicalURL != origin+"/"+path || got.DisplayName != "app" {
			t.Errorf("%s: %+v", tc.in, got)
		}
	}
	for _, in := range []string{
		"ssh://alice@git.example.test/team/app.git",
		"ssh://git:secret@git.example.test/team/app.git",
		"ssh://git@git.example.test:99999/team/app.git",
		"ssh://git@git.example.test:0/team/app.git",
		"ssh://git@git.example.test/team/app.git?x=1",
		"ssh://git@git.example.test/team/app.git?",
		"ssh://git@git.example.test/team/app.git#frag",
		"git@git.example.test:team/app.git?x=1",
		"git@git.example.test:team/app.git#frag",
		"ssh://git@git.example.test/team/app.git/../other",
	} {
		if got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": in}); code != "refused" {
			t.Errorf("%s: %+v %q, want refused", in, got, code)
		}
	}
	// A web address keeps no clone_url; the canonical address is the clone address.
	got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": "https://git.example.test/code/team/app"})
	if code != "" || got.CloneURL != "" {
		t.Errorf("web address: %+v %q", got, code)
	}
	if len(*asked) != 0 {
		t.Errorf("parsing addresses asked Gitea: %v", *asked)
	}
}

func TestIPv6InstanceAddressesKeepBrackets(t *testing.T) {
	for _, base := range []string{"https://[::1]:3000", "https://[::1]"} {
		a, _ := giteaAt(t, base, testToken, nil)
		got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": base + "/team/app"})
		if code != "" || got.InstanceURL != base || got.Path != "team/app" || got.CanonicalURL != base+"/team/app" || got.DisplayName != "app" {
			t.Errorf("base %s: %+v %q", base, got, code)
			continue
		}
		u, err := url.Parse(got.CanonicalURL)
		if err != nil || u.Hostname() != "::1" || u.Path != "/team/app" {
			t.Errorf("base %s: canonical url %q parses as %+v, %v", base, got.CanonicalURL, u, err)
		}
		sshURL := "ssh://git@[::1]:2222/team/app.git"
		if got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": sshURL}); code != "refused" {
			t.Errorf("base %s ssh: %+v %q, want refused (Persona's clone rules take no IPv6 literal host)", base, got, code)
		}
	}

	const origin = "https://[::1]:3000"
	a, _ := giteaAt(t, origin, testToken, map[string]string{
		"team/app":         `{"id": 5, "full_name": "team/app"}`,
		"team/app/pulls/7": `{"number": 7, "state": "open", "head": {"ref": "fix/build", "sha": "0123456789abcdef0123456789abcdef01234567"}, "base": {"ref": "main"}, "user": {"login": "author"}}`,
	})
	if _, code := repo[wire.Empty](t, a, "check", map[string]any{"canonical_url": origin + "/team/app"}); code != "" {
		t.Errorf("check: %q", code)
	}
	status, code := repo[wire.RepoPRStatusResult](t, a, "pr_status", map[string]any{"canonical_url": origin + "/team/app/pulls/7"})
	if code != "" || status.State != "open" || status.Author != "author" {
		t.Errorf("pr_status: %+v %q", status, code)
	}
}

func TestRepositoryProtocolParameterValidation(t *testing.T) {
	a, asked := giteaAt(t, "https://git.example.test", testToken, map[string]string{
		"team/app": `{"id":5,"full_name":"team/app"}`,
	})
	repoID := map[string]any{"instance_url": "https://git.example.test", "path": "team/app", "canonical_url": "https://git.example.test/team/app"}
	for _, tc := range []struct {
		name   string
		method string
		params map[string]any
	}{
		{"parse missing url", "parse", map[string]any{}},
		{"parse null url", "parse", map[string]any{"url": nil}},
		{"parse empty url", "parse", map[string]any{"url": ""}},
		{"parse wrong host", "parse", map[string]any{"url": "https://other.example.test/team/app"}},
		{"check missing canonical", "check", map[string]any{}},
		{"check null canonical", "check", map[string]any{"canonical_url": nil}},
		{"check wrong host", "check", map[string]any{"canonical_url": "https://other.example.test/team/app"}},
		{"link missing repo", "link", map[string]any{}},
		{"link null repo", "link", map[string]any{"repo": nil}},
		{"link empty repo", "link", map[string]any{"repo": map[string]any{}}},
		{"link missing url and kind", "link", map[string]any{"repo": repoID}},
		{"link null url", "link", map[string]any{"repo": repoID, "url": nil}},
		{"link kind without number", "link", map[string]any{"repo": repoID, "kind": "issue"}},
		{"link number without kind", "link", map[string]any{"repo": repoID, "number": "3"}},
		{"link unknown kind", "link", map[string]any{"repo": repoID, "kind": "merge_request", "number": "3"}},
		{"link zero number", "link", map[string]any{"repo": repoID, "kind": "issue", "number": "0"}},
		{"link leading zero number", "link", map[string]any{"repo": repoID, "kind": "issue", "number": "03"}},
		{"link non-numeric number", "link", map[string]any{"repo": repoID, "kind": "issue", "number": "3x"}},
		{"link overflow number", "link", map[string]any{"repo": repoID, "kind": "issue", "number": "99999999999999999999"}},
		{"link number above int64", "link", map[string]any{"repo": repoID, "kind": "issue", "number": "9999999999999999999"}},
		{"link twenty digit number", "link", map[string]any{"repo": repoID, "kind": "issue", "number": "12345678901234567890"}},
		{"link url not a link", "link", map[string]any{"repo": repoID, "url": "https://git.example.test/team/app/pulls"}},
		{"link url commits page", "link", map[string]any{"repo": repoID, "url": "https://git.example.test/team/app/commits/7"}},
		{"link url other repo", "link", map[string]any{"repo": repoID, "url": "https://git.example.test/team/other/issues/3"}},
		{"link url wrong host", "link", map[string]any{"repo": repoID, "url": "https://other.example.test/team/app/issues/3"}},
		{"describe missing canonical", "describe", map[string]any{}},
		{"describe null canonical", "describe", map[string]any{"canonical_url": nil}},
		{"describe repo url", "describe", map[string]any{"canonical_url": "https://git.example.test/team/app"}},
		{"pr status missing canonical", "pr_status", map[string]any{}},
		{"pr status issue url", "pr_status", map[string]any{"canonical_url": "https://git.example.test/team/app/issues/3"}},
		{"pr status repo url", "pr_status", map[string]any{"canonical_url": "https://git.example.test/team/app"}},
	} {
		if got, code := repo[wire.Empty](t, a, tc.method, tc.params); code != "refused" {
			t.Errorf("%s: %+v %q, want refused", tc.name, got, code)
		}
	}
	if len(*asked) != 0 {
		t.Errorf("invalid parameters reached Gitea: %v", *asked)
	}
	for _, tc := range []struct {
		name   string
		params map[string]any
		want   string
	}{
		{"by url", map[string]any{"url": "https://git.example.test/team/app/pulls/7/files"}, "https://git.example.test/team/app/pulls/7"},
		{"by kind and number", map[string]any{"kind": "issue", "number": "3"}, "https://git.example.test/team/app/issues/3"},
		{"by pull kind", map[string]any{"kind": "pull_request", "number": "7"}, "https://git.example.test/team/app/pulls/7"},
		{"by nineteen digit number", map[string]any{"kind": "issue", "number": "1234567890123456789"}, "https://git.example.test/team/app/issues/1234567890123456789"},
		{"by url nineteen digit pull", map[string]any{"url": "https://git.example.test/team/app/pulls/1234567890123456789/files"}, "https://git.example.test/team/app/pulls/1234567890123456789"},
	} {
		tc.params["repo"] = repoID
		got, code := repo[wire.RepoLinkResult](t, a, "link", tc.params)
		if code != "" || got.CanonicalURL != tc.want {
			t.Errorf("%s: %+v %q, want %q", tc.name, got, code, tc.want)
		}
	}
	if len(*asked) != 0 {
		t.Errorf("resolving links asked Gitea: %v", *asked)
	}
}

func TestRepositoryAddressesCanonicalizePorts(t *testing.T) {
	for _, tc := range []struct{ base, in, origin string }{
		{"https://git.example.test:08443", "https://git.example.test:08443/team/app", "https://git.example.test:8443"},
		{"https://git.example.test:08443", "https://git.example.test:8443/team/app", "https://git.example.test:8443"},
		{"https://git.example.test:0443", "https://git.example.test/team/app", "https://git.example.test"},
		{"https://git.example.test:0443", "https://git.example.test:443/team/app", "https://git.example.test"},
	} {
		a, _ := giteaAt(t, tc.base, testToken, nil)
		got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": tc.in})
		if code != "" || got.InstanceURL != tc.origin || got.Path != "team/app" || got.CanonicalURL != tc.origin+"/team/app" {
			t.Errorf("base %s url %s: %+v %q, want origin %s", tc.base, tc.in, got, code, tc.origin)
		}
	}
}

func TestRepositoryInstancePathsMustBePlain(t *testing.T) {
	for _, tc := range []struct {
		name, base string
		good       []string
		refused    []string
	}{
		{"non plain root", "https://git.example.test/gitea+ops",
			nil, []string{"https://git.example.test/gitea+ops/team/app"}},
		{"encoded non plain root", "https://git.example.test/%E4%BB%A3%E7%A0%81",
			nil, []string{"https://git.example.test/%E4%BB%A3%E7%A0%81/team/app", "https://git.example.test/代码/team/app"}},
		{"encoded plain root", "https://git.example.test/%63ode",
			[]string{"https://git.example.test/%63ode/team/app", "https://git.example.test/code/team/app"}, nil},
		{"too many segments", "https://git.example.test/" + strings.TrimSuffix(strings.Repeat("a/", 19), "/"),
			nil, []string{"https://git.example.test/" + strings.TrimSuffix(strings.Repeat("a/", 19), "/") + "/team/app"}},
		{"too long root", "https://git.example.test/" + strings.Repeat("a", 510),
			nil, []string{"https://git.example.test/" + strings.Repeat("a", 510) + "/team/app"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := giteaAt(t, tc.base, testToken, nil)
			for _, in := range tc.good {
				got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": in})
				if code != "" || got.InstanceURL != "https://git.example.test" || got.Path != "code/team/app" || got.CanonicalURL != "https://git.example.test/code/team/app" {
					t.Errorf("%s: %+v %q, want accepted", in, got, code)
				}
			}
			for _, in := range tc.refused {
				if got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": in}); code != "refused" {
					t.Errorf("%s: %+v %q, want refused", in, got, code)
				}
			}
		})
	}
}

func TestRepositoryZeroAppRefusesWithoutPanic(t *testing.T) {
	var zero app
	for _, tc := range []struct {
		method string
		params map[string]any
	}{
		{"parse", map[string]any{"url": "https://git.example.test/team/app"}},
		{"check", map[string]any{"canonical_url": "https://git.example.test/team/app"}},
		{"link", map[string]any{"repo": map[string]any{"instance_url": "https://git.example.test", "path": "team/app", "canonical_url": "https://git.example.test/team/app"}, "kind": "issue", "number": "3"}},
		{"describe", map[string]any{"canonical_url": "https://git.example.test/team/app/issues/3"}},
		{"pr_status", map[string]any{"canonical_url": "https://git.example.test/team/app/pulls/7"}},
	} {
		if got, code := repo[wire.Empty](t, &zero, tc.method, tc.params); code != "refused" {
			t.Errorf("%s on zero app: %+v %q, want refused", tc.method, got, code)
		}
	}
}

func TestRepositoryAddressesKeepCustomHostsPathsAndUnicode(t *testing.T) {
	const (
		origin = "https://git.example.test:8443"
		path   = "code/my.org/my.repo"
	)
	a, asked := giteaAt(t, "https://git.example.test:8443/Code/", testToken, nil)
	for _, tc := range []struct{ in, clone string }{
		{"https://Git.Example.Test:8443/CODE/my.org/my.repo.GIT", ""},
		{"http://git.example.test:8443/code/my.org/my.repo/src/branch/main/中文.md", ""},
		{"git@git.example.test:My.Org/My.Repo.git", "git@git.example.test:my.org/my.repo.git"},
		{"ssh://git@git.example.test:2222/my.org/my.repo.git", "ssh://git@git.example.test:2222/my.org/my.repo.git"},
	} {
		got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": tc.in})
		if code != "" || got.InstanceURL != origin || got.Path != path || got.CanonicalURL != origin+"/"+path || got.DisplayName != "my.repo" || got.CloneURL != tc.clone {
			t.Errorf("%s: %+v %q (want clone %q)", tc.in, got, code, tc.clone)
		}
	}
	if len(*asked) != 0 {
		t.Errorf("parsing addresses asked Gitea: %v", *asked)
	}
}
