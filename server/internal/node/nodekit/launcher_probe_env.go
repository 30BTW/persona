package nodekit

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"github.com/nwverse/persona/server/internal/shellcmd"
)

// LauncherProbeOver is the environment of a file a launcher's function forwarded to: the file's own variables (script)
// over what is left of the function's (passed). files are the forwarded one and the helper it execs, in that order; each
// is read, never run, statement by statement up to the command that starts the agent.
//
// gone holds the shell's variables (shell) the agent certainly does not get, sorted: the function's (unset) and the ones
// a file takes out for sure. A caller reads the default config directory for a name in it, so whatever the text does not
// settle (a branch, `&&`, a subshell, a sourced file, a value it does not spell out) is never in it: that only leaves the
// function's value out of over and sets unsure.
func LauncherProbeOver(passed, script, shell map[string]string, unset []string, readHead func(string) (string, error), files ...string) (over map[string]string, gone []string, unsure bool) {
	e := &fileEnv{given: maps.Clone(shell), shell: shell, script: script, hidden: map[string]bool{}, gone: map[string]bool{}}
	maps.Copy(e.given, passed)
	for _, name := range unset {
		e.gone[name] = true
	}
	for _, file := range files {
		if head, err := readHead(file); err == nil {
			e.read(head)
		}
	}
	over = maps.Clone(passed)
	maps.DeleteFunc(over, func(name, _ string) bool { return e.hidden[name] })
	maps.Copy(over, script)
	for name := range e.gone {
		if _, set := over[name]; !set {
			gone = append(gone, name)
		}
	}
	slices.Sort(gone)
	_, home := over["HOME"]
	return over, gone, e.unsure || home
}

// fileEnv follows what becomes of the variables a file was given.
type fileEnv struct {
	given, shell, script map[string]string
	hidden               map[string]bool // the given value does not reach the agent as it was
	gone                 map[string]bool // certainly not set for the agent
	unsure               bool
}

// takeOut drops a given variable; certain says the text settles it.
func (e *fileEnv) takeOut(name string, certain bool) {
	if _, ok := e.given[name]; !ok {
		return
	}
	e.hidden[name], e.unsure = true, true
	if _, inherited := e.shell[name]; inherited && certain {
		e.gone[name] = true
	}
}

// set notes that the file gives name a value, or may: it is not certainly gone. read: the wrapper parsers follow this
// form of assignment, so a value they spell out in script is the one it gives.
func (e *fileEnv) set(name string, read bool) {
	_, given := e.given[name]
	if _, spelled := e.script[name]; spelled && !read || !spelled && (given || e.gone[name]) {
		e.unsure = true // the value the agent gets is not the one it was given, or not the one in script
	}
	delete(e.gone, name)
}

// restore is for what may set anything (a sourced file, eval): nothing is certainly gone after it.
func (e *fileEnv) restore() {
	e.unsure = true
	clear(e.gone)
}

func (e *fileEnv) read(head string) {
	var statements []*syntax.Stmt
	// A head cut short fails to parse; the statements before the cut are still read.
	err := syntax.NewParser().Stmts(strings.NewReader(head), func(s *syntax.Stmt) bool {
		statements = append(statements, s)
		return true
	})
	for i, s := range statements {
		if e.statement(head, s, false, err == nil && i == len(statements)-1) {
			return
		}
	}
	e.unsure = e.unsure || err != nil
}

// statement reads one statement and reports whether the agent, or a program in the file's place, starts here. maybe: it
// may not run, or runs in a shell of its own, so nothing it takes out is certain. last: it is the file's last statement.
func (e *fileEnv) statement(head string, s *syntax.Stmt, maybe, last bool) bool {
	maybe = maybe || s.Background || s.Coprocess
	switch c := s.Cmd.(type) {
	case nil:
	case *syntax.CallExpr:
		if len(c.Args) > 0 {
			return e.call(head[c.Pos().Offset():c.End().Offset()], maybe, last)
		}
		for _, a := range c.Assigns {
			e.set(a.Name.Value, !a.Append)
		}
	case *syntax.DeclClause:
		return e.call(head[c.Pos().Offset():c.End().Offset()], maybe, last)
	case *syntax.BinaryCmd:
		piped := c.Op == syntax.Pipe || c.Op == syntax.PipeAll
		left := e.statement(head, c.X, maybe || piped, false)
		return e.statement(head, c.Y, true, false) || left
	case *syntax.Block:
		for _, inner := range c.Stmts {
			if e.statement(head, inner, maybe, false) {
				return true
			}
		}
	default: // a branch, a loop, a subshell, a function: what is inside may not run, or not in this shell
		syntax.Walk(c, func(node syntax.Node) bool {
			inner, ok := node.(*syntax.Stmt)
			if ok {
				e.statement(head, inner, true, false)
			}
			return !ok
		})
	}
	return false
}

