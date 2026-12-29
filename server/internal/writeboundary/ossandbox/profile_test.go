package ossandbox

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// TestSeatbeltProfileKeepsOrdinaryRunes checks that roots which are not plain ASCII still reach the
// profile as the bytes that name them. strconv.Quote rewrote control and other non-printable runes
// into \x or \u escapes.
func TestSeatbeltProfileKeepsOrdinaryRunes(t *testing.T) {
	roots := []string{"/Users/u/中文目录", "/tmp/emoji-😀-❤️-👨‍💻", `/tmp/a"b`, `/tmp/a\b`}
	profile := seatbeltProfile(roots, nil)
	for _, root := range roots {
		want := "(allow file-write* (subpath " + seatbeltString(root) + "))"
		if !strings.Contains(profile, want) {
			t.Errorf("profile does not carry %q as is: want %q\n%s", root, want, profile)
		}
	}
	if strings.ContainsAny(profile, "\x1b") || strings.Contains(profile, `\u`) || strings.Contains(profile, `\x`) {
		t.Errorf("profile contains an escape or control byte the profile reader may not accept:\n%s", profile)
	}
	if got, want := strings.Count(profile, "(allow file-write*"), len(roots); got != want {
		t.Errorf("profile has %d writable root rules, want %d", got, want)
	}
	if got, want := balancedParens(profile), 0; got != want {
		t.Errorf("profile parentheses are unbalanced: %d", got)
	}
}

func TestSeatbeltProfileEscapesOnlyQuoteAndBackslash(t *testing.T) {
	for in, want := range map[string]string{
		`/a`:              `"/a"`,
		`/a"b`:            `"/a\"b"`,
		`/a\b`:            `"/a\\b"`,
		`/a\"b`:           `"/a\\\"b"`,
		`/a)b`:            `"/a)b"`,
		`/a b`:            `"/a b"`,
		`/a;b;c`:          `"/a;b;c"`,
		"/a\nb":           `"/a` + "\n" + `b"`,
		"/中文":             `"/中文"`,
		"/a\uFE0F\u200Db": `"/a` + "\uFE0F\u200D" + `b"`,
		"/tmp\xff":        `"/tmp` + "\uFFFD" + `"`,
	} {
		if got := seatbeltString(in); got != want {
			t.Errorf("seatbeltString(%q) = %q, want %q", in, got, want)
		}
	}
}

// balancedParens returns the depth left over after walking the quoted strings of profile.
func balancedParens(profile string) int {
	depth, inString := 0, false
	for i := 0; i < len(profile); i++ {
		switch c := profile[i]; {
		case inString && c == '\\':
			i++
		case c == '"':
			inString = !inString
		case inString:
		case c == '(':
			depth++
		case c == ')':
			depth--
		}
	}
	if inString {
		return -1
	}
	return depth
}

// TestSeatbeltProfileSpellsRootThroughAncestorLink checks that a root reached through a symbolic
// link in an ancestor is allowed under both its given and its resolved name.
func TestSeatbeltProfileSpellsRootThroughAncestorLink(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(parent, "root")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(parent, link); err != nil {
		t.Skipf("cannot create a symbolic link: %v", err)
	}
	given := filepath.Join(link, "root")
	profile := seatbeltProfile([]string{given}, nil)
	for _, spelling := range []string{given, root} {
		if want := "(allow file-write* (subpath " + seatbeltString(spelling) + "))"; !strings.Contains(profile, want) {
			t.Errorf("profile does not allow %q: want %q\n%s", spelling, want, profile)
		}
	}
	if got := strings.Count(profile, "(allow file-write*"); got != 2 {
		t.Errorf("profile has %d writable root rules, want 2\n%s", got, profile)
	}
	// Passing both the linked and resolved spellings must not emit duplicate rules.
	if dedup := seatbeltProfile([]string{given, root}, nil); strings.Count(dedup, "(allow file-write*") != 2 {
		t.Errorf("profile with duplicate spellings has %d rules, want 2\n%s", strings.Count(dedup, "(allow file-write*"), dedup)
	}
}

