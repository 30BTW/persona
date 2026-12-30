// Package shellread proves that a shell command line only reads. Every simple command in its lists and pipelines
// (`|`, `;`, `&&`, `||`, newlines) must be a known inspection command with read-only arguments, and nothing in the line
// may substitute, evaluate, assign, write a file or run in the background. It parses with a full shell grammar
// (mvdan.cc/sh) and fails closed on anything it cannot read. The manager stamps the result on an Agent's permission
// card (proto.Interaction.ReadOnlyCommand) so every client titles the card as an inspection and allows it in one step;
// a command it cannot prove stays on the card's ordinary review path (docs/protocol/protocol.md, "Read-only commands").
//
//persona:layer library
package shellread

import (
	"bytes"
	"encoding/json"
	"os"
	"path"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"mvdan.cc/sh/v3/syntax"
)

// maxCommandBytes bounds what is parsed: a longer line is left for review.
const maxCommandBytes = 16 << 10

// Command reports whether every simple command in line is a read-only inspection. Input redirection, `2>&1` and
// output sent to /dev/null are allowed; globs and `~` are allowed where their expansion cannot become an option.
func Command(line string) bool {
	if strings.TrimSpace(line) == "" || len(line) > maxCommandBytes || strings.ContainsRune(line, 0) {
		return false
	}
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(line), "")
	if err != nil || len(file.Stmts) == 0 {
		return false
	}
	for _, st := range file.Stmts {
		if !stmtReads(st) {
			return false
		}
	}
	return true
}

// ToolInput reports whether a shell tool's input runs only read-only commands. The command is `command` or `cmd`
// (never both): a command line, an argv run without a shell, or an argv `sh|bash|zsh -c|-lc <line>`. An input that
// replaces the environment or the shell is never proven.
func ToolInput(raw json.RawMessage) bool {
	command, ok := InputCommand(raw, true)
	if !ok {
		return false
	}
	var line string
	if json.Unmarshal(command, &line) == nil {
		return Command(line)
	}
	var argv []string
	if json.Unmarshal(command, &argv) != nil || len(argv) == 0 {
		return false
	}
	if len(argv) == 3 && (argv[1] == "-c" || argv[1] == "-lc") {
		switch path.Base(argv[0]) {
		case "sh", "bash", "zsh":
			return Command(argv[2])
		}
	}
	// No shell reads these words: nothing in them expands.
	return programReads(argv[0], argv[1:])
}

func stmtReads(st *syntax.Stmt) bool {
	if st == nil || st.Background || st.Coprocess {
		return false
	}
	for _, r := range st.Redirs {
		if !redirectReads(r) {
			return false
		}
	}
	switch cmd := st.Cmd.(type) {
	case *syntax.ForClause:
		_, ok := fixedLoop(st, nil)
		return ok
	case *syntax.CallExpr:
		return callReads(cmd)
	case *syntax.BinaryCmd:
		switch cmd.Op {
		case syntax.AndStmt, syntax.OrStmt, syntax.Pipe, syntax.PipeAll:
			return stmtReads(cmd.X) && stmtReads(cmd.Y)
		}
	}
	// Subshells, groups, functions, loops, conditionals, declarations and a statement of redirections alone.
	return false
}

// redirectReads allows reading a file, duplicating or closing a descriptor, and discarding output.
func redirectReads(r *syntax.Redirect) bool {
	if r.N != nil && !digits(r.N.Value) {
		return false // {varname}> assigns a variable
	}
	target, pattern, ok := literal(r.Word)
	if !ok || pattern != noPattern {
		return false
	}
	switch r.Op {
	case syntax.RdrIn:
		// Bash opens a network connection for these names.
		return !strings.HasPrefix(target, "/dev/tcp/") && !strings.HasPrefix(target, "/dev/udp/")
	case syntax.DplIn, syntax.DplOut:
		return target == "-" || digits(target) // `>&file` would write the file
	case syntax.RdrOut, syntax.AppOut, syntax.ClbOut, syntax.RdrAll, syntax.AppAll:
		return target == "/dev/null"
	}
	// <> opens for writing; here-documents and here-strings carry their own expansions.
	return false
}

// readOnlyEnv are the assignments allowed before a command: they choose a locale or a time zone, never a program,
// a library or a search path.
var readOnlyEnv = map[string]bool{
	"LANG": true, "LANGUAGE": true, "LC_ALL": true, "LC_COLLATE": true, "LC_CTYPE": true, "LC_MESSAGES": true,
	"LC_NUMERIC": true, "LC_TIME": true, "TZ": true,
}

