package codexwrapper

import (
	"strings"

	"github.com/nwverse/persona/server/internal/shellcmd"
)

// codexWrapperValueFlags lists interactive Codex CLI options that take a value.
// Remote app-server flags (--remote, --remote-auth-token-env) and non-interactive
// subcommand-only flags are intentionally excluded so wrappers fail closed.
var codexWrapperValueFlags = map[string]bool{
	"-m": true, "--model": true,
	"-c": true, "--config": true,
	"-p": true, "--profile": true,
	"-s": true, "--sandbox": true,
	"-a": true, "--ask-for-approval": true,
	"-C": true, "--cd": true,
	"-i": true, "--image": true,
	"--enable": true, "--disable": true,
	"--add-dir": true, "--local-provider": true,
}

// codexWrapperBoolFlags is the closed allowlist of interactive Codex CLI boolean switches.
// Any unknown long option fails closed rather than being assumed value-less.
var codexWrapperBoolFlags = map[string]bool{
	"--oss":       true,
	"--full-auto": true,
	"--dangerously-bypass-approvals-and-sandbox": true,
	"--yolo":           true,
	"--approve-for-me": true,
	"--search":         true,
	"--no-alt-screen":  true,
	"--no-daemon":      true,
	"--strict-config":  true,
}

// codexAllValueFlags extends codexWrapperValueFlags with additional Codex CLI value flags
// recognized during read-only conflict scanning and model extraction on arbitrary argv.
var codexAllValueFlags = map[string]bool{
	"-m": true, "--model": true,
	"-c": true, "--config": true,
	"-p": true, "--profile": true,
	"-s": true, "--sandbox": true,
	"-a": true, "--ask-for-approval": true,
	"-C": true, "--cd": true,
	"-i": true, "--image": true,
	"--enable": true, "--disable": true,
	"--add-dir": true, "--local-provider": true,
	"--remote": true, "--remote-auth-token-env": true,
	"--output-schema": true, "--color": true,
	"-o": true, "--output-last-message": true,
}

func isWrapperScriptArgs(a string) bool {
	return a == "$@" || a == "${@}" || a == "$*" || a == "${*}"
}

func containsWrapperScriptArgs(a string) bool {
	return strings.Contains(a, "$@") || strings.Contains(a, "${@}") || strings.Contains(a, "$*") || strings.Contains(a, "${*}")
}

func isStrictCodexForwardArg(a string) bool {
	return a == "$@" || a == "${@}"
}

// IsCodexRemoteFlag reports whether arg is a Codex remote app-server option
// (--remote, --remote=..., --remote-auth-token-env, --remote-auth-token-env=...).
func IsCodexRemoteFlag(arg string) bool {
	return arg == "--remote" || strings.HasPrefix(arg, "--remote=") ||
		arg == "--remote-auth-token-env" || strings.HasPrefix(arg, "--remote-auth-token-env=")
}

// parseCodexFlagAt parses the flag at argv[i], unifying long flags (--flag=val, --flag val)
// and short flags with attached or separate values (-cKEY=V, -c=KEY=V, -c KEY=V).
// Script-argument placeholders ("$@", "${@}", "$*", "${*}") are never consumed as option values.
func parseCodexFlagAt(argv []string, i int, valueFlags map[string]bool) (flag, val string, hasVal bool, next int) {
	arg := argv[i]
	if strings.HasPrefix(arg, "--") {
		flag, val, hasVal = strings.Cut(arg, "=")
		if !hasVal && valueFlags[flag] && i+1 < len(argv) && !isWrapperScriptArgs(argv[i+1]) {
			return flag, argv[i+1], true, i + 1
		}
		return flag, val, hasVal, i
	}
	if len(arg) >= 2 && arg[0] == '-' {
		flag = arg[:2]
		if len(arg) > 2 {
			return flag, strings.TrimPrefix(arg[2:], "="), true, i
		}
		if valueFlags[flag] && i+1 < len(argv) && !isWrapperScriptArgs(argv[i+1]) {
			return flag, argv[i+1], true, i + 1
		}
		return flag, "", false, i
	}
	return arg, "", false, i
}

