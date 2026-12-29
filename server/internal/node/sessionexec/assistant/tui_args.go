// TUI start-flag filtering, mode/effort append and pane shell quoting. These
// are pure argv/string rules shared by the node's TUI bridge and its tests.
//
//persona:layer application
package assistant

import "strings"

// PrintOnlyFlags are the flags of a print-mode start that an interactive one
// goes without (with their value arity).
var PrintOnlyFlags = map[string]int{
	"-p": 0, "--print": 0, "--verbose": 0, "--include-partial-messages": 0, "--prompt-suggestions": 0,
	"--input-format": 1, "--output-format": 1,
}

// WithStartModes appends the permission mode and effort a start runs with,
// unless already present or at the default/auto value.
func WithStartModes(args []string, mode, effort string) []string {
	var add []string
	if mode != "" && mode != "default" && !containsFlagBeforeSep(args, "--permission-mode") {
		add = append(add, "--permission-mode", mode)
	}
	if effort != "" && effort != "auto" && !containsFlagBeforeSep(args, "--effort") {
		add = append(add, "--effort", effort)
	}
	if len(add) == 0 {
		return slicesClone(args)
	}
	sep := -1
	for i, a := range args {
		if a == "--" {
			sep = i
			break
		}
	}
	if sep < 0 {
		out := make([]string, 0, len(args)+len(add))
		out = append(out, args...)
		return append(out, add...)
	}
	out := make([]string, 0, len(args)+len(add))
	out = append(out, args[:sep]...)
	out = append(out, add...)
	return append(out, args[sep:]...)
}

// TUIArgs strips print-only flags (and their values) from a print-mode start's
// flags to form an interactive start's flags.
func TUIArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			return append(out, args[i:]...)
		}
		name, _, hasInline := strings.Cut(args[i], "=")
		if n, ok := PrintOnlyFlags[name]; ok {
			if !hasInline {
				i += n
			}
			continue
		}
		out = append(out, args[i])
	}
	return out
}

// ShellQuoteSingle quotes one argument for a POSIX sh single-quoted word.
func ShellQuoteSingle(a string) string {
	return "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
}

// TUIScript builds the pane's shell script: forget tmux environment, set or
// unset PWD to the path the print-mode process gets, then exec the quoted
// command. It is node-free so the quoting contract is tested on every host.
func TUIScript(argv []string, pwd string, hasPWD bool) string {
	var sb strings.Builder
	sb.WriteString("unset TMUX TMUX_PANE TERM_PROGRAM TERM_PROGRAM_VERSION\n")
	if hasPWD {
		sb.WriteString("export PWD=" + ShellQuoteSingle(pwd) + "\n")
	} else {
		sb.WriteString("unset PWD\n")
	}
	sb.WriteString("exec")
	for _, a := range argv {
		sb.WriteString(" " + ShellQuoteSingle(a))
	}
	sb.WriteString("\n")
	return sb.String()
}

func slicesClone(in []string) []string { return append([]string(nil), in...) }

func containsFlagBeforeSep(args []string, want string) bool {
	prefix := want + "="
	for _, a := range args {
		if a == "--" {
			return false
		}
		if a == want || strings.HasPrefix(a, prefix) {
			return true
		}
	}
	return false
}
