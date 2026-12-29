package ossandbox

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestPrefixAndRunRejectRootEscapePaths(t *testing.T) {
	dir := t.TempDir()
	symlinkToRoot := filepath.Join(dir, "to-root")
	if err := os.Symlink(string(filepath.Separator), symlinkToRoot); err != nil {
		t.Fatal(err)
	}

	badRoots := []string{
		"",
		"/",
		"//",
		"///",
		"/.",
		"/..",
		"/tmp/..",
		"/tmp/.",
		"/a/b/../..",
		"/a/../b",
		"relative/path",
		"/tmp/foo\x00bar",
		"/tmp/foo\nbar",
		"/tmp/foo\rbar",
		symlinkToRoot,
	}

	for _, root := range badRoots {
		if got, err := Prefix("/usr/local/bin/personad", []string{root}); err == nil {
			t.Errorf("Prefix accepted unsafe root %q: %v", root, got)
		}
		rawRoots, err := json.Marshal([]string{root})
		if err != nil {
			t.Fatal(err)
		}
		// Run must fail closed during root validation before attempting executable lookup or exec.
		if err := Run([]string{string(rawRoots), "--", "/nonexistent-ossandbox-validation-probe"}); err == nil {
			t.Errorf("Run accepted unsafe root %q", root)
		} else if !strings.Contains(strings.ToLower(err.Error()), "invalid assistant write sandbox") {
			t.Errorf("Run(%q) failed for non-validation reason %v; want root validation error", root, err)
		}
	}
}

func TestSeatbeltProfileNeverEmitsFilesystemRootRule(t *testing.T) {
	dir := t.TempDir()
	profile := seatbeltProfile([]string{dir}, nil)
	if strings.Contains(profile, `(subpath "/")`) || strings.Contains(profile, `(subpath "//")`) {
		t.Fatalf("seatbeltProfile emitted root subpath allowance:\n%s", profile)
	}
}

func TestPrefixRootValidationProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		segments := rapid.SliceOfN(
			rapid.SampledFrom([]string{"tmp", "work", "sub", "..", ".", ""}),
			1, 6,
		).Draw(rt, "segments")
		raw := "/" + strings.Join(segments, "/")
		hasDot := false
		for _, seg := range segments {
			if seg == "." || seg == ".." {
				hasDot = true
				break
			}
		}
		cleaned := filepath.Clean(raw)
		isVolRoot := cleaned == filepath.VolumeName(cleaned)+string(filepath.Separator)

		got, err := Prefix("/usr/local/bin/personad", []string{raw})
		if hasDot || isVolRoot {
			if err == nil {
				rt.Fatalf("Prefix accepted unsafe root %q -> %v", raw, got)
			}
			return
		}
		if err != nil {
			rt.Fatalf("Prefix rejected safe root %q: %v", raw, err)
		}
		if len(got) == 0 {
			rt.Fatalf("Prefix(%q) returned empty argv", raw)
		}
	})
}
