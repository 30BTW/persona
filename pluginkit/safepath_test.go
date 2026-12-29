package pluginkit

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

// mustMkdir creates dir and fails the test on error.
func mustMkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %q: %v", dir, err)
	}
}

// requireEscape asserts err is non-nil and wraps ErrPathEscape.
func requireEscape(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected ErrPathEscape, got nil")
	}
	if !errors.Is(err, ErrPathEscape) {
		t.Fatalf("error %v does not wrap ErrPathEscape", err)
	}
}

func TestJoinUnderHappyPaths(t *testing.T) {
	root := t.TempDir()

	cases := []struct {
		name  string
		elems []string
		want  string
	}{
		{"single file", []string{"note.md"}, "note.md"},
		{"nested relative", []string{"skills", "notes", "SKILL.md"}, filepath.Join("skills", "notes", "SKILL.md")},
		{"one combined fragment", []string{"a/b/c.txt"}, filepath.Join("a", "b", "c.txt")},
		{"dot segments", []string{".", "a", ".", "b"}, filepath.Join("a", "b")},
		{"in-root dotdot", []string{"a", "..", "b.txt"}, "b.txt"},
		{"empty elems", nil, "."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := JoinUnder(root, tc.elems...)
			if err != nil {
				t.Fatalf("JoinUnder(%v): %v", tc.elems, err)
			}
			want := filepath.Join(root, tc.want)
			if got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		})
	}
}