func callReads(call *syntax.CallExpr) bool {
	if len(call.Args) == 0 {
		return false // a bare assignment changes what later commands run
	}
	for _, a := range call.Assigns {
		if a.Append || a.Naked || a.Index != nil || a.Array != nil || a.Name == nil || !readOnlyEnv[a.Name.Value] {
			return false
		}
		if a.Value != nil {
			if _, pattern, ok := literal(a.Value); !ok || pattern != noPattern {
				return false
			}
		}
	}
	words := make([]string, 0, len(call.Args))
	globPos := make([]int, 0, len(call.Args))
	anyGlob := false
	for i, w := range call.Args {
		value, pattern, firstGlob, ok := wordLiteralGlob(w, true)
		if !ok {
			return false
		}
		// A pattern may expand to any name it matches. Only one that starts with a fixed character other than `-`
		// can never expand to an option (`~/dir/*` yes; `*`, `*.txt` and `-*` no), and the program is never one.
		if pattern != noPattern && (i == 0 || pattern == leadingPattern || strings.HasPrefix(value, "-")) {
			return false
		}
		words = append(words, value)
		if pattern != noPattern {
			globPos = append(globPos, firstGlob)
			anyGlob = true
		} else {
			globPos = append(globPos, -1)
		}
	}
	if !programReads(words[0], words[1:]) {
		return false
	}
	if anyGlob && !globsSafeForProgram(words[0], words[1:], globPos[1:]) {
		return false
	}
	return true
}

// globsSafeForProgram ensures unquoted shell globs only appear in positions where pathname expansion
// (to 0, 1, or many matches) cannot escalate a read-only command into a file write, command execution,
// secret disclosure, or option-boundary shift (e.g. under nullglob).
func globsSafeForProgram(name string, args []string, globPos []int) bool {
	switch name {
	case "uniq", "gh", "docker", "kubectl", "lsof", "ps", "hostname", "env":
		return false
	case "sed":
		return sedGlobsSafe(args, globPos)
	case "awk":
		return awkGlobsSafe(args, globPos)
	case "yq":
		return yqGlobsSafe(args, globPos)
	case "printf":
		return len(globPos) == 0 || globPos[0] < 0
	case "rg":
		return noGlobBeforeOptBoundary(args, globPos, true)
	case "sort", "file", "tree", "fd", "fdfind":
		return noGlobBeforeOptBoundary(args, globPos, false)
	default:
		return true
	}
}

// noGlobBeforeOptBoundary rejects any unquoted glob preceding `--` (and, for ripgrep, preceding
// `-e` / `--regexp` / short bundles ending in `e`), preventing nullglob from dropping a valued
// option's argument and shifting a subsequent `--` or dangerous option out of its guarded position.
func noGlobBeforeOptBoundary(args []string, globPos []int, checkRgPatternFlag bool) bool {
	boundary := -1
	for i, a := range args {
		if a == "--" {
			boundary = i
			continue
		}
		if checkRgPatternFlag && (a == "-e" || a == "--regexp" ||
			(len(a) > 2 && a[0] == '-' && a[1] != '-' && a[len(a)-1] == 'e')) {
			boundary = i
		}
	}
	for i := 0; i < boundary; i++ {
		if globPos[i] >= 0 {
			return false
		}
	}
	return true
}