// call reads one simple command as the file writes it.
func (e *fileEnv) call(text string, maybe, last bool) bool {
	segments, ok := shellcmd.Split(strings.ReplaceAll(text, "\\\n", ""))
	if !ok || len(segments) != 1 || len(segments[0].Words) == 0 {
		e.unsure = true
		return false
	}
	words := segments[0].Words
	builtin := words
	for len(builtin) > 1 && (builtin[0] == "command" || builtin[0] == "builtin") {
		builtin = builtin[1:]
	}
	switch builtin[0] {
	case "unset":
		e.unset(builtin[1:], maybe)
		return false
	case "export", "declare", "typeset", "local", "readonly":
		e.declare(builtin)
		return false
	case ".", "source", "eval":
		e.restore()
		return false
	}
	if maybe || !slices.ContainsFunc(words, func(w string) bool { return w == "$@" || w == "${@}" || w == "$*" || w == "${*}" }) {
		return false // `env -u` and the like reach only their own command; only one handed the arguments can be the agent
	}
	return e.forward(words, last)
}

func (e *fileEnv) unset(words []string, maybe bool) {
	for _, word := range words {
		switch {
		case word == "-f" || word == "-n": // functions or references, no variable
			return
		case strings.HasPrefix(word, "-"):
		case strings.ContainsAny(word, "$*?["): // a name in a variable, or a pattern (zsh's `unset -m`)
			e.unsure = true
		default:
			e.takeOut(word, !maybe)
		}
	}
}

// declare reads export and its kin: a value brings a variable back, a name alone does not, `export -n` takes it from
// what the agent is given.
func (e *fileEnv) declare(words []string) {
	unexport := false
	for _, word := range words[1:] {
		name, _, assigns := strings.Cut(word, "=")
		switch {
		case strings.HasPrefix(word, "-"):
			unexport = unexport || words[0] == "export" && strings.Contains(word, "n")
		case strings.HasPrefix(word, "$"): // what it names is not known
			e.restore()
		case assigns:
			e.set(strings.TrimSuffix(name, "+"), words[0] == "export" && !strings.HasSuffix(name, "+"))
		case unexport:
			e.takeOut(word, false)
		}
	}
}

// forward reads a command handed the file's arguments. What `env` and `exec -c` in front of it take away counts when the
// agent gets that environment: the command is the agent, the same one the wrapper parsers take (claude, or codex or agy
// when it is the last statement or exec'd), or the program the file hands over to with `exec`.
func (e *fileEnv) forward(words []string, last bool) bool {
	const untouched = "\x00" // no word sets a variable to this
	after := maps.Clone(e.given)
	for name := range after {
		after[name] = untouched
	}
	words = shellcmd.NormalizeWrapperEnv(words, shellcmd.AssignRe.MatchString)
	i, _ := shellcmd.CommandEnvironment(words, after)
	execed := i > 0 && slices.Contains(words[:i], "exec")
	program := ""
	if i >= 0 {
		program = filepath.Base(words[i])
	}
	agent := program == "claude" || (program == "codex" || program == "agy") && (last || execed)
	if !agent && !execed && i >= 0 && !strings.Contains(program, "$") {
		return false // a call on the side
	}
	// Otherwise the agent, a helper it is handed over to, or a command in a variable that may be either.
	for name := range e.given {
		switch value, kept := after[name]; {
		case !kept:
			e.takeOut(name, agent || execed)
		case value != untouched:
			e.hidden[name] = true
			e.set(name, true)
		}
	}
	e.unsure = e.unsure || i < 0
	return agent || execed
}