// TestSeatbeltProfileDoesNotWidenLinkOrMissingRoot checks that a root which is itself a link
// (with or without a trailing separator or dot segment), which ends in "..", or which does not
// exist, is spelled only as given. A link in the last component must not turn into permission
// for its target, and a parent climb must never emit the volume root.
func TestSeatbeltProfileDoesNotWidenLinkOrMissingRoot(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("cannot create a symbolic link: %v", err)
	}
	for _, root := range []string{
		link,
		link + string(filepath.Separator),
		link + string(filepath.Separator) + ".",
		target + string(filepath.Separator) + "..",
		"/tmp/..",
		filepath.Join(base, "missing", "root"),
	} {
		profile := seatbeltProfile([]string{root}, nil)
		if got := strings.Count(profile, "(allow file-write*"); got != 1 {
			t.Errorf("root %q produced %d writable root rules, want 1\n%s", root, got, profile)
		}
		if strings.HasPrefix(root, link) && strings.Contains(profile, seatbeltString(target)) {
			t.Errorf("a link root %q allowed its target %q:\n%s", root, target, profile)
		}
		if strings.Contains(profile, `(subpath "/")`) {
			t.Errorf("root %q allowed volume root:\n%s", root, profile)
		}
	}
}

func TestSeatbeltProfileAllowsScopedPTY(t *testing.T) {
	profile := seatbeltProfile([]string{"/tmp/allowed"}, nil)
	for _, want := range []string{
		`(allow file-write-data (literal "/dev/null" "/dev/tty" "/dev/ptmx"))`,
		`(allow file-write-data (require-all (regex #"^/dev/ttys[0-9]+$") (extension "com.apple.sandbox.pty")))`,
	} {
		if !strings.Contains(profile, want) {
			t.Errorf("profile missing %s:\n%s", want, profile)
		}
	}
	for _, forbidden := range []string{
		`(allow file-write-data (regex #"^/dev/ttys[0-9]+$"))`,
		`(subpath "/dev")`,
		`mds/mds.lock`,
	} {
		if strings.Contains(profile, forbidden) {
			t.Errorf("profile contains overly broad rule %s:\n%s", forbidden, profile)
		}
	}
	if got := balancedParens(profile); got != 0 {
		t.Errorf("profile parentheses are unbalanced: %d\n%s", got, profile)
	}
	if got := strings.Count(profile, "(allow file-write*"); got != 1 {
		t.Errorf("profile has %d writable root rules, want 1\n%s", got, profile)
	}
}

func TestSeatbeltProfileWriteDataFiles(t *testing.T) {
	mdsLock := "/private/var/folders/ab/cd/C/mds/mds.lock"
	tricky := `/private/var/folders/ab/a"b\c)d;e 中文/mds/mds.lock`
	profile := seatbeltProfile([]string{"/tmp/allowed"}, []string{mdsLock, mdsLock, tricky, ""})

	for _, file := range []string{mdsLock, tricky} {
		want := "(allow file-write-data (literal " + seatbeltString(file) + "))"
		if got := strings.Count(profile, want); got != 1 {
			t.Errorf("profile has %d occurrences of %s, want 1\n%s", got, want, profile)
		}
	}
	for _, forbidden := range []string{
		`(subpath "/private/var/folders/ab/cd/C/mds")`,
		`(subpath "/private/var/folders/ab/cd/C")`,
		`(subpath "/private/var/folders/ab/cd/C/mds/mds.lock")`,
		`(allow file-write* (literal`,
		`file-write-create`,
		`file-write-unlink`,
	} {
		if strings.Contains(profile, forbidden) {
			t.Errorf("profile contains forbidden broad rule %s:\n%s", forbidden, profile)
		}
	}
	if got := strings.Count(profile, "(allow file-write*"); got != 1 {
		t.Errorf("profile has %d file-write* rules, want 1\n%s", got, profile)
	}
	if got := balancedParens(profile); got != 0 {
		t.Errorf("profile parentheses are unbalanced: %d\n%s", got, profile)
	}
}

func TestPrefixDoesNotIncludeMDSLock(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("requires darwin or linux")
	}
	allowed, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	prefix, err := Prefix("/bin/true", []string{allowed})
	if err != nil {
		t.Fatalf("Prefix: %v", err)
	}
	joined := strings.Join(prefix, " ")
	if strings.Contains(joined, "mds.lock") {
		t.Fatalf("generic Prefix unexpectedly referenced mds.lock: %v", prefix)
	}
	if runtime.GOOS == "darwin" {
		profile := prefix[2]
		if got := strings.Count(profile, "(allow file-write-data (literal "); got != 1 {
			t.Fatalf("generic Prefix emitted %d literal file-write-data rules, want 1 (devices only):\n%s", got, profile)
		}
	}
}

