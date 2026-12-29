package shellcmd

import (
	"path/filepath"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// NormalizeWrapperEnv normalizes an env executable path in a wrapper command prefix.
func NormalizeWrapperEnv(cmd []string, isAssign func(string) bool) []string {
	words := slices.Clone(cmd)
	for i, w := range words {
		if isAssign(w) || w == "exec" || w == "command" || w == "noglob" || w == "nocorrect" || i > 0 && strings.HasPrefix(w, "-") {
			continue
		}
		if filepath.Base(w) != "env" {
			break
		}
		words[i] = "env"
	}
	return words
}

// WrapperEnvOptions reports whether a wrapper command prefix uses env flags not reconstructed statically.
func WrapperEnvOptions(prefix []string) bool {
	i := slices.Index(prefix, "env")
	return i >= 0 && slices.ContainsFunc(prefix[i+1:], func(word string) bool { return strings.HasPrefix(word, "-") && word != "--" })
}

// LauncherQuotedParam returns the parameter name a quoted "$@" / "$*" word forwards, or "" for any other word.
func LauncherQuotedParam(word *syntax.Word) string {
	if len(word.Parts) == 1 {
		if quoted, ok := word.Parts[0].(*syntax.DblQuoted); ok && !quoted.Dollar && len(quoted.Parts) == 1 {
			if p, ok := quoted.Parts[0].(*syntax.ParamExp); ok && LauncherParam(p) {
				return p.Param.Value
			}
		}
	}
	return ""
}

func LauncherParam(p *syntax.ParamExp) bool {
	return !p.Excl && !p.Length && !p.Width && p.Index == nil && p.Slice == nil && p.Repl == nil && p.Names == 0 && p.Exp == nil
}
