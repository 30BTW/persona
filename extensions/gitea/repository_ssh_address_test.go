package main

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestSCPAddressesRejectMalformedHosts(t *testing.T) {
	a, _ := giteaAt(t, "https://gitea.example.test", testToken, nil)
	for _, in := range []string{
		"git@gitea.example.test/alice:demo.git",
		"git@evil@gitea.example.test:alice/demo.git",
		"git@[::1]:alice/demo.git",
		"git@]:alice/demo.git",
		"git@[:alice/demo.git",
		"git@:alice/demo.git",
	} {
		if got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": in}); code != "refused" {
			t.Errorf("%s: %+v %q, want refused", in, got, code)
		}
	}
	got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": "git@gitea.example.test:alice/demo.git"})
	if code != "" || got.CloneURL != "git@gitea.example.test:alice/demo.git" {
		t.Errorf("valid scp: %+v %q", got, code)
	}
}

func TestSSHAddressesRejectEmptyQueryOrFragment(t *testing.T) {
	a, _ := giteaAt(t, "https://gitea.example.test", testToken, nil)
	for _, in := range []string{
		"ssh://git@gitea.example.test/alice/demo.git#",
		"git@gitea.example.test:alice/demo.git#",
		"ssh://git@gitea.example.test/alice/demo.git?",
		"git@gitea.example.test:alice/demo.git?",
	} {
		if got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": in}); code != "refused" {
			t.Errorf("%s: %+v %q, want refused", in, got, code)
		}
	}
}

func TestSSHClonePathStaysWithinPersonaLimit(t *testing.T) {
	a, _ := giteaAt(t, "https://gitea.example.test", testToken, nil)
	// 508 bytes plus .git is exactly 512 bytes, the most a plain repository path may hold.
	atLimit := "ssh://git@gitea.example.test/a/" + strings.Repeat("b", 506) + ".git"
	got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": atLimit})
	if code != "" || got.Path != "a/"+strings.Repeat("b", 506) || got.CloneURL != atLimit || !cloneAddressOK(got.CloneURL) {
		t.Errorf("508-byte path plus .git: code=%q pathLen=%d cloneLen=%d", code, len(got.Path), len(got.CloneURL))
	}
	// 509 bytes plus .git is 513 bytes, over the limit.
	overLimit := "ssh://git@gitea.example.test/a/" + strings.Repeat("b", 507) + ".git"
	if got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": overLimit}); code != "refused" {
		t.Errorf("509-byte path plus .git: %+v %q, want refused", got, code)
	}
	// The same limit holds when the configured instance has a subpath: the ssh clone path has no root prefix.
	b, _ := giteaAt(t, "https://gitea.example.test/c", testToken, nil)
	subLimit := "git@gitea.example.test:a/" + strings.Repeat("b", 507) + ".git"
	if got, code := repo[wire.RepoParseResult](t, b, "parse", map[string]any{"url": subLimit}); code != "refused" {
		t.Errorf("subpath 509-byte path plus .git: %+v %q, want refused", got, code)
	}
}