// FixedCodexWrapperArgs reports whether args on a codex invocation inside a PATH wrapper script
// forward the script's arguments exactly once at the end (after all fixed interactive options)
// using only allowlisted interactive Codex flags. Subcommands, positional prompts, remote flags,
// unknown long/short flags, duplicate forwarding, and flags after "$@" are rejected fail-closed.
func FixedCodexWrapperArgs(args []string) bool {
	if len(args) == 0 || !isStrictCodexForwardArg(args[len(args)-1]) {
		return false
	}
	fixed := args[:len(args)-1]
	for i := 0; i < len(fixed); i++ {
		arg := fixed[i]
		if isWrapperScriptArgs(arg) {
			return false
		}
		if arg == "--" || arg == "-" || !strings.HasPrefix(arg, "-") {
			return false
		}
		if strings.HasPrefix(arg, "--") {
			flag, val, inline := strings.Cut(arg, "=")
			if inline {
				if !codexWrapperValueFlags[flag] || val == "" || isWrapperScriptArgs(val) {
					return false
				}
				continue
			}
			if codexWrapperValueFlags[flag] {
				i++
				if i == len(fixed) || fixed[i] == "" || isWrapperScriptArgs(fixed[i]) {
					return false
				}
				continue
			}
			if codexWrapperBoolFlags[flag] {
				continue
			}
			return false
		}
		// Short option: -f VALUE, -fVALUE, or -f=VALUE for allowlisted value flags only.
		short := arg[:2]
		if !codexWrapperValueFlags[short] {
			return false
		}
		if len(arg) > 2 {
			val := strings.TrimPrefix(arg[2:], "=")
			if val == "" || isWrapperScriptArgs(val) {
				return false
			}
			continue
		}
		i++
		if i == len(fixed) || fixed[i] == "" || isWrapperScriptArgs(fixed[i]) {
			return false
		}
	}
	return true
}

// CodexWrapperModel extracts a literal model pinned by Codex wrapper arguments
// (-m, --model, --model=, -c model=..., -cmodel=..., --config model=...). Dynamic shell
// expansions containing $ or ` are never guessed.
func CodexWrapperModel(args []string) string {
	model := ""
	set := func(v string) {
		v = strings.Trim(v, `"'`)
		if v == "" || strings.ContainsAny(v, "$`") {
			model = ""
			return
		}
		model = v
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if isWrapperScriptArgs(a) || !strings.HasPrefix(a, "-") || a == "-" {
			continue
		}
		flag, val, hasVal, next := parseCodexFlagAt(args, i, codexAllValueFlags)
		i = next
		if !hasVal {
			continue
		}
		switch flag {
		case "-m", "--model":
			set(val)
		case "-c", "--config":
			if k, v, ok := strings.Cut(val, "="); ok && strings.Trim(strings.TrimSpace(k), `"'`) == "model" {
				set(strings.TrimSpace(v))
			}
		}
	}
	return model
}

// IsSafeWrapperSetCommand reports whether cmd is a read-only shell `set` option statement
// (such as `set -e`, `set -u`, `set -eu`, `set -euo pipefail`, `set -o pipefail`) that cannot
// mutate exported variables or positional parameters.
func IsSafeWrapperSetCommand(cmd []string) bool {
	if len(cmd) < 2 || cmd[0] != "set" {
		return false
	}
	for i := 1; i < len(cmd); i++ {
		arg := cmd[i]
		if !strings.HasPrefix(arg, "-") || len(arg) < 2 || arg == "--" {
			return false
		}
		flags := arg[1:]
		for j := 0; j < len(flags); j++ {
			switch flags[j] {
			case 'e', 'u':
			case 'o':
				if j != len(flags)-1 || i+1 >= len(cmd) {
					return false
				}
				i++
				switch cmd[i] {
				case "pipefail", "errexit", "nounset":
				default:
					return false
				}
			default:
				return false
			}
		}
	}
	return true
}