func sedGlobsSafe(args []string, globPos []int) bool {
	afterEnd, hasE, seenPos := false, false, false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !afterEnd && a == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(a, "--") {
			flag, _, inline := strings.Cut(a, "=")
			if flag == "--expression" {
				hasE = true
				if !inline {
					i++
					if i >= len(args) || globPos[i] >= 0 {
						return false
					}
				}
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(a, "-") && len(a) > 1 {
			for j := 1; j < len(a); j++ {
				if a[j] == 'e' {
					hasE = true
					if j+1 == len(a) {
						i++
						if i >= len(args) || globPos[i] >= 0 {
							return false
						}
					}
					break
				}
			}
			continue
		}
		if !seenPos && !hasE {
			seenPos = true
			if globPos[i] >= 0 {
				return false
			}
		}
	}
	return true
}

func awkGlobsSafe(args []string, globPos []int) bool {
	i := 0
	for i < len(args) {
		a := args[i]
		switch {
		case a == "--":
			i++
		case a == "-F" || a == "--field-separator" || a == "-v" || a == "--assign":
			if i+1 >= len(args) || globPos[i+1] >= 0 {
				return false
			}
			i += 2
			continue
		case strings.HasPrefix(a, "-F") && len(a) > 2,
			strings.HasPrefix(a, "--field-separator="),
			strings.HasPrefix(a, "-v") && len(a) > 2,
			strings.HasPrefix(a, "--assign="):
			i++
			continue
		}
		break
	}
	// args[i] is the awk program; never allow shell glob expansion there.
	if i >= len(args) || globPos[i] >= 0 {
		return false
	}
	// File operands: require a literal `/` before the first unquoted glob metacharacter so
	// expansion can never produce a bare `VAR=VAL` awk variable-assignment operand.
	for k := i + 1; k < len(args); k++ {
		if globPos[k] >= 0 && !strings.ContainsRune(args[k][:globPos[k]], '/') {
			return false
		}
	}
	return true
}

func yqGlobsSafe(args []string, globPos []int) bool {
	seenSub, exprSeen, afterEnd := false, false, false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !afterEnd && a == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && !exprSeen && !seenSub && (a == "eval" || a == "e") {
			if globPos[i] >= 0 {
				return false
			}
			seenSub = true
			continue
		}
		if !afterEnd && strings.HasPrefix(a, "--") {
			flag, _, inline := strings.Cut(a, "=")
			if !inline && (flag == "--output-format" || flag == "--input-format" || flag == "--indent") {
				i++
				if i >= len(args) || globPos[i] >= 0 {
					return false
				}
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(a, "-") && len(a) > 1 {
			for j := 1; j < len(a); j++ {
				if a[j] == 'o' || a[j] == 'p' || a[j] == 'I' {
					if j+1 == len(a) {
						i++
						if i >= len(args) || globPos[i] >= 0 {
							return false
						}
					}
					break
				}
			}
			continue
		}
		if !exprSeen {
			exprSeen = true
			if globPos[i] >= 0 {
				return false
			}
		}
	}
	return true
}

// Where a word has an unquoted pattern character (`*`, `?`, `[`, and zsh's `^`, `#`, `~`): none, first, or later.
const (
	noPattern = iota
	leadingPattern
	innerPattern
)

// literal is w after quote removal and where it has an unquoted pattern character. It fails on anything the shell
// would expand or evaluate: parameters, command and process substitution, arithmetic, extended globs, brace expansion
// (unquoted `{` or `}`), and ANSI-C or locale quoting.
func literal(w *syntax.Word) (string, int, bool) { return wordLiteral(w, true) }

func wordLiteral(w *syntax.Word, allowHome bool) (value string, pattern int, ok bool) {
	value, pattern, _, ok = wordLiteralGlob(w, allowHome)
	return value, pattern, ok
}

func wordLiteralGlob(w *syntax.Word, allowHome bool) (value string, pattern int, firstGlob int, ok bool) {
	firstGlob = -1
	if w == nil {
		return "", noPattern, -1, false
	}
	var b strings.Builder
	for _, part := range w.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			raw := p.Value
			for i := 0; i < len(raw); i++ {
				c := raw[i]
				switch c {
				case '\\':
					if i+1 < len(raw) {
						i++
						if raw[i] != '\n' { // a line continuation joins the word
							b.WriteByte(raw[i])
						}
					}
					continue
				case '*', '?', '[', '^', '#', '~':
					// zsh's EXTENDED_GLOB reads `^`, `#` and a `~` after the start as patterns too. A leading `~` is the
					// home directory and expands to an absolute path.
					switch {
					case c == '~' && b.Len() == 0:
						if !allowHome {
							return "", noPattern, -1, false
						}
					case b.Len() == 0:
						pattern = leadingPattern
						if firstGlob < 0 {
							firstGlob = 0
						}
					case pattern == noPattern:
						pattern = innerPattern
						if firstGlob < 0 {
							firstGlob = b.Len()
						}
					}
				case '{', '}':
					return "", noPattern, -1, false
				}
				b.WriteByte(c)
			}
		case *syntax.SglQuoted:
			if p.Dollar {
				return "", noPattern, -1, false
			}
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			if p.Dollar {
				return "", noPattern, -1, false
			}
			for _, inner := range p.Parts {
				lit, ok := inner.(*syntax.Lit)
				if !ok {
					return "", noPattern, -1, false
				}
				b.WriteString(doubleQuotedLit(lit.Value))
			}
		default:
			return "", noPattern, -1, false
		}
	}
	return b.String(), pattern, firstGlob, true
}

