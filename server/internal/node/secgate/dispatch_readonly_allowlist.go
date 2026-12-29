package secgate

import (
	"path"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/readonlycmd"
	"github.com/nwverse/persona/server/internal/shellread"
)

// DefaultDispatchReadOnlyRules returns built-in verified read-only CLI rules for dispatch hooks.
func DefaultDispatchReadOnlyRules() []proto.ReadOnlyCLIRule {
	return []proto.ReadOnlyCLIRule{
		{Prefix: []string{"yct-developer", "review"}},
		{Prefix: []string{"post"}, RequiredFlags: []string{"--skip-exec", "--no-state"}},
	}
}

// MatchDispatchReadonlyPolicy checks operator prefixes, structured rules and built-in defaults.
// A matched denial prevents fallback to another read classifier.
func MatchDispatchReadonlyPolicy(policy proto.CommandGatePolicy, cmd string, args []string, lookPath func(string) (string, error)) (matched, allowed bool) {
	rules := make([]proto.ReadOnlyCLIRule, 0, len(policy.ReadOnlyCLIPrefixes)+len(policy.ReadOnlyCLIRules)+2)
	for _, prefix := range policy.ReadOnlyCLIPrefixes {
		rules = append(rules, proto.ReadOnlyCLIRule{Prefix: prefix})
	}
	rules = append(rules, policy.ReadOnlyCLIRules...)
	rules = append(rules, DefaultDispatchReadOnlyRules()...)
	return MatchDispatchReadonlyRules(rules, cmd, args, lookPath)
}

// MatchDispatchReadonlyRules verifies the executable of both the optional env wrapper and the command it runs.
func MatchDispatchReadonlyRules(rules []proto.ReadOnlyCLIRule, cmd string, args []string, lookPath func(string) (string, error)) (matched, allowed bool) {
	cmd = dispatchExecName(cmd, lookPath)
	var unsafeEnv bool
	if cmd == "env" {
		cmd, args, unsafeEnv = unwrapReadonlyEnvPrefix(args)
		cmd = dispatchExecName(cmd, lookPath)
	}
	if cmd == "" {
		return false, false
	}
	for _, rule := range rules {
		prefix := rule.Prefix
		if len(prefix) == 0 || cmd != prefix[0] || len(args) < len(prefix)-1 || !slices.Equal(args[:len(prefix)-1], prefix[1:]) {
			continue
		}
		if unsafeEnv {
			return true, false
		}
		for i, arg := range args {
			// The shell parser permits some globs for built-in readers that
			// check each expanded path. A custom CLI has no such proof.
			if strings.ContainsRune(arg, '*') || readonlycmd.HasProtectedPathArgument(arg) || dispatchReadonlyWriteFlag(arg, args[i+1:]) {
				return true, false
			}
		}
		if !hasRequiredReadonlyFlags(args[len(prefix)-1:], rule.RequiredFlags) {
			return true, false
		}
		return true, true
	}
	return false, false
}

// An absolute command must name the exact PATH entry, including when that entry is a symlink.
func dispatchExecName(cmd string, lookPath func(string) (string, error)) string {
	if !shellread.DispatchCommandWord(cmd) {
		return ""
	}
	if !path.IsAbs(cmd) {
		return cmd
	}
	name := path.Base(cmd)
	if found, err := lookPath(name); err != nil || found != cmd {
		return ""
	}
	return name
}

func readonlyEnvName(name string) bool {
	switch name {
	case "LANG", "TZ", "NO_COLOR", "TERM",
		"LC_ALL", "LC_CTYPE", "LC_COLLATE", "LC_MESSAGES", "LC_NUMERIC", "LC_MONETARY", "LC_TIME",
		"LC_ADDRESS", "LC_IDENTIFICATION", "LC_MEASUREMENT", "LC_NAME", "LC_PAPER", "LC_TELEPHONE":
		return true
	}
	return false
}

// Keep looking for the command after an unsafe option or assignment so a matching rule denies it.
func unwrapReadonlyEnvPrefix(args []string) (cmd string, rest []string, unsafeEnv bool) {
	for i, arg := range args {
		if strings.HasPrefix(arg, "-") {
			unsafeEnv = true
			continue
		}
		k, v, hasEq := strings.Cut(arg, "=")
		if !hasEq {
			return arg, args[i+1:], unsafeEnv
		}
		if !readonlyEnvName(k) || strings.ContainsAny(v, "*\x00\r\n") || readonlycmd.HasProtectedPathArgument(v) {
			unsafeEnv = true
		}
	}
	return "", nil, true
}

func hasRequiredReadonlyFlags(rest, required []string) bool {
	if len(required) == 0 {
		return true
	}
	var flagsBeforeDoubleDash []string
	for _, arg := range rest {
		if arg == "--" {
			break
		}
		flagsBeforeDoubleDash = append(flagsBeforeDoubleDash, arg)
	}
	for _, req := range required {
		neg := negatedLongFlag(req)
		found := false
		for _, arg := range flagsBeforeDoubleDash {
			switch {
			case arg == req || arg == req+"=true" || arg == req+"=1":
				found = true
			case strings.HasPrefix(arg, req+"="):
				// Reject any non-truthy override such as --skip-exec=false, =0, or empty value.
				return false
			case neg != "" && (arg == neg || strings.HasPrefix(arg, neg+"=")):
				// Reject negated or counter-flag forms such as --no-skip-exec or --state for --no-state.
				return false
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func negatedLongFlag(req string) string {
	if rest, ok := strings.CutPrefix(req, "--no-"); ok && rest != "" {
		return "--" + rest
	}
	if rest, ok := strings.CutPrefix(req, "--"); ok && rest != "" {
		return "--no-" + rest
	}
	return ""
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
	if strings.HasPrefix(flag, "--out") || strings.HasSuffix(flag, "-out") {
		return true
	}
	for _, blocked := range []string{
		"--in-place", "--inplace", "--write", "--out", "--out-file", "--outfile",
		"--output-file", "--output-path", "--output-dir", "--save", "--overwrite", "--append",
		"--findings-out", "--topology-out", "--topology-review-out", "--pair-out", "--report-out",
	} {
		// Some CLIs accept unambiguous long-option abbreviations.
		if len(flag) > 2 && strings.HasPrefix(blocked, flag) {
			return true
		}
	}
	return false
}

func dispatchReadonlyOutputFormat(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "json", "yaml", "table", "wide", "text":
		return true
	default:
		return false
	}
}