// WrapperSegmentMatchesCall reports whether an AST call expression's raw source matches
// a split line segment, tolerating an inline shell comment after the call.
func WrapperSegmentMatchesCall(raw, segment string) bool {
	if raw == segment {
		return true
	}
	rest, ok := strings.CutPrefix(segment, raw)
	if !ok {
		return false
	}
	if len(rest) == 0 || (rest[0] != ' ' && rest[0] != '\t') {
		return false
	}
	return strings.HasPrefix(strings.TrimLeft(rest, " \t"), "#")
}

// CodexReadonlyConflict reports whether Codex launcher argv carries explicit permission,
// sandbox, approval, or end-of-options flags that conflict with Persona's read-only flags,
// including attached short flags such as -csandbox_mode=workspace-write before or after "$@".
func CodexReadonlyConflict(argv []string) bool {
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		if isWrapperScriptArgs(arg) {
			continue
		}
		if arg == "--" {
			return true // Subsequent injected options would be interpreted as prompt text, not permission flags.
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			continue
		}
		flag, val, hasVal, next := parseCodexFlagAt(argv, i, codexAllValueFlags)
		i = next
		switch flag {
		case "--full-auto", "--dangerously-bypass-approvals-and-sandbox", "--yolo", "--approve-for-me":
			return true // These presets grant writes or bypass the sandbox, conflicting with read-only execution.
		case "--sandbox", "--ask-for-approval", "-s", "-a":
			return true // Do not guess precedence or replace a launcher's explicit permission choice.
		case "-c", "--config":
			if !hasVal || strings.TrimSpace(val) == "" || isWrapperScriptArgs(val) || containsWrapperScriptArgs(val) {
				return true // Fail closed: a dangling or placeholder-fed -c/--config would consume or override Persona's read-only flags.
			}
			key, _, hasEq := strings.Cut(val, "=")
			key = strings.Trim(strings.TrimSpace(key), `"'`)
			if !hasEq || key == "" || strings.ContainsAny(key, "$`") ||
				key == "sandbox_mode" || key == "default_permissions" || key == "approval_policy" || strings.HasPrefix(key, "permissions.") {
				return true // Do not replace a launcher's explicit or dynamic -c permission or sandbox override.
			}
		default:
			if codexAllValueFlags[flag] && !hasVal {
				return true // Fail closed: a dangling value flag before "$@" or at the end would consume Persona's first injected read-only flag.
			}
		}
	}
	return false
}

// Separators returns the shell separators joining each segment of line to the next.
func Separators(line string, segs []shellcmd.Segment) []string {
	out := make([]string, max(0, len(segs)-1))
	at, ends := 0, make([]int, len(segs))
	starts := make([]int, len(segs))
	for i, s := range segs {
		j := strings.Index(line[at:], s.Text)
		if j < 0 {
			return out
		}
		starts[i], ends[i] = at+j, at+j+len(s.Text)
		at = ends[i]
	}
	for i := range out {
		sep := strings.TrimSpace(line[ends[i]:starts[i+1]])
		if sep == "|&" {
			sep = "|"
		}
		out[i] = sep
	}
	return out
}

// LogicalLines joins non-comment lines ending in an odd number of backslashes.
func LogicalLines(text string) []string {
	var out []string
	var cur strings.Builder
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSuffix(line, "\r")
		trailing := len(line) - len(strings.TrimRight(line, `\`))
		if trailing%2 == 1 && (cur.Len() > 0 || !strings.HasPrefix(strings.TrimSpace(line), "#")) {
			cur.WriteString(line[:len(line)-1])
			continue
		}
		cur.WriteString(line)
		out = append(out, cur.String())
		cur.Reset()
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}
