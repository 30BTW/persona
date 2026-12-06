package settings

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParseTrustSettingValue(t *testing.T) {
	machine, dir, access, err := ParseTrustSettingValue(json.RawMessage(`{"machine":" retired-node ","directory":" /srv/work/app/ "}`))
	if err != nil || machine != "retired-node" || dir != "/srv/work/app/" || access != "edit" {
		t.Fatalf("default edit parse = (%q, %q, %q, %v)", machine, dir, access, err)
	}
	machine, dir, access, err = ParseTrustSettingValue(json.RawMessage(`{"machine":"box","directory":"~/repo","access":"read"}`))
	if err != nil || machine != "box" || dir != "~/repo" || access != "read" {
		t.Fatalf("read parse = (%q, %q, %q, %v)", machine, dir, access, err)
	}
	for _, raw := range []string{`"box"`, `{"machine":"box","directory":"/srv/app","access":"write"}`} {
		if _, _, _, err := ParseTrustSettingValue(json.RawMessage(raw)); err == nil {
			t.Fatalf("expected error for %s", raw)
		}
	}
}

func TestNormalizeOfflineTrustDir(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"/srv/work/app/", "/srv/work/app"},
		{"/srv//work/./app/../app/", "/srv/work/app"},
		{"/", "/"},
		{"~", "~"},
		{"~/work//repo/", "~/work/repo"},
		{"~/../escape", ""},
		{"relative/path", ""},
		{"", ""},
		{`C:\Projects\app\`, `C:\Projects\app`},
		{"c:/Projects/app/", `C:\Projects\app`},
		{`C:relative`, ""},
		{`\\server\share\app`, ""},
	} {
		if got := NormalizeOfflineTrustDir(tc.in); got != tc.want {
			t.Errorf("NormalizeOfflineTrustDir(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestResolveStoredTrustMachine(t *testing.T) {
	have := map[string]bool{
		"retired-node|/srv/work/app|edit": true,
		"Old-Mac|/opt/repos/tool|read":    true,
		"dup|/srv/a|edit":                 true,
		"Dup|/srv/b|edit":                 true,
	}
	if id, ok, err := ResolveStoredTrustMachine(have, "retired-node"); err != nil || !ok || id != "retired-node" {
		t.Fatalf("exact match = (%q, %v, %v)", id, ok, err)
	}
	if id, ok, err := ResolveStoredTrustMachine(have, "old-mac"); err != nil || !ok || id != "Old-Mac" {
		t.Fatalf("case-insensitive match = (%q, %v, %v)", id, ok, err)
	}
	if id, ok, err := ResolveStoredTrustMachine(have, "dup"); err != nil || !ok || id != "dup" {
		t.Fatalf("exact beats ambiguous = (%q, %v, %v)", id, ok, err)
	}
	if _, _, err := ResolveStoredTrustMachine(have, "DUP"); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("expected ambiguity error, got %v", err)
	}
	if _, ok, err := ResolveStoredTrustMachine(have, "missing"); err != nil || ok {
		t.Fatalf("missing = (%v, %v)", ok, err)
	}
	if _, ok, err := ResolveStoredTrustMachine(have, "   "); err != nil || ok {
		t.Fatalf("blank = (%v, %v)", ok, err)
	}
}

func TestMatchOfflineTrustRemoveBoundaries(t *testing.T) {
	have := map[string]bool{
		"retired-node|/srv/work/app|edit":     true,
		"retired-node|/srv/work/app/sub|edit": true,
		"retired-node|/srv/work/app|read":     true,
		"retired-node|~/docs/notes|edit":      true,
		`win-old|C:\Projects\App|edit`:        true,
	}

	// Exact POSIX match (with trailing slash cleaning) only matches the exact directory and access.
	target, dir, match, err := MatchOfflineTrustRemove(have, "RETIRED-NODE", "/srv/work/app/", "edit", "box, server")
	if err != nil || target != "retired-node" || dir != "/srv/work/app" {
		t.Fatalf("offline exact remove = (%q, %q, %v)", target, dir, err)
	}
	if !match("retired-node|/srv/work/app|edit") || match("retired-node|/srv/work/app/sub|edit") || match("retired-node|/srv/work/app|read") {
		t.Fatal("matcher matched sibling, child, or wrong access")
	}

	// Offline ~/... match without known Home.
	target, dir, match, err = MatchOfflineTrustRemove(have, "retired-node", "~/docs//notes/", "edit", "box, server")
	if err != nil || target != "retired-node" || dir != "~/docs/notes" || !match("retired-node|~/docs/notes|edit") {
		t.Fatalf("offline tilde remove = (%q, %q, %v)", target, dir, err)
	}

	// Offline Windows drive match with different slash/casing.
	target, dir, match, err = MatchOfflineTrustRemove(have, "win-old", "c:/projects/app/", "edit", "box, server")
	if err != nil || target != "win-old" || !match(`win-old|C:\Projects\App|edit`) {
		t.Fatalf("offline windows remove = (%q, %q, %v)", target, dir, err)
	}

	// Non-existent machine, directory, or access returns clear errors.
	if _, _, _, err := MatchOfflineTrustRemove(have, "never-existed", "/srv/work/app", "edit", "box, server"); err == nil || !strings.Contains(err.Error(), "unknown machine") {
		t.Fatalf("expected unknown machine error, got %v", err)
	}
	if _, _, _, err := MatchOfflineTrustRemove(have, "retired-node", "/srv/work/missing", "edit", "box, server"); err == nil || !strings.Contains(err.Error(), "no remembered edit entry") {
		t.Fatalf("expected missing directory error, got %v", err)
	}
	if _, _, _, err := MatchOfflineTrustRemove(have, "retired-node", "/srv/work", "edit", "box, server"); err == nil {
		t.Fatal("parent directory must not match child entry")
	}
	if _, _, _, err := MatchOfflineTrustRemove(have, "retired-node", "~/docs/notes", "read", "box, server"); err == nil || !strings.Contains(err.Error(), "no remembered read entry") {
		t.Fatalf("expected wrong access error, got %v", err)
	}
	if _, _, _, err := MatchOfflineTrustRemove(have, "retired-node", "relative/dir", "edit", "box, server"); err == nil || !strings.Contains(err.Error(), "must be an absolute path") {
		t.Fatalf("expected invalid directory error, got %v", err)
	}
}