func TestJoinUnderAllowsNonExistentPaths(t *testing.T) {
	root := t.TempDir()
	// Neither the file nor its multi-level parent directory exists yet.
	got, err := JoinUnder(root, "new", "sub", "dir", "file.txt")
	if err != nil {
		t.Fatalf("JoinUnder new nested path: %v", err)
	}
	if want := filepath.Join(root, "new", "sub", "dir", "file.txt"); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	// A root that does not exist yet is still a valid base.
	missingRoot := filepath.Join(t.TempDir(), "created-later")
	got, err = JoinUnder(missingRoot, "a", "b.md")
	if err != nil {
		t.Fatalf("JoinUnder missing root: %v", err)
	}
	if want := filepath.Join(missingRoot, "a", "b.md"); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestJoinUnderRejectsTraversal(t *testing.T) {
	root := t.TempDir()
	bad := [][]string{
		{".."},
		{"../outside.txt"},
		{"a", "..", "..", "outside.txt"},
		{"a/../../outside.txt"},
		{"..", "..", "etc", "passwd"},
	}
	for _, elems := range bad {
		t.Run(strings.Join(elems, "/"), func(t *testing.T) {
			_, err := JoinUnder(root, elems...)
			requireEscape(t, err)
		})
	}
}

func TestJoinUnderRejectsAbsoluteFragments(t *testing.T) {
	root := t.TempDir()
	bad := []string{
		"/etc/passwd",
		`\etc\passwd`,
		"//server/share/x",
		`\\server\share\x`,
		"C:\\Windows\\system32\\x",
		"C:/Windows/x",
		"a//../../etc", // internal traversal still caught
	}
	for _, frag := range bad {
		t.Run(frag, func(t *testing.T) {
			_, err := JoinUnder(root, frag)
			requireEscape(t, err)
		})
	}
}

func TestJoinUnderRejectsNUL(t *testing.T) {
	root := t.TempDir()
	if _, err := JoinUnder(root, "ok\x00evil"); err == nil {
		t.Fatal("NUL byte accepted")
	} else {
		requireEscape(t, err)
	}
}

func TestJoinUnderRejectsEmptyRoot(t *testing.T) {
	for _, root := range []string{"", "   "} {
		if _, err := JoinUnder(root, "x"); err == nil {
			t.Fatalf("empty root %q accepted", root)
		} else {
			requireEscape(t, err)
		}
	}
}

func TestJoinUnderSymlinks(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	outside := filepath.Join(base, "outside")
	mustMkdir(t, root)
	mustMkdir(t, outside)

	// Directory symlink pointing outside root: traversing it must be rejected.
	if err := os.Symlink(outside, filepath.Join(root, "escape-dir")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if _, err := JoinUnder(root, "escape-dir", "pwned.txt"); err == nil {
		t.Fatal("path through escaping directory symlink accepted")
	} else {
		requireEscape(t, err)
	}

	// File symlink pointing outside root must be rejected.
	outsideFile := filepath.Join(outside, "target.txt")
	if err := os.WriteFile(outsideFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(root, "evil.txt")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if _, err := JoinUnder(root, "evil.txt"); err == nil {
		t.Fatal("escaping file symlink accepted")
	} else {
		requireEscape(t, err)
	}

	// A symlink that stays inside root is legal.
	realDir := filepath.Join(root, "real")
	mustMkdir(t, realDir)
	if err := os.Symlink(realDir, filepath.Join(root, "inside-link")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	got, err := JoinUnder(root, "inside-link", "new.txt")
	if err != nil {
		t.Fatalf("internal symlink rejected: %v", err)
	}
	if want := filepath.Join(root, "inside-link", "new.txt"); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestResolveUnderRelativeAndAbsolute(t *testing.T) {
	root := t.TempDir()
	mustMkdir(t, filepath.Join(root, "sub"))

	// Relative target resolves beneath root.
	got, err := ResolveUnder(root, filepath.Join("sub", "file.txt"))
	if err != nil {
		t.Fatalf("relative resolve: %v", err)
	}
	if want := filepath.Join(root, "sub", "file.txt"); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	// Absolute target inside root is accepted and normalized.
	absInside := filepath.Join(root, "sub", "..", "sub", "x.txt")
	got, err = ResolveUnder(root, absInside)
	if err != nil {
		t.Fatalf("absolute inside resolve: %v", err)
	}
	if want := filepath.Join(root, "sub", "x.txt"); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	// Non-existing deep target is allowed.
	if _, err := ResolveUnder(root, "a/b/c/new.md"); err != nil {
		t.Fatalf("missing deep target: %v", err)
	}
}

func TestResolveUnderEqualRootAllowed(t *testing.T) {
	root := t.TempDir()
	for _, target := range []string{".", root} {
		got, err := ResolveUnder(root, target)
		if err != nil {
			t.Fatalf("target %q rejected: %v", target, err)
		}
		if got != filepath.Clean(root) {
			t.Fatalf("target %q: got %q, want %q", target, got, filepath.Clean(root))
		}
	}
}

func TestResolveUnderRejectsSamePrefixSibling(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "app")
	sibling := filepath.Join(base, "app-evil")
	mustMkdir(t, root)
	mustMkdir(t, sibling)

	// The classic strings.HasPrefix(root, ...) confusion must be stopped by
	// filepath.Rel: /tmp/.../app-evil is not beneath /tmp/.../app.
	evil := filepath.Join(sibling, "secret.txt")
	if _, err := ResolveUnder(root, evil); err == nil {
		t.Fatal("same-prefix sibling path accepted")
	} else {
		requireEscape(t, err)
	}

	// Relative traversal that reaches the sibling is rejected too.
	if _, err := ResolveUnder(root, filepath.Join("..", "app-evil", "secret.txt")); err == nil {
		t.Fatal("relative sibling traversal accepted")
	} else {
		requireEscape(t, err)
	}
}

func TestResolveUnderRejectsOutsideAndTraversal(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []string{
		outside,
		"../outside.txt",
		"../../etc/passwd",
		"/etc/passwd",
		`\etc\passwd`,
		"C:/Windows/x",
		"a/../../b",
		"",
		"ok\x00evil",
	}
	for _, target := range cases {
		t.Run(target, func(t *testing.T) {
			_, err := ResolveUnder(root, target)
			requireEscape(t, err)
		})
	}
}

func TestResolveUnderSymlinks(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	outside := filepath.Join(base, "outside")
	mustMkdir(t, root)
	mustMkdir(t, outside)

	// Existing directory symlink pointing outside: even a missing child is
	// rejected because the longest existing ancestor resolves outside.
	if err := os.Symlink(outside, filepath.Join(root, "link-dir")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if _, err := ResolveUnder(root, filepath.Join(root, "link-dir", "new.txt")); err == nil {
		t.Fatal("escaping directory symlink accepted")
	} else {
		requireEscape(t, err)
	}

	// Existing final-file symlink pointing outside.
	outsideFile := filepath.Join(outside, "f.txt")
	if err := os.WriteFile(outsideFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(root, "link-file")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if _, err := ResolveUnder(root, filepath.Join(root, "link-file")); err == nil {
		t.Fatal("escaping file symlink accepted")
	} else {
		requireEscape(t, err)
	}

	// Internal symlink to a real directory inside root is allowed.
	real := filepath.Join(root, "real")
	mustMkdir(t, real)
	if err := os.Symlink(real, filepath.Join(root, "inner")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if _, err := ResolveUnder(root, filepath.Join("inner", "deep", "x")); err != nil {
		t.Fatalf("internal symlink rejected: %v", err)
	}
}

func TestResolveUnderEmptyRoot(t *testing.T) {
	if _, err := ResolveUnder("", "x"); err == nil {
		t.Fatal("empty root accepted")
	} else {
		requireEscape(t, err)
	}
}

func TestResolveUnderRejectsWindowsAbsoluteRefsEvenWhenCwdInsideRoot(t *testing.T) {
	root := t.TempDir()
	// Anchor the process working directory inside root. Without the explicit
	// drive/backslash guard, filepath.Abs would resolve "C:/Windows/x" against
	// this cwd and wrongly accept it.
	t.Chdir(root)

	for _, target := range []string{"C:/Windows/x", `C:\Windows\x`, `\Windows\x`, `\\server\share\x`} {
		t.Run(target, func(t *testing.T) {
			if _, err := ResolveUnder(root, target); err == nil {
				t.Fatalf("ResolveUnder(%q) accepted with cwd inside root", target)
			} else {
				requireEscape(t, err)
			}
		})
	}
}

func TestRootWithNULRejected(t *testing.T) {
	for _, root := range []string{"bad\x00root", "/tmp/app\x00"} {
		if _, err := JoinUnder(root, "x"); err == nil {
			t.Fatalf("JoinUnder accepted NUL root %q", root)
		} else {
			requireEscape(t, err)
		}
		if _, err := ResolveUnder(root, "x"); err == nil {
			t.Fatalf("ResolveUnder accepted NUL root %q", root)
		} else {
			requireEscape(t, err)
		}
	}
}

func TestSafePathUnreadableDirFailsClosed(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod 0o000 directory permissions are not enforced for root or Windows")
	}

	base := t.TempDir()
	root := filepath.Join(base, "root")
	outside := filepath.Join(base, "outside")
	locked := filepath.Join(root, "locked")
	mustMkdir(t, locked)
	mustMkdir(t, outside)

	outsideFile := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	escapeLink := filepath.Join(locked, "escape")
	if err := os.Symlink(outsideFile, escapeLink); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}

	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatalf("chmod 0o000 %q: %v", locked, err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(locked, 0o700)
	})

	if _, err := os.Lstat(escapeLink); !errors.Is(err, os.ErrPermission) {
		t.Skipf("unreadable directory did not return permission error (got %v)", err)
	}

	if _, err := existingAncestor(escapeLink); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("existingAncestor(%q) err = %v, want os.ErrPermission", escapeLink, err)
	}
	if _, err := JoinUnder(root, "locked", "escape"); err == nil {
		t.Fatal("JoinUnder accepted escaping symlink inside unreadable directory")
	} else {
		requireEscape(t, err)
	}
	if _, err := JoinUnder(root, "locked", "missing", "deep.txt"); err == nil {
		t.Fatal("JoinUnder accepted nested path inside unreadable directory")
	} else {
		requireEscape(t, err)
	}
	if _, err := ResolveUnder(root, escapeLink); err == nil {
		t.Fatal("ResolveUnder accepted absolute escaping symlink inside unreadable directory")
	} else {
		requireEscape(t, err)
	}
	if _, err := ResolveUnder(root, filepath.Join("locked", "escape")); err == nil {
		t.Fatal("ResolveUnder accepted relative escaping symlink inside unreadable directory")
	} else {
		requireEscape(t, err)
	}
}

func TestSafePathSymlinkLoopFailsClosed(t *testing.T) {
	root := t.TempDir()
	loopA := filepath.Join(root, "loop-a")
	loopB := filepath.Join(root, "loop-b")
	if err := os.Symlink(loopB, loopA); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if err := os.Symlink(loopA, loopB); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}

	child := filepath.Join(loopA, "child.txt")
	if _, err := existingAncestor(child); err == nil {
		t.Fatalf("existingAncestor(%q) succeeded on symlink loop", child)
	} else if runtime.GOOS != "windows" && !errors.Is(err, syscall.ELOOP) {
		t.Fatalf("existingAncestor(%q) err = %v, want syscall.ELOOP", child, err)
	}

	for _, elems := range [][]string{
		{"loop-a"},
		{"loop-a", "child.txt"},
		{"loop-a", "nested", "child.txt"},
	} {
		if _, err := JoinUnder(root, elems...); err == nil {
			t.Fatalf("JoinUnder(%v) accepted symlink loop", elems)
		} else {
			requireEscape(t, err)
		}
	}

	for _, target := range []string{
		loopA,
		child,
		filepath.Join("loop-a", "child.txt"),
	} {
		if _, err := ResolveUnder(root, target); err == nil {
			t.Fatalf("ResolveUnder(%q) accepted symlink loop", target)
		} else {
			requireEscape(t, err)
		}
	}
}

func TestSafePathNonExistentAndNotDirAncestors(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	outside := filepath.Join(base, "outside")
	mustMkdir(t, root)
	mustMkdir(t, outside)

	// Normal multi-level non-existent paths under root remain allowed.
	wantNested := filepath.Join(root, "missing", "nested", "file.txt")
	if got, err := JoinUnder(root, "missing", "nested", "file.txt"); err != nil {
		t.Fatalf("JoinUnder nested non-existent path: %v", err)
	} else if got != wantNested {
		t.Fatalf("JoinUnder nested non-existent path = %q, want %q", got, wantNested)
	}
	if got, err := ResolveUnder(root, filepath.Join("missing", "nested", "file.txt")); err != nil {
		t.Fatalf("ResolveUnder nested non-existent path: %v", err)
	} else if got != wantNested {
		t.Fatalf("ResolveUnder nested non-existent path = %q, want %q", got, wantNested)
	}

	// A regular file inside root causes ENOTDIR when stating descendants;
	// existingAncestor climbs to the file and confirms it stays within root.
	regularFile := filepath.Join(root, "regular.txt")
	if err := os.WriteFile(regularFile, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantNotDir := filepath.Join(root, "regular.txt", "child.txt")
	if got, err := JoinUnder(root, "regular.txt", "child.txt"); err != nil {
		t.Fatalf("JoinUnder ENOTDIR child: %v", err)
	} else if got != wantNotDir {
		t.Fatalf("JoinUnder ENOTDIR child = %q, want %q", got, wantNotDir)
	}
	wantDeepNotDir := filepath.Join(root, "regular.txt", "deep", "child.txt")
	if got, err := JoinUnder(root, "regular.txt", "deep", "child.txt"); err != nil {
		t.Fatalf("JoinUnder deep ENOTDIR child: %v", err)
	} else if got != wantDeepNotDir {
		t.Fatalf("JoinUnder deep ENOTDIR child = %q, want %q", got, wantDeepNotDir)
	}
	if got, err := ResolveUnder(root, wantNotDir); err != nil {
		t.Fatalf("ResolveUnder ENOTDIR child: %v", err)
	} else if got != wantNotDir {
		t.Fatalf("ResolveUnder ENOTDIR child = %q, want %q", got, wantNotDir)
	}

	// An escaping file symlink as a non-directory parent must still be caught
	// once existingAncestor climbs past ENOTDIR to the symlink itself.
	outsideFile := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	outsideFileLink := filepath.Join(root, "outside-file-link")
	if err := os.Symlink(outsideFile, outsideFileLink); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if _, err := JoinUnder(root, "outside-file-link", "child.txt"); err == nil {
		t.Fatal("JoinUnder accepted ENOTDIR descendant through escaping file symlink")
	} else {
		requireEscape(t, err)
	}
	if _, err := ResolveUnder(root, filepath.Join(outsideFileLink, "child.txt")); err == nil {
		t.Fatal("ResolveUnder accepted ENOTDIR descendant through escaping file symlink")
	} else {
		requireEscape(t, err)
	}
}
