package readonlycmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"pgregory.net/rapid"
)

func cmdJSON(t *testing.T, cmd string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"command": cmd})
	if err != nil {
		t.Fatalf("marshal command %q: %v", cmd, err)
	}
	return raw
}

func TestReadGlobRootPrefixAndWorkspaceConfinement(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cwd := filepath.Join(home, "repo")
	docs := filepath.Join(cwd, "docs")
	subA := filepath.Join(cwd, "sub", "a")
	outside := filepath.Join(home, "outside")
	for _, d := range []string{docs, subA, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for p, body := range map[string]string{
		filepath.Join(docs, "guide.md"): "guide\n",
		filepath.Join(subA, "ok.txt"):   "ok\n",
		filepath.Join(outside, "a.txt"): "outside\n",
	} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	deniedBoth := []string{
		"cat /*.txt",
		"cat /r*ot/*.txt",
		"cat /e*c/missing.conf",
		"cat /tm*/missing.txt",
		"ls /v*r/*.log",
		"find /*.d -maxdepth 1",
		"cat " + filepath.Join(home, "*.txt"),
		"ls " + filepath.Join(home, "*", "*.txt"),
	}
	for _, cmd := range deniedBoth {
		raw := cmdJSON(t, cmd)
		if WorkspaceRead(raw, cwd) {
			t.Errorf("WorkspaceRead(%q) = true, want false", cmd)
		}
		if SafeForDispatch(raw, cwd) {
			t.Errorf("SafeForDispatch(%q) = true, want false", cmd)
		}
	}

	// Strict workspace confinement must reject outside directory globs even if SafeForDispatch allows non-protected external paths.
	outsideGlob := cmdJSON(t, "cat "+filepath.Join(outside, "*.txt"))
	if WorkspaceRead(outsideGlob, cwd) {
		t.Errorf("WorkspaceRead(outside glob) = true, want false")
	}
	if !SafeForDispatch(outsideGlob, cwd) {
		t.Errorf("SafeForDispatch(outside non-protected glob) = false, want true")
	}

	allowedBoth := []string{
		"ls docs/*.md",
		"wc -l docs/*.md",
		"cat ./docs/*.md",
		"cat docs/missing*.md",
		"cat sub/*/*.txt",
	}
	for _, cmd := range allowedBoth {
		raw := cmdJSON(t, cmd)
		if !WorkspaceRead(raw, cwd) {
			t.Errorf("WorkspaceRead(%q) = false, want true", cmd)
		}
		if !SafeForDispatch(raw, cwd) {
			t.Errorf("SafeForDispatch(%q) = false, want true", cmd)
		}
	}
}

func TestReadGlobMetacharacterCwdDoesNotSkipSymlinkCheck(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	sshDir := filepath.Join(home, ".ssh")
	secretFile := filepath.Join(sshDir, "id_ed25519")
	cwd := filepath.Join(home, "app", "routes", "[id]")
	docs := filepath.Join(cwd, "docs")
	for _, d := range []string{sshDir, docs} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(secretFile, []byte("PRIVATE"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(docs, "guide.md"), []byte("ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	leakLink := filepath.Join(docs, "leak.md")
	if err := os.Symlink(secretFile, leakLink); err != nil {
		t.Fatal(err)
	}

	raw := cmdJSON(t, "cat docs/*.md")
	if SafeForDispatch(raw, cwd) {
		t.Fatalf("SafeForDispatch allowed cat docs/*.md in metacharacter cwd %q with symlink to secret", cwd)
	}
	if WorkspaceRead(raw, cwd) {
		t.Fatalf("WorkspaceRead allowed cat docs/*.md in metacharacter cwd %q with symlink to secret", cwd)
	}

	if err := os.Remove(leakLink); err != nil {
		t.Fatal(err)
	}
	if !SafeForDispatch(raw, cwd) {
		t.Fatalf("SafeForDispatch denied safe cat docs/*.md in metacharacter cwd %q after removing symlink", cwd)
	}
	if !WorkspaceRead(raw, cwd) {
		t.Fatalf("WorkspaceRead denied safe cat docs/*.md in metacharacter cwd %q after removing symlink", cwd)
	}
}

func TestReadGlobUnmatchedSuffixAndIntermediateWildcards(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cwd := filepath.Join(home, "repo")
	docs := filepath.Join(cwd, "docs")
	sub := filepath.Join(cwd, "sub")
	outside := filepath.Join(home, "outside")
	sshDir := filepath.Join(home, ".ssh")
	for _, d := range []string{docs, sub, outside, sshDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(sshDir, filepath.Join(sub, "escape")); err != nil {
		t.Fatal(err)
	}

	denied := []string{
		"cat docs/foo.*",
		"cat docs/*.e*v",
		"cat docs/*.k*y",
		"cat docs/*.p*m",
		"cat docs/*.",
		"cat docs/*.creds",
		"cat docs/*.keychain-db",
		"cat sub/*/missing.txt",
		"cat docs/*/",
	}
	for _, cmd := range denied {
		raw := cmdJSON(t, cmd)
		if SafeForDispatch(raw, cwd) {
			t.Errorf("SafeForDispatch(%q) = true, want false", cmd)
		}
		if WorkspaceRead(raw, cwd) {
			t.Errorf("WorkspaceRead(%q) = true, want false", cmd)
		}
	}

	if os.Geteuid() != 0 {
		locked := filepath.Join(cwd, "locked")
		if err := os.MkdirAll(locked, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(locked, "a.txt"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(locked, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

		for _, cmd := range []string{"cat locked/*.txt", "cat lock*/*.txt"} {
			raw := cmdJSON(t, cmd)
			if SafeForDispatch(raw, cwd) {
				t.Errorf("SafeForDispatch(%q) allowed unreadable directory glob", cmd)
			}
			if WorkspaceRead(raw, cwd) {
				t.Errorf("WorkspaceRead(%q) allowed unreadable directory glob", cmd)
			}
		}
	}
}

func TestReadGlobBoundaryProperty(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	sshDir := filepath.Join(home, ".ssh")
	secretFile := filepath.Join(sshDir, "id_ed25519")
	cwd := filepath.Join(home, "app", "[id]")
	docs := filepath.Join(cwd, "docs")
	for _, d := range []string{sshDir, docs} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(secretFile, []byte("SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secretFile, filepath.Join(docs, "bad.txt")); err != nil {
		t.Fatal(err)
	}

	rapid.Check(t, func(rt *rapid.T) {
		kind := rapid.IntRange(0, 2).Draw(rt, "kind")
		var cmd string
		switch kind {
		case 0:
			// Root-anchored wildcard in the first path component must never collapse to cwd.
			pre := rapid.StringMatching(`[a-z]{0,3}`).Draw(rt, "pre")
			post := rapid.StringMatching(`[a-z]{0,3}`).Draw(rt, "post")
			leaf := rapid.SampledFrom([]string{"missing.txt", "*.txt", "*.conf", "passwd.bak"}).Draw(rt, "leaf")
			cmd = "cat /" + pre + "*" + post + "/" + leaf
		case 1:
			// Unmatched globs whose extension contains '*' or is empty/credential must fail closed.
			stem := rapid.StringMatching(`[a-z]{1,4}`).Draw(rt, "stem")
			badSuffix := rapid.SampledFrom([]string{".*", ".e*v", ".k*y", ".p*m", ".", ".env", ".key", ".pem", ".cred", ".creds", ".p12", ".pfx", ".keychain", ".keychain-db"}).Draw(rt, "badSuffix")
			cmd = "cat docs/" + stem + badSuffix
		case 2:
			// Metacharacter cwd must still inspect matched symlinks under docs/.
			pat := rapid.SampledFrom([]string{"docs/*.txt", "docs/b*.txt", "./docs/*.txt"}).Draw(rt, "pat")
			cmd = "cat " + pat
		}
		raw, err := json.Marshal(map[string]string{"command": cmd})
		if err != nil {
			rt.Fatal(err)
		}
		if WorkspaceRead(raw, cwd) {
			rt.Fatalf("WorkspaceRead unexpectedly allowed %q in %q", cmd, cwd)
		}
		if SafeForDispatch(raw, cwd) {
			rt.Fatalf("SafeForDispatch unexpectedly allowed %q in %q", cmd, cwd)
		}
	})
}
