package shellcmd

import (
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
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

// LiteralPath resolves a literal CLAUDE_CONFIG_DIR/CODEX_HOME value from a shell alias or wrapper: a leading
// $HOME/${HOME} is expanded like shellPath, and the value is left as written when it still depends on shell
// expansion (another variable, a command substitution or a backtick).
func LiteralPath(v, home string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	rest := v
	for _, h := range []string{"${HOME}", "$HOME"} {
		if v == h || strings.HasPrefix(v, h+"/") {
			rest = v[len(h):]
			break
		}
	}
	if strings.ContainsAny(rest, "$`") {
		return ""
	}
	p := shellHomePath(v, home)
	if p == "" {
		return ""
	}
	return filepath.Clean(p)
}

func shellHomePath(p, home string) string {
	for _, h := range []string{"${HOME}", "$HOME"} {
		if p == h || strings.HasPrefix(p, h+"/") {
			p = "~" + p[len(h):]
			break
		}
	}
	return proto.ExpandHome(p, home)
}

// IsScriptArgs reports whether a word is the script's own argument vector ("$@", "${@}", "$*" or "${*}").
func IsScriptArgs(word string) bool {
	switch word {
	case "$@", "${@}", "$*", "${*}":
		return true
	}
	return false
}

// HostMisreads reports whether the host's filepath cannot say where a path word points: the word is rooted (it starts
// at / or \, or names a drive) without being absolute to the host. That happens only on Windows, where Git Bash opens
// /proc and / from Git's own root and /c/Users from drive C:, while filepath.Join would put all three under the
// working directory, and Windows reads \x and C:x from the current drive's root and C:'s current directory. A check
// that places path words with filepath refuses such a word rather than join it (#32961). Off Windows a word rooted at
// / is absolute, so this is always false.
func HostMisreads(word string) bool {
	return !filepath.IsAbs(word) && (filepath.VolumeName(word) != "" || word != "" && os.IsPathSeparator(word[0]))
}
