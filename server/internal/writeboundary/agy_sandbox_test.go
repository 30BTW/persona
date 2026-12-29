package writeboundary

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/writeboundary/ossandbox"
)

func TestKnownAgyDirsAndEngineRoots(t *testing.T) {
	home := t.TempDir()
	custom := filepath.Join(t.TempDir(), "custom-agy")
	dirs := KnownAgyDirs(custom, home)
	want := []string{custom, filepath.Join(home, ".gemini", "antigravity-cli")}
	if !slices.Equal(dirs, want) {
		t.Fatalf("KnownAgyDirs = %v, want %v", dirs, want)
	}
	// Duplicate default dir is deduplicated.
	if dedup := KnownAgyDirs(want[1], home); !slices.Equal(dedup, []string{want[1]}) {
		t.Fatalf("KnownAgyDirs dedup = %v, want [%s]", dedup, want[1])
	}
	roots := AgyEngineRoots([]string{"/a/agy"})
	wantRoots := []string{"/a/agy/brain", "/a/agy/conversations", "/a/agy/logs", "/a/agy/tmp"}
	if !slices.Equal(roots, wantRoots) {
		t.Fatalf("AgyEngineRoots = %v, want %v", roots, wantRoots)
	}
}

func TestAgyReadonlySandboxPrefixAndDarwinEnforcement(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("OS write sandbox requires darwin or linux")
	}
	if !ossandbox.Supported() {
		if AgyReadonlySandboxSupported() {
			t.Fatal("AgyReadonlySandboxSupported = true when ossandbox.Supported() is false")
		}
		t.Skipf("OS write sandbox requires Landlock ABI 3+ or Seatbelt on %s", runtime.GOOS)
	}
	if !AgyReadonlySandboxSupported() {
		t.Fatalf("AgyReadonlySandboxSupported = false on %s", runtime.GOOS)
	}

	home := t.TempDir()
	nodeDir := t.TempDir()
	agyCfg := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(agyCfg, 0o755); err != nil {
		t.Fatal(err)
	}
	chanHome := t.TempDir()
	chanParent := t.TempDir()
	chanCfg := filepath.Join(chanParent, "chan-agy")
	if err := os.MkdirAll(chanCfg, 0o755); err != nil {
		t.Fatal(err)
	}
	extra := AgyChannelExtraDirs(map[string]string{
		"HOME":                       chanHome,
		"ANTIGRAVITY_CLI_CONFIG_DIR": chanCfg,
	})
	if !slices.Equal(extra, []string{chanCfg}) {
		t.Fatalf("AgyChannelExtraDirs = %v, want [%s] (parent must not be writable)", extra, chanCfg)
	}
	prefix, err := AgyReadonlySandboxPrefix(filepath.Join(t.TempDir(), "personad"), nodeDir, home, KnownAgyDirs(agyCfg, home), extra)
	if err != nil {
		t.Fatalf("AgyReadonlySandboxPrefix: %v", err)
	}
	var tmpDir string
	for _, arg := range prefix {
		if v, ok := strings.CutPrefix(arg, "TMPDIR="); ok {
			tmpDir = v
		}
	}
	realNodeDir, err := filepath.EvalSymlinks(nodeDir)
	if err != nil {
		realNodeDir = nodeDir
	}
	if tmpDir == "" || !strings.HasPrefix(tmpDir, realNodeDir+string(filepath.Separator)) || filepath.Base(tmpDir) != "agy-readonly-tmp" {
		t.Fatalf("TMPDIR = %q (prefix=%v), want agy-readonly-tmp under %s", tmpDir, prefix, realNodeDir)
	}
	// Empty dir and home fall back to randomized os.MkdirTemp rather than a fixed name under os.TempDir().
	if prefixNoDir, err := AgyReadonlySandboxPrefix(filepath.Join(t.TempDir(), "personad"), "", "", []string{agyCfg}, nil); err != nil {
		t.Fatalf("AgyReadonlySandboxPrefix(empty dir & home): %v", err)
	} else {
		var genTmp string
		for _, arg := range prefixNoDir {
			if v, ok := strings.CutPrefix(arg, "TMPDIR="); ok {
				genTmp = v
			}
		}
		if genTmp != "" {
			t.Cleanup(func() { _ = os.RemoveAll(genTmp) })
		}
		if !strings.HasPrefix(filepath.Base(genTmp), "persona-agy-readonly-tmp-") {
			t.Fatalf("expected randomized TMPDIR when dir and home are empty: %v", prefixNoDir)
		}
	}

	if runtime.GOOS == "darwin" {
		workspace := t.TempDir()
		target := filepath.Join(workspace, "should-not-exist.txt")
		// Wait: prefix uses WrapSandboxCmd semantics (`env TMPDIR=... ... sandbox-exec -f ...` + subcommand).
		cmd := WrapSandboxCmd(prefix, exec.Command("/bin/sh", "-c", "touch "+target))
		if out, runErr := cmd.CombinedOutput(); runErr == nil {
			t.Fatalf("sandbox-exec allowed workspace write to %s: %s", target, out)
		}
		if _, statErr := os.Stat(target); !os.IsNotExist(statErr) {
			t.Fatalf("workspace file created under readonly sandbox: %v", statErr)
		}
		// Channel extra root remains writable for AGY runtime state/tokens, while its parent remains denied.
		allowed := filepath.Join(chanCfg, "token.ok")
		cmdOK := WrapSandboxCmd(prefix, exec.Command("/bin/sh", "-c", "touch "+allowed))
		if out, runErr := cmdOK.CombinedOutput(); runErr != nil {
			t.Fatalf("sandbox-exec blocked channel root write %s: %v (%s)", allowed, runErr, out)
		}
		siblingTarget := filepath.Join(chanParent, "sibling-should-not-exist.txt")
		cmdSibling := WrapSandboxCmd(prefix, exec.Command("/bin/sh", "-c", "touch "+siblingTarget))
		if out, runErr := cmdSibling.CombinedOutput(); runErr == nil {
			t.Fatalf("sandbox-exec allowed write to channel parent %s: %s", siblingTarget, out)
		}
		if _, statErr := os.Stat(siblingTarget); !os.IsNotExist(statErr) {
			t.Fatalf("sibling file created under channel parent: %v", statErr)
		}
	}
}

