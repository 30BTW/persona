package codextakeover

import (
	"path/filepath"
	"strings"
)

func isEnvAssignment(w string) bool {
	eq := strings.IndexByte(w, '=')
	if eq <= 0 {
		return false
	}
	for i := 0; i < eq; i++ {
		c := w[i]
		isLetter := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && !isDigit {
			return false
		}
	}
	return true
}

// HomeArgv prepends CODEX_HOME=srcHome to argv when the source home differs
// from the default home and argv does not already carry a CODEX_HOME assignment
// before the first non-assignment word.
func HomeArgv(argv []string, srcHome, defaultHome string) []string {
	if srcHome == "" || (defaultHome != "" && filepath.Clean(srcHome) == filepath.Clean(defaultHome)) {
		return argv
	}
	if HasLeadingEnvArg(argv, "CODEX_HOME") {
		return argv
	}
	return append([]string{"CODEX_HOME=" + srcHome}, argv...)
}

// HasLeadingEnvArg reports whether argv already begins (among leading
// VAR=value words) with the given environment assignment. Any non-assignment
// word (command path, flag, etc.) ends the leading environment block.
func HasLeadingEnvArg(argv []string, name string) bool {
	if name == "" {
		return false
	}
	prefix := name + "="
	for _, w := range argv {
		if !isEnvAssignment(w) {
			return false
		}
		if strings.HasPrefix(w, prefix) {
			return true
		}
	}
	return false
}