func TestPrefixWithDarwinWriteDataFilesValidation(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("requires darwin or linux")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	allowed := filepath.Join(base, "allowed")
	mdsDir := filepath.Join(base, "cache", "mds")
	workspace := filepath.Join(base, "workspace")
	for _, dir := range []string{allowed, mdsDir, workspace} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	lockFile := filepath.Join(mdsDir, "mds.lock")
	if err := os.WriteFile(lockFile, []byte("lock"), 0o600); err != nil {
		t.Fatal(err)
	}
	secretFile := filepath.Join(workspace, "secret.txt")
	if err := os.WriteFile(secretFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	symlinkFile := filepath.Join(mdsDir, "symlink.lock")
	if err := os.Symlink(secretFile, symlinkFile); err != nil {
		t.Fatal(err)
	}
	danglingLink := filepath.Join(mdsDir, "dangling.lock")
	if err := os.Symlink(filepath.Join(workspace, "missing.txt"), danglingLink); err != nil {
		t.Fatal(err)
	}
	hardlinkFile := filepath.Join(mdsDir, "hardlink.lock")
	if err := os.Link(secretFile, hardlinkFile); err != nil {
		t.Fatal(err)
	}
	linkedCache := filepath.Join(base, "linked-cache")
	if err := os.Symlink(filepath.Join(base, "cache"), linkedCache); err != nil {
		t.Fatal(err)
	}

	prefix, err := PrefixWithDarwinWriteDataFiles("/bin/true", []string{allowed}, []string{lockFile})
	if err != nil {
		t.Fatalf("PrefixWithDarwinWriteDataFiles(valid): %v", err)
	}
	switch runtime.GOOS {
	case "darwin":
		want := "(allow file-write-data (literal " + seatbeltString(lockFile) + "))"
		if !strings.Contains(prefix[2], want) {
			t.Fatalf("darwin profile missing %s:\n%s", want, prefix[2])
		}
		if strings.Contains(prefix[2], "(subpath "+seatbeltString(mdsDir)+")") {
			t.Fatalf("darwin profile widened parent dir %s:\n%s", mdsDir, prefix[2])
		}
	case "linux":
		var roots []string
		if err := json.Unmarshal([]byte(prefix[2]), &roots); err != nil {
			t.Fatalf("unmarshal linux roots: %v", err)
		}
		if !slices.Equal(roots, []string{allowed}) {
			t.Fatalf("linux roots = %v, want [%s] (writeDataFiles must not widen Linux sandbox)", roots, allowed)
		}
	}

	invalid := []struct {
		name string
		path string
	}{
		{"empty", ""},
		{"relative", "mds/mds.lock"},
		{"volume-root", "/"},
		{"missing", filepath.Join(mdsDir, "missing.lock")},
		{"directory", mdsDir},
		{"trailing-slash", lockFile + "/"},
		{"dot-segment", mdsDir + "/./mds.lock"},
		{"dotdot-segment", mdsDir + "/../mds/mds.lock"},
		{"nul", lockFile + "\x00"},
		{"lf", lockFile + "\n"},
		{"cr", lockFile + "\r"},
		{"tab", lockFile + "\t"},
		{"esc", lockFile + "\x1b"},
		{"del", lockFile + "\x7f"},
		{"invalid-utf8", lockFile + "\xff"},
		{"symlink-file", symlinkFile},
		{"dangling-symlink", danglingLink},
		{"ancestor-symlink", filepath.Join(linkedCache, "mds", "mds.lock")},
		{"hardlink-file", hardlinkFile},
	}
	for _, tc := range invalid {
		if got, err := PrefixWithDarwinWriteDataFiles("/bin/true", []string{allowed}, []string{tc.path}); err == nil {
			t.Errorf("%s: PrefixWithDarwinWriteDataFiles(%q) unexpectedly succeeded: %v", tc.name, tc.path, got)
		}
	}
}