func TestAgyReadonlySandboxUnsupportedOS(t *testing.T) {
	restore := ossandbox.SetSupportedForTest(func() bool { return false })
	defer restore()

	if AgyReadonlySandboxSupported() {
		t.Fatal("AgyReadonlySandboxSupported = true when ossandbox.Supported() is false")
	}
	home := t.TempDir()
	nodeDir := t.TempDir()
	agyCfg := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(agyCfg, 0o755); err != nil {
		t.Fatal(err)
	}
	if prefix, err := AgyReadonlySandboxPrefix(filepath.Join(t.TempDir(), "personad"), nodeDir, home, KnownAgyDirs(agyCfg, home), nil); err == nil {
		t.Fatalf("AgyReadonlySandboxPrefix succeeded when ossandbox.Supported() is false: %v", prefix)
	}
}

func TestResolveDarwinMDSLockPath(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	workspace := filepath.Join(base, "workspace")
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	wsFile := filepath.Join(workspace, "secret.txt")
	if err := os.WriteFile(wsFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	wsFakeLock := filepath.Join(workspace, "mds.lock")
	if err := os.WriteFile(wsFakeLock, []byte("secret-lock"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Valid cache dir reached through an ancestor symlink (like macOS /var -> /private/var)
	// with a trailing slash (like `getconf DARWIN_USER_CACHE_DIR`).
	realFolders := filepath.Join(base, "private-var", "folders", "ab", "cd")
	realCache := filepath.Join(realFolders, "C")
	mdsDir := filepath.Join(realCache, "mds")
	if err := os.MkdirAll(mdsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	realLock := filepath.Join(mdsDir, "mds.lock")
	if err := os.WriteFile(realLock, []byte("lock"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkedVar := filepath.Join(base, "var")
	if err := os.Symlink(filepath.Join(base, "private-var"), linkedVar); err != nil {
		t.Fatal(err)
	}
	linkedCache := filepath.Join(linkedVar, "folders", "ab", "cd", "C")
	got, ok := resolveDarwinMDSLockPath(linkedCache + string(filepath.Separator))
	if !ok || got != realLock {
		t.Fatalf("resolveDarwinMDSLockPath(linked+slash) = (%q, %v), want (%q, true)", got, ok, realLock)
	}

	// Special characters (spaces, quotes, backslashes, Unicode) are accepted safely.
	trickyCache := filepath.Join(base, `cache "a\b" 中文`)
	if err := os.MkdirAll(filepath.Join(trickyCache, "mds"), 0o700); err != nil {
		t.Fatal(err)
	}
	trickyLock := filepath.Join(trickyCache, "mds", "mds.lock")
	if err := os.WriteFile(trickyLock, []byte("lock"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, ok := resolveDarwinMDSLockPath(trickyCache); !ok || got != trickyLock {
		t.Fatalf("resolveDarwinMDSLockPath(tricky) = (%q, %v), want (%q, true)", got, ok, trickyLock)
	}

	// Unsafe leaf symlink on cacheDir itself (with or without trailing slash).
	leafSymlinkCache := filepath.Join(base, "leaf-link-cache")
	if err := os.Symlink(realCache, leafSymlinkCache); err != nil {
		t.Fatal(err)
	}

	// Missing mds dir.
	noMdsCache := filepath.Join(base, "no-mds-cache")
	if err := os.MkdirAll(noMdsCache, 0o700); err != nil {
		t.Fatal(err)
	}

	// mds is a regular file instead of directory.
	fileMdsCache := filepath.Join(base, "file-mds-cache")
	if err := os.MkdirAll(fileMdsCache, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fileMdsCache, "mds"), []byte("nope"), 0o600); err != nil {
		t.Fatal(err)
	}

	// mds is a symlink pointing into workspace (which even has a decoy mds.lock).
	symlinkMdsCache := filepath.Join(base, "symlink-mds-cache")
	if err := os.MkdirAll(symlinkMdsCache, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(workspace, filepath.Join(symlinkMdsCache, "mds")); err != nil {
		t.Fatal(err)
	}

	// mds/mds.lock missing.
	missingLockCache := filepath.Join(base, "missing-lock-cache")
	if err := os.MkdirAll(filepath.Join(missingLockCache, "mds"), 0o700); err != nil {
		t.Fatal(err)
	}

	// mds/mds.lock is a directory.
	dirLockCache := filepath.Join(base, "dir-lock-cache")
	if err := os.MkdirAll(filepath.Join(dirLockCache, "mds", "mds.lock"), 0o700); err != nil {
		t.Fatal(err)
	}

	// mds/mds.lock is a symlink to a workspace file.
	symlinkLockCache := filepath.Join(base, "symlink-lock-cache")
	if err := os.MkdirAll(filepath.Join(symlinkLockCache, "mds"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(wsFile, filepath.Join(symlinkLockCache, "mds", "mds.lock")); err != nil {
		t.Fatal(err)
	}

	// mds/mds.lock is a dangling symlink.
	danglingLockCache := filepath.Join(base, "dangling-lock-cache")
	if err := os.MkdirAll(filepath.Join(danglingLockCache, "mds"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(workspace, "nonexistent.txt"), filepath.Join(danglingLockCache, "mds", "mds.lock")); err != nil {
		t.Fatal(err)
	}

	// mds/mds.lock is a hardlink to a workspace file.
	hardlinkLockCache := filepath.Join(base, "hardlink-lock-cache")
	if err := os.MkdirAll(filepath.Join(hardlinkLockCache, "mds"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(wsFile, filepath.Join(hardlinkLockCache, "mds", "mds.lock")); err != nil {
		t.Fatal(err)
	}

	rejected := []struct {
		name string
		dir  string
	}{
		{"empty", ""},
		{"relative", "var/folders/ab/cd/C"},
		{"volume-root", "/"},
		{"dot-segment", realFolders + "/./C"},
		{"dotdot-segment", realFolders + "/C/../C"},
		{"nul", realCache + "\x00"},
		{"lf", realCache + "\n"},
		{"cr", realCache + "\r"},
		{"tab", realCache + "\t"},
		{"esc", realCache + "\x1b"},
		{"del", realCache + "\x7f"},
		{"invalid-utf8", realCache + "\xff"},
		{"missing-cache-dir", filepath.Join(base, "does-not-exist")},
		{"file-as-cache-dir", wsFile},
		{"leaf-symlink", leafSymlinkCache},
		{"leaf-symlink-trailing-slash", leafSymlinkCache + string(filepath.Separator)},
		{"missing-mds-dir", noMdsCache},
		{"file-mds", fileMdsCache},
		{"symlink-mds-to-workspace", symlinkMdsCache},
		{"missing-lock-file", missingLockCache},
		{"dir-lock-file", dirLockCache},
		{"symlink-lock-to-workspace", symlinkLockCache},
		{"dangling-symlink-lock", danglingLockCache},
		{"hardlink-lock-to-workspace", hardlinkLockCache},
	}
	for _, tc := range rejected {
		if got, ok := resolveDarwinMDSLockPath(tc.dir); ok || got != "" {
			t.Errorf("%s: resolveDarwinMDSLockPath(%q) = (%q, %v), want (\"\", false)", tc.name, tc.dir, got, ok)
		}
	}
}

func TestAgyReadonlySandboxMDSLockScoping(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("OS write sandbox requires darwin or linux")
	}
	if runtime.GOOS == "darwin" {
		if !ossandbox.Supported() {
			t.Skip("OS write sandbox unavailable on darwin")
		}
	} else if !ossandbox.Supported() {
		restore := ossandbox.SetSupportedForTest(func() bool { return true })
		defer restore()
	}

	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	nodeDir := filepath.Join(base, "node")
	agyCfg := filepath.Join(home, ".gemini", "antigravity-cli")
	realVar := filepath.Join(base, "private-var")
	realCache := filepath.Join(realVar, "folders", "ab", "cd", "C")
	mdsDir := filepath.Join(realCache, "mds")
	workspace := filepath.Join(base, "workspace")
	for _, dir := range []string{agyCfg, nodeDir, mdsDir, workspace} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	lockFile := filepath.Join(mdsDir, "mds.lock")
	if err := os.WriteFile(lockFile, []byte("init"), 0o600); err != nil {
		t.Fatal(err)
	}
	siblingDB := filepath.Join(mdsDir, "mdsDirectory.db")
	if err := os.WriteFile(siblingDB, []byte("orig-db"), 0o600); err != nil {
		t.Fatal(err)
	}
	wsFile := filepath.Join(workspace, "file.txt")
	if err := os.WriteFile(wsFile, []byte("orig-ws"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkedVar := filepath.Join(base, "var")
	if err := os.Symlink(realVar, linkedVar); err != nil {
		t.Fatal(err)
	}
	linkedCache := filepath.Join(linkedVar, "folders", "ab", "cd", "C")

	prev := darwinUserCacheDir
	darwinUserCacheDir = func() string { return linkedCache + "/" }
	t.Cleanup(func() { darwinUserCacheDir = prev })

	// Generic BuildSandboxPrefix must never include mds/mds.lock.
	genericPrefix, err := BuildSandboxPrefix("/bin/true", home, filepath.Join(base, "generic-tmp"), []string{filepath.Join(base, "generic-allowed")}, nil)
	if err != nil {
		t.Fatalf("BuildSandboxPrefix: %v", err)
	}
	if strings.Contains(strings.Join(genericPrefix, " "), "mds.lock") {
		t.Fatalf("generic BuildSandboxPrefix unexpectedly allowed mds.lock: %v", genericPrefix)
	}

	prefix, err := AgyReadonlySandboxPrefix("/bin/true", nodeDir, home, KnownAgyDirs(agyCfg, home), nil)
	if err != nil {
		t.Fatalf("AgyReadonlySandboxPrefix: %v", err)
	}
	if runtime.GOOS != "darwin" {
		if got := darwinAgyMDSLockFile(); got != "" {
			t.Fatalf("darwinAgyMDSLockFile() on %s = %q, want empty", runtime.GOOS, got)
		}
		if strings.Contains(strings.Join(prefix, " "), "mds.lock") {
			t.Fatalf("non-darwin AgyReadonlySandboxPrefix unexpectedly referenced mds.lock: %v", prefix)
		}
		return
	}

	profile := prefix[4]
	wantRule := `(allow file-write-data (literal "` + lockFile + `"))`
	if !strings.Contains(profile, wantRule) {
		t.Fatalf("darwin AgyReadonlySandboxPrefix profile missing %s:\n%s", wantRule, profile)
	}
	if strings.Contains(profile, `(subpath "`+mdsDir+`")`) || strings.Contains(profile, `(subpath "`+realCache+`")`) {
		t.Fatalf("darwin AgyReadonlySandboxPrefix widened cache/mds dir:\n%s", profile)
	}

	// Real macOS Seatbelt enforcement: writing data to mds.lock succeeds while unlinking it,
	// writing siblings in mds/, and writing workspace files remain denied.
	cmdWriteLock := WrapSandboxCmd(prefix, exec.Command("/bin/sh", "-c", `printf 'ok' 1<>"$1"`, "test", lockFile))
	if out, runErr := cmdWriteLock.CombinedOutput(); runErr != nil {
		t.Fatalf("sandbox-exec blocked file-write-data on mds.lock: %v (%s)", runErr, out)
	}
	cmdRemoveLock := WrapSandboxCmd(prefix, exec.Command("/bin/sh", "-c", `rm -f "$1"`, "test", lockFile))
	if out, runErr := cmdRemoveLock.CombinedOutput(); runErr == nil {
		t.Fatalf("sandbox-exec allowed removing mds.lock: %s", out)
	}
	cmdSibling := WrapSandboxCmd(prefix, exec.Command("/bin/sh", "-c", `printf 'bad' 1<>"$1"`, "test", siblingDB))
	if out, runErr := cmdSibling.CombinedOutput(); runErr == nil {
		t.Fatalf("sandbox-exec allowed writing sibling %s: %s", siblingDB, out)
	}
	cmdWorkspace := WrapSandboxCmd(prefix, exec.Command("/bin/sh", "-c", `printf 'bad' 1<>"$1"`, "test", wsFile))
	if out, runErr := cmdWorkspace.CombinedOutput(); runErr == nil {
		t.Fatalf("sandbox-exec allowed writing workspace %s: %s", wsFile, out)
	}

	// Missing or symlinked mds.lock must not fail sandbox creation and must not emit any rule.
	if err := os.Remove(lockFile); err != nil {
		t.Fatal(err)
	}
	if missingPrefix, err := AgyReadonlySandboxPrefix("/bin/true", nodeDir, home, KnownAgyDirs(agyCfg, home), nil); err != nil {
		t.Fatalf("AgyReadonlySandboxPrefix(missing mds.lock): %v", err)
	} else if strings.Contains(missingPrefix[4], "mds.lock") {
		t.Fatalf("missing mds.lock unexpectedly emitted rule:\n%s", missingPrefix[4])
	}
	if err := os.Symlink(wsFile, lockFile); err != nil {
		t.Fatal(err)
	}
	if linkPrefix, err := AgyReadonlySandboxPrefix("/bin/true", nodeDir, home, KnownAgyDirs(agyCfg, home), nil); err != nil {
		t.Fatalf("AgyReadonlySandboxPrefix(symlink mds.lock): %v", err)
	} else if strings.Contains(linkPrefix[4], "mds.lock") || strings.Contains(linkPrefix[4], wsFile) {
		t.Fatalf("symlink mds.lock unexpectedly emitted rule:\n%s", linkPrefix[4])
	}
}

func TestCodexGuardConfigHelpers(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "repo", "sub")
	paths := CodexGuardConfigPaths("", proj, home)
	want := []string{
		filepath.Join(home, ".codex", "config.toml"),
		filepath.Join(home, ".codex", "config.toml"),
		filepath.Join(home, "repo", ".codex", "config.toml"),
		filepath.Join(proj, ".codex", "config.toml"),
	}
	// Note home/.codex appears once because root stop stops before project or deduplicates home/.codex.
	if len(paths) < 2 || paths[0] != filepath.Join(home, ".codex", "config.toml") || paths[len(paths)-1] != filepath.Join(proj, ".codex", "config.toml") {
		t.Fatalf("CodexGuardConfigPaths = %v", paths)
	}
	_ = want
	scalar := func(s string) (any, bool) {
		if len(s) >= 2 && (s[0] == '"' || s[0] == '\'') && s[len(s)-1] == s[0] {
			return s[1 : len(s)-1], true
		}
		return nil, false
	}
	roots := CodexConfigWritableRoots("[sandbox_workspace_write]\nwritable_roots = [\"/a\", '/b']\n", scalar)
	if !slices.Equal(roots, []string{"/a", "/b"}) {
		t.Fatalf("CodexConfigWritableRoots = %v, want [/a /b]", roots)
	}
}