// doubleQuotedLit removes the escapes a double-quoted string honors: `\$`, "\`", `\"`, `\\` and a line continuation.
func doubleQuotedLit(raw string) string {
	var b strings.Builder
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\\' && i+1 < len(raw) && strings.IndexByte("$`\"\\\n", raw[i+1]) >= 0 {
			i++
			if raw[i] != '\n' {
				b.WriteByte(raw[i])
			}
			continue
		}
		b.WriteByte(raw[i])
	}
	return b.String()
}

func digits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// InputCommand rejects ambiguous objects before either the card label or the
// permission policy interprets the command. Only the label accepts cmd aliases.
func InputCommand(raw json.RawMessage, allowCmd bool) (json.RawMessage, bool) {
	if !json.Valid(raw) {
		return nil, false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return nil, false
	}
	var command json.RawMessage
	for d.More() {
		k, err := d.Token()
		name, ok := k.(string)
		if err != nil || !ok {
			return nil, false
		}
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return nil, false
		}
		switch strings.ToLower(name) {
		case "env", "shell":
			return nil, false
		case "command", "cmd":
			if command != nil || name != "command" && (!allowCmd || name != "cmd") {
				return nil, false
			}
			command = value
		}
	}
	return command, command != nil
}

// Static requires literal arguments throughout the complete command list.
func Static(line string) bool { _, ok := SplitStatic(line); return ok }

func SplitStatic(line string) ([][]string, bool) { return SplitPipeline(line, StreamFilter) }

// SingleCommandName identifies a literal, bare command in an otherwise denied
// invocation. It leaves compound or unparseable syntax unattributed.
func SingleCommandName(line string) string {
	if len(line) > maxCommandBytes {
		return ""
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(line), "")
	if err != nil || len(file.Stmts) != 1 {
		return ""
	}
	call, ok := file.Stmts[0].Cmd.(*syntax.CallExpr)
	if !ok || len(call.Args) == 0 {
		return ""
	}
	if name, pattern, ok := wordLiteral(call.Args[0], false); ok && pattern == noPattern && BareName(name) {
		return name
	}
	return ""
}

// SplitPipeline applies the caller's stdin policy to each downstream stage.
func SplitPipeline(line string, filter func([]string) bool) ([][]string, bool) {
	return CheckedPipeline(line, filter, nil)
}

// CheckedPipeline also validates every fixed loop operand in the caller's workspace.
func CheckedPipeline(line string, filter func([]string) bool, check func(string) bool) ([][]string, bool) {
	return CheckedPipelineWithOptions(line, filter, check, nil, false)
}

// CheckedPipelineWithOptions extends CheckedPipeline with an optional validator for `< file`
// input redirections and optional allowance for non-leading `*` path globs (e.g. `src/*.go`).
func CheckedPipelineWithOptions(line string, filter func([]string) bool, check func(string) bool, inputCheck func(string) bool, allowInnerGlob bool) ([][]string, bool) {
	return checkedPipelineWithOptions(line, filter, check, inputCheck, allowInnerGlob, false)
}

// CheckedPipelineForDispatch preserves literal selector assignments as an env
// wrapper and accepts clean absolute commands. The external classifier must
// verify the rule, environment and executable identity before allowing them.
func CheckedPipelineForDispatch(line string, filter func([]string) bool, check func(string) bool, inputCheck func(string) bool, allowInnerGlob bool) ([][]string, bool) {
	return checkedPipelineWithOptions(line, filter, check, inputCheck, allowInnerGlob, true)
}

func checkedPipelineWithOptions(line string, filter func([]string) bool, check func(string) bool, inputCheck func(string) bool, allowInnerGlob, dispatch bool) ([][]string, bool) {
	if len(line) > maxCommandBytes || strings.ContainsAny(line, "\x00\r") || strings.Contains(line, "\\\n") {
		return nil, false
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(line), "")
	if err != nil {
		return nil, false
	}
	if len(file.Stmts) == 1 {
		if _, ok := file.Stmts[0].Cmd.(*syntax.ForClause); ok {
			return fixedLoop(file.Stmts[0], check)
		}
	}
	return splitStatementsWithOptions(file.Stmts, filter, inputCheck, allowInnerGlob, dispatch)
}

func splitStatements(stmts []*syntax.Stmt, filter func([]string) bool, inputCheck func(string) bool, allowInnerGlob bool) ([][]string, bool) {
	return splitStatementsWithOptions(stmts, filter, inputCheck, allowInnerGlob, false)
}

