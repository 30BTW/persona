package shellcmd

import (
	"path/filepath"
	"testing"
)

// Shell path words read the same on every host (#32708): Windows' filepath took /dev/null for \dev\null and joined a
// path from / to the working directory.
func TestShellPathWordsArePOSIXOnEveryHost(t *testing.T) {
	for word, want := range map[string]bool{
		"/dev/null": true, "/dev//null": true, "/dev/./null": true, "/dev/../dev/null": true,
		"": false, "/dev/null2": false, "/devnull": false, "dev/null": false, `\dev\null`: false, "/dev/stderr": false,
	} {
		if got := IsDevNull(word); got != want {
			t.Errorf("IsDevNull(%q) = %v, want %v", word, got, want)
		}
	}
	for word, want := range map[string]string{"/dev//null": "/dev/null", "/tmp/../etc/passwd": "/etc/passwd", "/tmp/x/": "/tmp/x"} {
		if got := CleanPath(word); got != want {
			t.Errorf("CleanPath(%q) = %q, want %q", word, got, want)
		}
	}

	const host = "<the host's reading>"
	for word, want := range map[string]string{"/etc/profile": "/etc/profile", "/dev/stderr": "/dev/stderr", "/work//out.log": "/work/out.log"} {
		if filepath.IsAbs(word) {
			want = host // Linux and macOS read a path from / themselves
		}
		if got := ShellPath(word, host); got != want {
			t.Errorf("ShellPath(%q) = %q, want %q", word, got, want)
		}
	}
	for _, word := range []string{"out.log", "../x", "~/x", filepath.Join(t.TempDir(), "a")} {
		if got := ShellPath(word, host); got != host {
			t.Errorf("ShellPath(%q) = %q, want the host's reading", word, got)
		}
	}
}
