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
	var env []string
	if cmd == "env" {
		i := 0
		for i < len(args) && (strings.HasPrefix(args[i], "-") || strings.Contains(args[i], "=")) {
			i++
		}
		if i == len(args) {
			return false, false
		}
		env, cmd, args = args[:i], dispatchExecName(args[i], lookPath), args[i+1:]
	}
	if cmd == "" {
		return false, false
	}
	for _, rule := range rules {
		prefix := rule.Prefix
		if len(prefix) == 0 || cmd != prefix[0] {
			continue
		}
		rest, matched, safe := readonlyPrefixRest(rule, args)
		if !matched {
			continue
		}
		if !safe || !readonlyAssignmentsAllowed(env, rule.AllowedEnv) {
			return true, false
		}
		for i, arg := range args {
			// The shell parser permits some globs for built-in readers that
			// check each expanded path. A custom CLI has no such proof.
			if strings.ContainsRune(arg, '*') || readonlycmd.HasProtectedPathArgument(arg) || dispatchReadonlyWriteFlag(arg, args[i+1:]) {
				return true, false
			}
		}
		if !hasRequiredReadonlyFlags(rest, rule.RequiredFlags) {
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

// Consume only this rule's options. Keep the original argv for the write and
// filesystem checks and count mandatory flags only after the fixed prefix.
func readonlyPrefixRest(rule proto.ReadOnlyCLIRule, args []string) (rest []string, matched, safe bool) {
	fixed := rule.Prefix[1:]
	safe = true
	if len(rule.AllowedLeadingFlags)+len(rule.AllowedLeadingValueFlags)+len(rule.AllowedEnv) > 0 {
		if rule.Validate() != nil {
			return nil, true, false
		}
	}
	for len(args) >= len(fixed) {
		if slices.Equal(args[:len(fixed)], fixed) {
			return args[len(fixed):], true, safe
		}
		flag, value, inline := strings.Cut(args[0], "=")
		args = args[1:]
		// A leading option must never override a mandatory trailing safeguard.
		for _, required := range rule.RequiredFlags {
			if flag == negatedLongFlag(required) || flag == required && (inline || slices.Contains(rule.AllowedLeadingValueFlags, flag)) {
				safe = false
			}
		}
		if !inline && slices.Contains(rule.AllowedLeadingFlags, flag) {
			continue
		}
		if !slices.Contains(rule.AllowedLeadingValueFlags, flag) || !inline && len(args) == 0 {
			return nil, false, false
		}
		if !inline {
			value, args = args[0], args[1:]
		}
		safe = safe && safeReadonlySelector(value)
	}
	return nil, false, false
}

func safeReadonlySelector(value string) bool {
	return readonlycmd.SafeEnvLiteral(value) && strings.TrimSpace(value) == value && !strings.HasPrefix(value, "-") &&
		!strings.ContainsAny(value, "*?[]{}~\\$`|;&<>") && !readonlycmd.HasProtectedPathArgument(value)
}

func readonlyAssignmentsAllowed(env, allowed []string) bool {
	for _, arg := range env {
		name, value, ok := strings.Cut(arg, "=")
		if !ok || strings.HasPrefix(name, "-") {
			return false
		}
		if readonlycmd.ReadonlyEnvName(name) {
			if strings.ContainsAny(value, "*\x00\r\n") || readonlycmd.HasProtectedPathArgument(value) {
				return false
			}
		} else if !slices.Contains(allowed, name) || !safeReadonlySelector(value) {
			return false
		}
	}
	return true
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
	return proto.ReadOnlyCLIWriteFlag(flag)
}

func dispatchReadonlyOutputFormat(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "json", "yaml", "table", "wide", "text":
		return true
	default:
		return false
	}
}
