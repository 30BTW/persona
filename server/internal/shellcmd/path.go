package shellcmd

import (
	"path"
	"path/filepath"
	"strings"
)

// A path in a shell line is a POSIX path on every host: on Windows the line runs in Git Bash, where /dev/null is the
// NUL device and a path from / starts at Git's own root. Go's filepath reads it as the host's path instead: there
// filepath.Clean("/dev/null") is \dev\null on the current drive, and filepath.IsAbs("/etc/profile") is false, so
// filepath.Join puts it under the working directory (#32708). PowerShell lines are not read here.

// CleanPath cleans a path word as the shell reads it: path.Clean, on every host.
func CleanPath(word string) string {
	return path.Clean(word)
}

// IsDevNull reports whether a path word names the shell's /dev/null.
func IsDevNull(word string) bool {
	return path.Clean(word) == "/dev/null"
}

// ShellPath is the path a word names, for checks that compare it with path rules: hostPath, the caller's reading of
// the word on this host, unless the word starts at / and the host's filepath does not read it as absolute (Windows).
// Then it is the POSIX path the shell opens, so a write to /etc/profile is not taken for one under the working
// directory.
func ShellPath(word, hostPath string) string {
	if strings.HasPrefix(word, "/") && !filepath.IsAbs(word) {
		return path.Clean(word)
	}
	return hostPath
}
