package nodekit

import (
	"bytes"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

var claudeWrapperSwitches = []string{
	"--dangerously-skip-permissions", "--allow-dangerously-skip-permissions", "--verbose", "--continue",
	"--ide", "--strict-mcp-config", "--chrome", "--no-chrome", "--fork-session", "--replay-user-messages", "--include-partial-messages",
}

var claudeWrapperTextFlags = []string{
	"--append-system-prompt", "--append-system-prompt-file", "--system-prompt", "--settings",
}

// FixedClaudeWrapperArgs reports whether args on a claude invocation inside a wrapper script
// are flags and their values plus forwarded script arguments only.
func FixedClaudeWrapperArgs(args []string) bool {
	for i, a := range args {
		switch {
		case isWrapperScriptArgs(a):
		case a == "-p" || a == "--print":
			return false
		case strings.HasPrefix(a, "-"):
		case i > 0 && strings.HasPrefix(args[i-1], "--") && !strings.Contains(args[i-1], "=") && !slices.Contains(claudeWrapperSwitches, args[i-1]):
			if strings.ContainsAny(a, " \t") && !strings.HasPrefix(a, "{") && !strings.HasPrefix(a, "[") && !slices.Contains(claudeWrapperTextFlags, args[i-1]) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// ParseForwardedWrapper reads a thin exec wrapper on PATH and one helper with fixed arguments
// targeting Claude or Codex. Neither the wrapper nor the helper is ever executed.
func ParseForwardedWrapper(
	path, head, home string,
	readHead func(string) (string, error),
	settingsArg func([]string) string,
	maxSize int64,
	headSize int,
) (agent, program, helperPath, settings string, env map[string]string, args []string, envUnknown, hasRemote, ok bool) {
	if !strings.Contains(head, "exec") || !strings.Contains(head, "@") {
		return "", "", "", "", nil, nil, false, false, false
	}
	stmts := launcherShellStatements(head)
	if len(stmts) != 1 || !filepath.IsAbs(path) {
		return "", "", "", "", nil, nil, false, false, false
	}
	call := launcherSimpleCall(stmts[0])
	if call == nil || len(call.Args) < 3 || call.Args[0].Lit() != "exec" || !ValidateCodexCallForwarding(call.Args[1:]) {
		return "", "", "", "", nil, nil, false, false, false
	}
	shell := forwardedScriptState{vars: map[string]string{"0": path, "HOME": home}, headSize: headSize, settingsArg: settingsArg}
	target, targetOK := shell.word(call.Args[1], false, false)
	if !targetOK || !filepath.IsAbs(target) || filepath.Base(target) == "claude" || filepath.Base(target) == "codex" {
		return "", "", "", "", nil, nil, false, false, false
	}
	for _, word := range call.Args[2 : len(call.Args)-1] {
		arg, argOK := shell.word(word, false, false)
		if !argOK {
			return "", "", "", "", nil, nil, false, false, false
		}
		shell.args = append(shell.args, arg)
	}
	st, err := os.Stat(target)
	if err != nil || !st.Mode().IsRegular() || st.Mode()&0o111 == 0 || st.Size() > maxSize {
		return "", "", "", "", nil, nil, false, false, false
	}
	helperHead, err := readHead(target)
	if err != nil {
		return "", "", "", "", nil, nil, false, false, false
	}
	shell.vars["0"] = target
	agent, program, settings, env, args, envUnknown, hasRemote, ok = shell.readHelper(launcherShellStatements(helperHead))
	if ok || hasRemote {
		return agent, program, target, settings, env, args, envUnknown, hasRemote, ok
	}
	return "", "", "", "", nil, nil, false, false, false
}

type forwardedScriptState struct {
	vars        map[string]string
	args        []string
	headSize    int
	settingsArg func([]string) string
}

// launcherShellStatements uses the shell grammar to distinguish executable code
// from quotes, comments, here-documents and nested commands.
func launcherShellStatements(head string) []*syntax.Stmt {
	first, _, _ := strings.Cut(head, "\n")
	interpreter, ok := strings.CutPrefix(first, "#!")
	if !ok {
		return nil
	}
	fields := strings.Fields(interpreter)
	if len(fields) == 2 && filepath.Base(fields[0]) == "env" {
		fields = fields[1:]
	}
	if len(fields) != 1 {
		return nil
	}
	switch filepath.Base(fields[0]) {
	case "sh", "bash", "dash":
	default:
		return nil
	}
	tree, err := syntax.NewParser().Parse(strings.NewReader(head), "")
	if err != nil {
		return nil
	}
	return tree.Stmts
}

func launcherSimpleCall(stmt *syntax.Stmt) *syntax.CallExpr {
	call, ok := stmt.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Assigns) != 0 || len(stmt.Redirs) != 0 || stmt.Background || stmt.Coprocess || stmt.Negated {
		return nil
	}
	return call
}

// LauncherQuotedParam returns the parameter name if word is a simple double-quoted parameter expansion like "$@".
func LauncherQuotedParam(word *syntax.Word) string {
	if len(word.Parts) == 1 {
		if quoted, ok := word.Parts[0].(*syntax.DblQuoted); ok && !quoted.Dollar && len(quoted.Parts) == 1 {
			if p, ok := quoted.Parts[0].(*syntax.ParamExp); ok && launcherParam(p) {
				return p.Param.Value
			}
		}
	}
	return ""
}

func launcherParam(p *syntax.ParamExp) bool {
	return !p.Excl && !p.Length && !p.Width && p.Index == nil && p.Slice == nil && p.Repl == nil && p.Names == 0 && p.Exp == nil
}

func (s *forwardedScriptState) readHelper(stmts []*syntax.Stmt) (agent, program, settings string, env map[string]string, args []string, envUnknown, hasRemote, ok bool) {
	exported := map[string]bool{}
	for _, stmt := range stmts {
		if stmt.Background || stmt.Coprocess || stmt.Negated || len(stmt.Redirs) != 0 {
			break
		}
		switch c := stmt.Cmd.(type) {
		case *syntax.DeclClause:
			if c.Variant.Value == "export" && s.assign(c.Args, exported) {
				continue
			}
		case *syntax.CallExpr:
			if len(c.Args) == 0 {
				if s.assign(c.Assigns, nil) {
					continue
				}
				break
			}
			if len(c.Assigns) != 0 {
				break
			}
			switch c.Args[0].Lit() {
			case "exec":
				return s.execAgent(c.Args[1:], exported, envUnknown)
			case "unset":
				envUnknown = true
				for _, arg := range c.Args[1:] {
					name := arg.Lit()
					if !launcherVariable(name) {
						return "", "", "", nil, nil, false, false, false
					}
					delete(s.vars, name)
					delete(exported, name)
				}
				continue
			case "shift":
				if s.shift(c.Args[1:]) {
					continue
				}
			case "set":
				words := make([]string, len(c.Args))
				for i, arg := range c.Args {
					words[i] = arg.Lit()
				}
				if IsSafeWrapperSetCommand(words) {
					continue
				}
			default:
				if launcherSetup(stmt) {
					envUnknown = true
					continue
				}
			}
		case *syntax.BinaryCmd:
			if launcherGuard(c) {
				envUnknown = true
				continue
			}
		}
		break
	}
	return "", "", "", nil, nil, false, false, false
}

func launcherVariable(name string) bool {
	return syntax.ValidName(name) && name != "IFS" && name != "PATH"
}

func (s *forwardedScriptState) assign(assigns []*syntax.Assign, export map[string]bool) bool {
	values := s
	if export != nil && len(assigns) > 1 {
		before := *s
		before.vars = maps.Clone(s.vars)
		values = &before
	}
	for _, a := range assigns {
		if a.Name == nil || !launcherVariable(a.Name.Value) || a.Append || a.Array != nil || a.Index != nil || !launcherReadOnlyWord(a.Value) {
			return false
		}
		name := a.Name.Value
		if export != nil {
			export[name] = true
		}
		if !a.Naked {
			if value, ok := values.word(a.Value, true, false); ok {
				s.vars[name] = value
			} else {
				delete(s.vars, name)
			}
		}
	}
	return true
}

func (s *forwardedScriptState) shift(words []*syntax.Word) bool {
	count := 1
	if len(words) == 1 {
		n, err := strconv.Atoi(words[0].Lit())
		if err != nil || n < 0 {
			return false
		}
		count = n
	} else if len(words) != 0 {
		return false
	}
	if count > len(s.args) {
		return false
	}
	s.args = s.args[count:]
	return true
}

func (s *forwardedScriptState) execAgent(words []*syntax.Word, exported map[string]bool, envUnknown bool) (agent, program, settings string, env map[string]string, args []string, unknown, hasRemote, ok bool) {
	if len(s.args) != 0 || len(words) < 2 {
		return "", "", "", nil, nil, false, false, false
	}
	prog, progOK := s.word(words[0], false, false)
	if !progOK {
		return "", "", "", nil, nil, false, false, false
	}
	switch filepath.Base(prog) {
	case "claude":
		if !ValidateCodexCallForwarding(words) {
			return "", "", "", nil, nil, false, false, false
		}
		a, p, st, e, ar, u, good := s.claude(words, exported)
		return a, p, st, e, ar, u, false, good
	case "codex":
		return s.codex(prog, words, exported, envUnknown)
	default:
		return "", "", "", nil, nil, false, false, false
	}
}

func (s *forwardedScriptState) codex(prog string, words []*syntax.Word, exported map[string]bool, envUnknown bool) (string, string, string, map[string]string, []string, bool, bool, bool) {
	hasRemote := false
	for _, word := range words[1:] {
		if v, ok := s.word(word, false, false); ok {
			if IsCodexRemoteFlag(v) {
				hasRemote = true
			}
		} else if IsCodexRemoteFlag(wordRawText(word)) {
			hasRemote = true
		}
	}
	if prog != "codex" && !filepath.IsAbs(prog) {
		return "", "", "", nil, nil, false, hasRemote, false
	}
	if !ValidateCodexCallForwarding(words) {
		return "", "", "", nil, nil, false, hasRemote, false
	}
	program := ""
	if filepath.IsAbs(prog) && !strings.ContainsAny(prog, "$`") {
		program = prog
	}
	if exported["CODEX_HOME"] {
		dir, known := s.vars["CODEX_HOME"]
		if !known || !filepath.IsAbs(dir) {
			return "", "", "", nil, nil, false, hasRemote, false
		}
	}
	env := map[string]string{}
	for k := range exported {
		if v, known := s.vars[k]; known {
			env[k] = v
		} else {
			envUnknown = true
		}
	}
	if _, setsHome := env["HOME"]; setsHome {
		envUnknown = true
	}
	var args []string
	for _, word := range words[1 : len(words)-1] {
		v, ok := s.word(word, false, false)
		if !ok || isWrapperScriptArgs(v) {
			return "", "", "", nil, nil, false, hasRemote, false
		}
		args = append(args, v)
	}
	args = append(args, "$@")
	if !FixedCodexWrapperArgs(args) {
		return "", "", "", nil, nil, false, hasRemote, false
	}
	return "codex", program, "", env, args, envUnknown, hasRemote, true
}

func (s *forwardedScriptState) claude(words []*syntax.Word, exported map[string]bool) (string, string, string, map[string]string, []string, bool, bool) {
	configDir := s.vars["CLAUDE_CONFIG_DIR"]
	if !exported["CLAUDE_CONFIG_DIR"] || !filepath.IsAbs(configDir) {
		return "", "", "", nil, nil, false, false
	}
	if base, known := s.vars["ANTHROPIC_BASE_URL"]; exported["ANTHROPIC_BASE_URL"] && (!known || base != "") {
		return "", "", "", nil, nil, false, false
	}
	env := map[string]string{"CLAUDE_CONFIG_DIR": configDir}
	var args []string
	for _, word := range words[1 : len(words)-1] {
		v, ok := s.word(word, false, false)
		if !ok || isWrapperScriptArgs(v) {
			return "", "", "", nil, nil, false, false
		}
		args = append(args, v)
	}
	if !FixedClaudeWrapperArgs(args) {
		return "", "", "", nil, nil, false, false
	}
	settings := ""
	if s.settingsArg != nil {
		if st := s.settingsArg(args); filepath.IsAbs(st) {
			settings = st
		}
	}
	args = append(args, "$@")
	return "", "", settings, env, args, false, true
}

func launcherGuard(c *syntax.BinaryCmd) bool {
	if c.Op != syntax.OrStmt && c.Op != syntax.AndStmt || !launcherTest(c.X) {
		return false
	}
	if launcherSetup(c.Y) {
		return true
	}
	if c.Op != syntax.OrStmt {
		return false
	}
	if launcherExit(c.Y) {
		return true
	}
	block, ok := c.Y.Cmd.(*syntax.Block)
	if !ok || len(c.Y.Redirs) != 0 || c.Y.Negated || c.Y.Background || c.Y.Coprocess || len(block.Stmts) == 0 {
		return false
	}
	last := len(block.Stmts) - 1
	for _, stmt := range block.Stmts[:last] {
		if !launcherSetup(stmt) {
			return false
		}
	}
	return launcherExit(block.Stmts[last])
}

func launcherTest(stmt *syntax.Stmt) bool {
	call, ok := stmt.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Args) == 0 {
		return false
	}
	name := call.Args[0].Lit()
	return (name == "[" || name == "test") && launcherSetup(stmt)
}

func launcherExit(stmt *syntax.Stmt) bool {
	call := launcherSimpleCall(stmt)
	if call == nil || len(call.Args) != 2 || call.Args[0].Lit() != "exit" {
		return false
	}
	_, err := strconv.Atoi(call.Args[1].Lit())
	return err == nil
}

func launcherSetup(stmt *syntax.Stmt) bool {
	call, ok := stmt.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Assigns) != 0 || len(call.Args) == 0 || stmt.Background || stmt.Coprocess {
		return false
	}
	switch call.Args[0].Lit() {
	case "[", "test", ":", "true", "echo", "mkdir", "ln", "python", "python3", "touch":
	default:
		return false
	}
	for _, arg := range call.Args[1:] {
		if !launcherReadOnlyWord(arg) {
			return false
		}
	}
	for _, redir := range stmt.Redirs {
		if redir.N != nil && strings.HasPrefix(redir.N.Value, "{") || !launcherReadOnlyWord(redir.Word) || !launcherReadOnlyWord(redir.Hdoc) {
			return false
		}
	}
	return true
}

func launcherReadOnlyWord(word *syntax.Word) bool {
	if word == nil {
		return true
	}
	safe := true
	syntax.Walk(word, func(node syntax.Node) bool {
		switch p := node.(type) {
		case *syntax.CmdSubst, *syntax.ProcSubst:
			return false
		case *syntax.ArithmExp:
			safe = false
		case *syntax.ParamExp:
			safe = safe && launcherParam(p)
		}
		return safe
	})
	return safe
}

func (s *forwardedScriptState) word(word *syntax.Word, assignment, quoted bool) (string, bool) {
	if word == nil {
		return "", true
	}
	var out strings.Builder
	for i, part := range word.Parts {
		var value string
		var ok bool
		switch p := part.(type) {
		case *syntax.Lit:
			value, ok = p.Value, !strings.Contains(p.Value, `\`)
			if !quoted {
				ok = ok && !strings.ContainsAny(value, "{}") && (assignment || !strings.ContainsAny(value, "*?["))
				if i == 0 && strings.HasPrefix(value, "~") {
					home := s.vars["HOME"]
					if home == "" || value != "~" && !strings.HasPrefix(value, "~/") {
						return "", false
					}
					value = home + value[1:]
				}
			}
		case *syntax.SglQuoted:
			value, ok = p.Value, !p.Dollar
		case *syntax.DblQuoted:
			if !p.Dollar {
				value, ok = s.word(&syntax.Word{Parts: p.Parts}, assignment, true)
			}
		case *syntax.ParamExp:
			if launcherParam(p) {
				key := p.Param.Value
				value, ok = s.vars[key]
				if pos, err := strconv.Atoi(key); err == nil && pos > 0 && pos <= len(s.args) {
					value, ok = s.args[pos-1], true
				}
				ok = ok && (quoted || assignment || value != "" && !strings.ContainsAny(value, " \t\n*?["))
			}
		case *syntax.CmdSubst:
			if quoted || assignment {
				value, ok = s.scriptDir(p)
			}
		}
		if !ok || out.Len()+len(value) > s.headSize {
			return "", false
		}
		out.WriteString(value)
	}
	return out.String(), true
}

func (s *forwardedScriptState) scriptDir(sub *syntax.CmdSubst) (string, bool) {
	var text bytes.Buffer
	if err := syntax.NewPrinter().Print(&text, sub); err != nil {
		return "", false
	}
	path := s.vars["0"]
	switch text.String() {
	case `$(dirname "$0")`:
		return filepath.Dir(path), true
	case `$(dirname "$(readlink -f "$0")")`:
		real, err := filepath.EvalSymlinks(path)
		return filepath.Dir(real), err == nil
	}
	return "", false
}