func splitStatementsWithOptions(stmts []*syntax.Stmt, filter func([]string) bool, inputCheck func(string) bool, allowInnerGlob, dispatch bool) ([][]string, bool) {
	var out [][]string
	var visit func(*syntax.Stmt) bool
	visit = func(st *syntax.Stmt) bool {
		if st.Background || st.Coprocess {
			return false
		}
		for _, r := range st.Redirs {
			if !redirectReads(r) {
				return false
			}
			fd := ""
			if r.N != nil {
				fd = r.N.Value
			}
			switch r.Op {
			case syntax.RdrIn:
				if inputCheck == nil || (fd != "" && fd != "0") {
					return false
				}
				target, p, ok := wordLiteral(r.Word, false)
				if !ok || p != noPattern || !inputCheck(target) {
					return false
				}
			case syntax.RdrOut, syntax.AppOut, syntax.ClbOut, syntax.RdrAll, syntax.AppAll:
				if fd != "" && fd != "1" && fd != "2" {
					return false
				}
			case syntax.DplOut:
				target, _, _ := literal(r.Word)
				if !(fd == "2" && target == "1" || (fd == "" || fd == "1") && target == "2") {
					return false
				}
			default:
				return false
			}
		}
		switch c := st.Cmd.(type) {
		case *syntax.BinaryCmd:
			switch c.Op {
			case syntax.AndStmt, syntax.OrStmt:
				return visit(c.X) && visit(c.Y)
			case syntax.Pipe, syntax.PipeAll:
				if !visit(c.X) {
					return false
				}
				start := len(out)
				return visit(c.Y) && filter(out[start])
			}
		case *syntax.CallExpr:
			var assignments []string
			hasSelector := false
			for _, a := range c.Assigns {
				if a.Name == nil || a.Append || a.Index != nil || a.Array != nil || a.Naked {
					return false
				}
				k := a.Name.Value
				var value string
				if a.Value != nil {
					v, p, ok := wordLiteral(a.Value, false)
					if !ok || p != noPattern || strings.ContainsAny(v, "/~") {
						return false
					}
					value = v
				}
				if !readOnlyEnv[k] && !strings.HasPrefix(k, "LC_") && k != "NO_COLOR" && k != "CLICOLOR" {
					if !dispatch || proto.SecretEnvNameProblem(k) != "" || !selectorIdentifier(value) {
						return false
					}
					hasSelector = true
				}
				if dispatch {
					assignments = append(assignments, k+"="+value)
				}
			}
			var words []string
			for _, w := range c.Args {
				v, p, ok := wordLiteral(w, false)
				// Only an unquoted, literal home prefix expands in Bash. Keep
				// the original suffix for the node's file and traversal checks.
				if !ok && inputCheck != nil && len(words) > 0 && strings.HasPrefix(w.Lit(), "~/.claude/projects/") {
					home, err := os.UserHomeDir()
					v, p, ok = wordLiteral(w, true)
					if err != nil || !ok || p != noPattern || !strings.HasPrefix(home, "/") {
						return false
					}
					v = home + v[1:]
					if !inputCheck(v) {
						return false
					}
				}
				if !ok {
					return false
				}
				if p != noPattern {
					// Git ancestry notation (`HEAD~1`) is literal in Bash.
					isGitAncestry := len(words) > 0 && words[0] == "git" && p == innerPattern && strings.Contains(v, "~") && !strings.ContainsAny(v, "*?[#^")
					// Safe non-leading `*` glob (e.g. `src/*.go`) when caller validates expanded paths.
					isSafeInnerGlob := allowInnerGlob && len(words) > 0 && p == innerPattern && !strings.HasPrefix(v, "-") && !strings.ContainsAny(v, "?[#^~")
					if !isGitAncestry && !isSafeInnerGlob {
						return false
					}
				}
				words = append(words, v)
			}
			validCmd := len(words) > 0 && BareName(words[0])
			if dispatch && len(words) > 0 {
				validCmd = DispatchCommandWord(words[0])
			}
			if !validCmd {
				return false
			}
			if hasSelector {
				// Preserve custom assignments for the external rule check. An
				// unhandled env wrapper cannot fall back to ordinary metadata.
				if words[0] == "cd" {
					return false
				}
				words = append(append([]string{"env"}, assignments...), words...)
			}
			out = append(out, words)
			return true
		}
		return false
	}
	for _, st := range stmts {
		if !visit(st) {
			return nil, false
		}
	}
	return out, len(out) > 0
}
