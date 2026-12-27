package secgate

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/readonlycmd"
)

// MatchDispatchReadonlyPrefix checks a parsed invocation against validated
// prefixes. A matching denial prevents fallback to another read classifier.
func MatchDispatchReadonlyPrefix(prefixes [][]string, cmd string, args []string) (matched, allowed bool) {
	for _, prefix := range prefixes {
		if len(prefix) == 0 || cmd != prefix[0] || len(args) < len(prefix)-1 || !slices.Equal(args[:len(prefix)-1], prefix[1:]) {
			continue
		}
		for i, arg := range args {
			// The shell parser permits some globs for built-in readers that
			// check each expanded path. A custom CLI has no such proof.
			if strings.ContainsRune(arg, '*') || readonlycmd.HasProtectedPathArgument(arg) || dispatchReadonlyWriteFlag(arg, args[i+1:]) {
				return true, false
			}
		}
		return true, true
	}
	return false, false
}

func dispatchReadonlyWriteFlag(arg string, rest []string) bool {
	flag, value, inline := strings.Cut(arg, "=")
	if strings.HasPrefix(flag, "-") && !strings.HasPrefix(flag, "--") {
		short, format, output := strings.Cut(flag[1:], "o")
		if strings.ContainsAny(short, "iO") {
			return true
		}
		if !output {
			return false
		}
		if format != "" {
			return inline || !dispatchReadonlyOutputFormat(format)
		}
		flag = "--output"
	}
	if flag == "--output" {
		if !inline && len(rest) > 0 {
			value = rest[0]
		}
		return !dispatchReadonlyOutputFormat(value)
	}
	for _, blocked := range []string{
		"--in-place", "--inplace", "--write", "--out", "--out-file", "--outfile",
		"--output-file", "--output-path", "--output-dir", "--save", "--overwrite", "--append",
	} {
		// Some CLIs accept unambiguous long-option abbreviations.
		if len(flag) > 2 && strings.HasPrefix(blocked, flag) {
			return true
		}
	}
	return false
}

func dispatchReadonlyOutputFormat(value string) bool {
	switch value {
	case "json", "yaml", "table", "wide", "text":
		return true
	default:
		return false
	}
}
