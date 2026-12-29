package nodekit

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"mvdan.cc/sh/v3/syntax"

	"github.com/nwverse/persona/server/internal/shellcmd"
)

// wordMentionsScriptArgs reports whether word contains any $@ or $* parameter expansion anywhere.
func wordMentionsScriptArgs(word *syntax.Word) bool {
	if word == nil {
		return false
	}
	found := false
	syntax.Walk(word, func(node syntax.Node) bool {
		if found {
			return false
		}
		if p, ok := node.(*syntax.ParamExp); ok && p.Param != nil && (p.Param.Value == "@" || p.Param.Value == "*") {
			found = true
			return false
		}
		return true
	})
	return found
}

// isPureScriptArgsWord reports whether word expands solely to the script's positional
// parameters ($@, "$@", ${@}, "${@}", $*, "$*", ${*}, "${*}") with no prefix or suffix.
func isPureScriptArgsWord(word *syntax.Word) bool {
	if word == nil || len(word.Parts) != 1 {
		return false
	}
	part := word.Parts[0]
	if dq, ok := part.(*syntax.DblQuoted); ok {
		if dq.Dollar || len(dq.Parts) != 1 {
			return false
		}
		part = dq.Parts[0]
	}
	p, ok := part.(*syntax.ParamExp)
	return ok && shellcmd.LauncherParam(p) && p.Param != nil && (p.Param.Value == "@" || p.Param.Value == "*")
}

// ValidateCodexCallForwarding verifies in the shell AST that a Codex invocation has
// no $@/$* forwarding in any prefix or fixed option word and ends with a single
// double-quoted "$@" (or "${@}") word so Persona's arguments are always passed intact
// after all wrapper options.
func ValidateCodexCallForwarding(argWords []*syntax.Word) bool {
	if len(argWords) == 0 {
		return false
	}
	for _, w := range argWords[:len(argWords)-1] {
		if wordMentionsScriptArgs(w) {
			return false
		}
	}
	return shellcmd.LauncherQuotedParam(argWords[len(argWords)-1]) == "@"
}

type codexEvalVal struct {
	val   string
	exact bool
}

type codexASTState struct {
	vars         map[string]codexEvalVal
	exported     map[string]bool
	home         string
	homeModified bool
	pathModified bool
	headSize     int
	file         string
	note         func(reason, where string) // nil in an audit that only asks whether the script is certain to be safe
}

// codexShellStatements parses a POSIX/bash/zsh wrapper script header into AST statements
// without ever executing it. A shell with options of its own (#!/bin/sh -e) is one only with anyOptions.
func codexShellStatements(head string, anyOptions bool) []*syntax.Stmt {
	first, _, _ := strings.Cut(head, "\n")
	interpreter, ok := strings.CutPrefix(first, "#!")
	if !ok {
		return nil
	}
	fields := strings.Fields(interpreter)
	if len(fields) == 2 && filepath.Base(fields[0]) == "env" {
		fields = fields[1:]
	}
	if len(fields) == 0 || len(fields) != 1 && !anyOptions {
		return nil
	}
	switch filepath.Base(fields[0]) {
	case "sh", "bash", "dash", "zsh":
	default:
		return nil
	}
	tree, err := syntax.NewParser().Parse(strings.NewReader(head), "")
	if err != nil {
		return nil
	}
	return tree.Stmts
}

func unescapeUnquotedLit(s string) (val string, hasGlob bool) {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' && i+1 < len(s) {
			i++
			b.WriteByte(s[i])
			continue
		}
		if c == '*' || c == '?' || c == '[' || c == '{' || c == '}' {
			hasGlob = true
		}
		b.WriteByte(c)
	}
	return b.String(), hasGlob
}

func unescapeDblQuotedLit(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			switch s[i+1] {
			case '$', '`', '"', '\\':
				i++
				b.WriteByte(s[i])
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// evalWord evaluates a shell AST word while preserving quoting and expansion provenance.
// Only unquoted or double-quoted $HOME/${HOME} (and an unquoted, unescaped leading ~)
// are expanded against s.home; single-quoted and backslash-escaped $HOME remain literal.
func (s *codexASTState) evalWord(word *syntax.Word, assignment, quoted bool) (val string, exact, hasGlob bool) {
	if word == nil {
		return "", true, false
	}
	var out strings.Builder
	exact = true
	unknown := func() { // a NUL stands for the part
		exact = false
		out.WriteByte(0)
	}
	for i, part := range word.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			if quoted {
				out.WriteString(unescapeDblQuotedLit(p.Value))
			} else {
				raw := p.Value
				if i == 0 && (raw == "~" || strings.HasPrefix(raw, "~/")) {
					if !s.homeModified && s.home != "" {
						raw = s.home + raw[1:]
					} else {
						exact = false
					}
				}
				lit, glob := unescapeUnquotedLit(raw)
				if !assignment && glob {
					hasGlob = true
				}
				out.WriteString(lit)
			}
		case *syntax.SglQuoted:
			if p.Dollar {
				// ANSI-C quoting $'...' is treated fail-closed.
				unknown()
				continue
			}
			// Single-quoted text is strictly literal in POSIX shells: never expand $HOME or ~.
			out.WriteString(p.Value)
		case *syntax.DblQuoted:
			if p.Dollar {
				unknown()
				continue
			}
			sub, subExact, _ := s.evalWord(&syntax.Word{Parts: p.Parts}, assignment, true)
			if !subExact {
				exact = false
			}
			out.WriteString(sub)
		case *syntax.ParamExp:
			if script, ok := s.vars["0"]; ok && !p.Length && p.Param != nil && p.Param.Value == "0" && p.Exp != nil && p.Exp.Op == syntax.RemLargePrefix && p.Exp.Word.Lit() == "*/" {
				out.WriteString(filepath.Base(script.val)) // ${0##*/}
				continue
			}
			if !shellcmd.LauncherParam(p) || p.Param == nil {
				unknown()
				continue
			}
			key := p.Param.Value
			if key == "HOME" {
				if !s.homeModified && s.home != "" {
					if !quoted && !assignment && strings.ContainsAny(s.home, " \t\n*?[") {
						exact = false
					}
					out.WriteString(s.home)
				} else {
					unknown()
				}
				continue
			}
			if v, ok := s.vars[key]; ok && v.exact {
				if !quoted && !assignment && strings.ContainsAny(v.val, " \t\n*?[") {
					exact = false
				}
				out.WriteString(v.val)
			} else {
				unknown()
			}
		default:
			// Command substitution, arithmetic expansion, process substitution, etc.
			unknown()
		}
		if out.Len() > s.headSize {
			return "", false, hasGlob
		}
	}
	return out.String(), exact, hasGlob
}

func wordRawText(word *syntax.Word) string {
	var buf bytes.Buffer
	if err := syntax.NewPrinter().Print(&buf, word); err != nil {
		return ""
	}
	return buf.String()
}

func (s *codexASTState) clone() *codexASTState {
	return &codexASTState{
		vars:         maps.Clone(s.vars),
		exported:     maps.Clone(s.exported),
		home:         s.home,
		homeModified: s.homeModified,
		pathModified: s.pathModified,
		headSize:     s.headSize,
		file:         s.file,
		note:         s.note,
	}
}

func (s *codexASTState) applyAssigns(assigns []*syntax.Assign, export bool) (unknown bool) {
	for _, a := range assigns {
		if a.Name == nil && !a.Append && a.Array == nil && a.Index == nil && a.Value != nil {
			if k, v, ok := s.evalEnvWordAssignment(a.Value); ok {
				if k == "HOME" {
					s.homeModified = true
					unknown = true
				}
				if k == "PATH" {
					s.pathModified = true
					unknown = true
				}
				if export {
					s.exported[k] = true
				}
				s.vars[k] = v
				if !v.exact {
					unknown = true
				}
				continue
			}
		}
		if a.Name != nil {
			if a.Name.Value == "HOME" {
				s.homeModified = true
			}
			if a.Name.Value == "PATH" {
				s.pathModified = true
			}
		}
		if a.Name == nil || !syntax.ValidName(a.Name.Value) || a.Append || a.Array != nil || a.Index != nil {
			if a.Name != nil {
				s.vars[a.Name.Value] = codexEvalVal{}
			}
			unknown = true
			continue
		}
		name := a.Name.Value
		if name == "HOME" {
			s.homeModified = true
			unknown = true
		}
		if name == "PATH" {
			s.pathModified = true
			unknown = true
		}
		if export {
			s.exported[name] = true
		}
		if a.Naked {
			if v, ok := s.vars[name]; !ok || !v.exact {
				unknown = true
				if !export { // local X: the script's own, not the environment's
					s.vars[name] = codexEvalVal{}
				}
			}
			continue
		}
		val, exact, _ := s.evalWord(a.Value, true, false)
		s.vars[name] = codexEvalVal{val: val, exact: exact}
		if !exact {
			unknown = true
		}
	}
	return unknown
}

// splitCodexCallPrefix walks leading exec/command/noglob/nocorrect/env prefixes on call.Args
// and returns the index of the target command word, front env overrides, reset flag, and unknown flag.
func (s *codexASTState) splitCodexCallPrefix(words []*syntax.Word) (cmdIdx int, front map[string]codexEvalVal, reset, unknown, ok bool) {
	front = map[string]codexEvalVal{}
	i := 0
	for i < len(words) {
		w := words[i]
		if wordMentionsScriptArgs(w) {
			return -1, nil, false, false, false
		}
		lit, exact, glob := s.evalWord(w, false, false)
		if !exact || glob {
			return i, front, reset, unknown, true
		}
		switch {
		case lit == "exec":
			i++
			// Consume exec options such as -a NAME, -c, -l, or --.
			for i < len(words) {
				opt, optExact, optGlob := s.evalWord(words[i], false, false)
				if !optExact || optGlob || !strings.HasPrefix(opt, "-") || opt == "-" {
					break
				}
				if opt == "--" {
					i++
					break
				}
				if opt == "-c" {
					reset = true
					unknown = true
					s.pathModified = true
				} else if opt == "-a" {
					unknown = true
					i++
					if i >= len(words) {
						return -1, nil, false, false, false
					}
				} else {
					unknown = true
				}
				i++
			}
		case lit == "command", lit == "noglob", lit == "nocorrect":
			i++
			if lit == "command" {
				for i < len(words) {
					opt, optExact, optGlob := s.evalWord(words[i], false, false)
					if !optExact || optGlob || !strings.HasPrefix(opt, "-") || opt == "-" {
						break
					}
					if opt == "--" {
						i++
						break
					}
					if opt == "-v" || opt == "-V" {
						return -1, nil, false, false, false
					}
					unknown = true
					i++
				}
			}
		case filepath.Base(lit) == "env":
			i++
			for i < len(words) {
				if wordMentionsScriptArgs(words[i]) {
					return -1, nil, false, false, false
				}
				ew, ewExact, ewGlob := s.evalWord(words[i], false, false)
				if ewExact && !ewGlob && ew == "--" {
					i++
					break
				}
				if ewExact && !ewGlob && (ew == "-i" || ew == "-") {
					reset = true
					unknown = true
					s.pathModified = true
					front = map[string]codexEvalVal{}
					i++
					continue
				}
				if ewExact && !ewGlob && (ew == "-u" || ew == "--unset") {
					unknown = true
					i++
					if i >= len(words) {
						return -1, nil, false, false, false
					}
					uname, uExact, _ := s.evalWord(words[i], false, false)
					if !uExact {
						return -1, nil, false, false, false
					}
					if uname == "HOME" {
						s.homeModified = true
					}
					if uname == "PATH" {
						s.pathModified = true
					}
					delete(s.exported, uname)
					delete(front, uname)
					i++
					continue
				}
				if ewExact && !ewGlob && strings.HasPrefix(ew, "-") {
					unknown = true
					i++
					continue
				}
				if k, v, isAssign := s.evalEnvWordAssignment(words[i]); isAssign {
					if k == "HOME" {
						s.homeModified = true
						unknown = true
					}
					if k == "PATH" {
						s.pathModified = true
						unknown = true
					}
					front[k] = v
					if !v.exact {
						unknown = true
					}
					i++
					continue
				}
				if ewExact && !ewGlob {
					if k, val, hasEq := strings.Cut(ew, "="); hasEq && syntax.ValidName(k) {
						if k == "HOME" {
							s.homeModified = true
							unknown = true
						}
						if k == "PATH" {
							s.pathModified = true
							unknown = true
						}
						front[k] = codexEvalVal{val: val, exact: true}
						i++
						continue
					}
				}
				if !ewExact {
					unknown = true
				}
				break
			}
		default:
			return i, front, reset, unknown, true
		}
	}
	return -1, nil, false, false, false
}

// evalEnvWordAssignment evaluates an `env KEY=VALUE` argument word (including fully quoted forms
// such as `"CODEX_HOME=$HOME/other"` or `'CODEX_HOME=$HOME/other'`) while preserving quoting and
// expansion provenance on VALUE.
func (s *codexASTState) evalEnvWordAssignment(word *syntax.Word) (key string, val codexEvalVal, ok bool) {
	if word == nil || len(word.Parts) == 0 {
		return "", codexEvalVal{}, false
	}
	var keyBuf strings.Builder
	for idx, part := range word.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			if k, after, hasEq := strings.Cut(p.Value, "="); hasEq {
				litKey, glob := unescapeUnquotedLit(k)
				if glob {
					return "", codexEvalVal{}, false
				}
				keyBuf.WriteString(litKey)
				key = keyBuf.String()
				if !syntax.ValidName(key) {
					return "", codexEvalVal{}, false
				}
				valParts := make([]syntax.WordPart, 0, len(word.Parts)-idx)
				if after != "" {
					valParts = append(valParts, &syntax.Lit{Value: after})
				}
				valParts = append(valParts, word.Parts[idx+1:]...)
				v, exact, _ := s.evalWord(&syntax.Word{Parts: valParts}, true, false)
				return key, codexEvalVal{val: v, exact: exact}, true
			}
			lit, glob := unescapeUnquotedLit(p.Value)
			if glob {
				return "", codexEvalVal{}, false
			}
			keyBuf.WriteString(lit)
		case *syntax.SglQuoted:
			if p.Dollar {
				return "", codexEvalVal{}, false
			}
			if k, after, hasEq := strings.Cut(p.Value, "="); hasEq {
				keyBuf.WriteString(k)
				key = keyBuf.String()
				if !syntax.ValidName(key) {
					return "", codexEvalVal{}, false
				}
				valParts := make([]syntax.WordPart, 0, len(word.Parts)-idx)
				if after != "" {
					valParts = append(valParts, &syntax.SglQuoted{Value: after})
				}
				valParts = append(valParts, word.Parts[idx+1:]...)
				v, exact, _ := s.evalWord(&syntax.Word{Parts: valParts}, true, false)
				return key, codexEvalVal{val: v, exact: exact}, true
			}
			keyBuf.WriteString(p.Value)
		case *syntax.DblQuoted:
			if p.Dollar {
				return "", codexEvalVal{}, false
			}
			for j, sub := range p.Parts {
				subLit, isLit := sub.(*syntax.Lit)
				if !isLit {
					return "", codexEvalVal{}, false
				}
				raw := unescapeDblQuotedLit(subLit.Value)
				if k, _, hasEq := strings.Cut(raw, "="); hasEq {
					keyBuf.WriteString(k)
					key = keyBuf.String()
					if !syntax.ValidName(key) {
						return "", codexEvalVal{}, false
					}
					_, rawAfter, _ := strings.Cut(subLit.Value, "=")
					dblParts := make([]syntax.WordPart, 0, len(p.Parts)-j)
					if rawAfter != "" {
						dblParts = append(dblParts, &syntax.Lit{Value: rawAfter})
					}
					dblParts = append(dblParts, p.Parts[j+1:]...)
					valParts := make([]syntax.WordPart, 0, len(word.Parts)-idx)
					if len(dblParts) > 0 {
						valParts = append(valParts, &syntax.DblQuoted{Parts: dblParts})
					}
					valParts = append(valParts, word.Parts[idx+1:]...)
					v, exact, _ := s.evalWord(&syntax.Word{Parts: valParts}, true, false)
					return key, codexEvalVal{val: v, exact: exact}, true
				}
				keyBuf.WriteString(raw)
			}
		default:
			return "", codexEvalVal{}, false
		}
	}
	return "", codexEvalVal{}, false
}

func codexArgWordsHasRemote(s *codexASTState, argWords []*syntax.Word) bool {
	for _, w := range argWords {
		if isPureScriptArgsWord(w) {
			continue
		}
		v, exact, _ := s.evalWord(w, false, false)
		if !exact {
			v = wordRawText(w)
		}
		if IsCodexRemoteFlag(v) {
			return true
		}
	}
	return false
}

// ParseCodexScript parses a PATH wrapper script targeting Codex using the shell AST
// without executing it. It handles both direct Codex wrappers and thin forwarded helper
// scripts, preserving word quoting/expansion provenance ($HOME is expanded only when
// unquoted or double-quoted) and enforcing strict single trailing double-quoted "$@".
func ParseCodexScript(
	path, head, home string,
	readHead func(string) (string, error),
	maxSize int64,
	headSize int,
) (program, helperPath string, env map[string]string, args []string, envUnknown, branch, hasRemote, ok bool) {
	if target := PnpmCodexTarget(path); target != "" { // the same as `exec <codex.js> "$@"`
		return target, "", map[string]string{}, []string{"$@"}, false, false, false, true
	}
	// Thin forwarded helper wrapper (`exec /abs/helper arg "$@"`) targeting Codex.
	if agent, prog, helper, _, fenv, fargs, fUnknown, fRemote, fOK := ParseForwardedWrapper(path, head, home, readHead, nil, maxSize, headSize); fOK && agent == "codex" {
		return prog, helper, fenv, fargs, fUnknown, false, fRemote, true
	}
	stmts := codexShellStatements(head, false)
	if len(stmts) == 0 {
		return "", "", nil, nil, false, false, false, false
	}
	state := &codexASTState{
		vars:     map[string]codexEvalVal{},
		exported: map[string]bool{},
		home:     home,
		headSize: headSize,
	}
	varsUnknown := false
	for _, stmt := range stmts[:len(stmts)-1] {
		if stmt.Background || stmt.Coprocess || stmt.Negated || len(stmt.Redirs) != 0 {
			envUnknown = true
			varsUnknown = true
			continue
		}
		switch c := stmt.Cmd.(type) {
		case *syntax.DeclClause:
			if c.Variant != nil && c.Variant.Value == "export" {
				if state.applyAssigns(c.Args, true) {
					envUnknown = true
				}
			} else {
				envUnknown = true
				varsUnknown = true
			}
		case *syntax.CallExpr:
			if len(c.Args) == 0 {
				if state.applyAssigns(c.Assigns, false) {
					envUnknown = true
				}
				continue
			}
			first, firstExact, _ := state.evalWord(c.Args[0], false, false)
			if !firstExact {
				envUnknown = true
				varsUnknown = true
				continue
			}
			switch first {
			case "exit":
				return "", "", nil, nil, false, false, false, false
			case "exec":
				// An unconditional earlier exec replaces the process before the final statement.
				return "", "", nil, nil, false, false, false, false
			case "unset":
				envUnknown = true
				for _, arg := range c.Args[1:] {
					name, nameExact, _ := state.evalWord(arg, false, false)
					if !nameExact || name == "HOME" {
						state.homeModified = true
						varsUnknown = true
					}
					if !nameExact || name == "PATH" {
						state.pathModified = true
						varsUnknown = true
					}
					if nameExact {
						delete(state.vars, name)
						delete(state.exported, name)
					}
				}
			case "set":
				words := make([]string, len(c.Args))
				safe := true
				for i, arg := range c.Args {
					v, exact, _ := state.evalWord(arg, false, false)
					if !exact {
						safe = false
						break
					}
					words[i] = v
				}
				if safe && IsSafeWrapperSetCommand(words) {
					continue
				}
				if slices.Contains(words[1:], "--") {
					return "", "", nil, nil, false, false, false, false
				}
				envUnknown = true
			case ".", "source", "eval":
				envUnknown = true
				varsUnknown = true
			default:
				if first != "codex" && !filepath.IsAbs(first) && filepath.Base(first) == "codex" {
					return "", "", nil, nil, false, false, false, false
				}
				envUnknown = true
			}
		case *syntax.IfClause, *syntax.CaseClause, *syntax.WhileClause, *syntax.ForClause:
			envUnknown = true
			varsUnknown = true
			branch = true
		default:
			envUnknown = true
			varsUnknown = true
		}
	}

	last := stmts[len(stmts)-1]
	if last.Background || last.Coprocess || last.Negated || len(last.Redirs) != 0 {
		return "", "", nil, nil, false, false, false, false
	}
	call, isCall := last.Cmd.(*syntax.CallExpr)
	if !isCall || len(call.Args) == 0 {
		return "", "", nil, nil, false, false, false, false
	}
	cmdIdx, front, reset, prefixUnknown, prefixOK := state.splitCodexCallPrefix(call.Args)
	if !prefixOK || cmdIdx < 0 || cmdIdx >= len(call.Args) {
		return "", "", nil, nil, false, false, false, false
	}
	cmdVal, cmdExact, cmdGlob := state.evalWord(call.Args[cmdIdx], false, false)
	if !cmdExact || cmdGlob || filepath.Base(cmdVal) != "codex" {
		return "", "", nil, nil, false, false, false, false
	}
	argWords := call.Args[cmdIdx+1:]
	hasRemote = codexArgWordsHasRemote(state, argWords)
	if cmdVal != "codex" && !filepath.IsAbs(cmdVal) {
		// Relative paths such as ./codex or ../codex depend on runtime cwd; reject fail-closed.
		return "", "", nil, nil, false, false, hasRemote, false
	}
	if !ValidateCodexCallForwarding(argWords) {
		return "", "", nil, nil, false, false, hasRemote, false
	}
	// Evaluate fixed arguments before the trailing "$@".
	args = make([]string, 0, len(argWords))
	fixedUnknown := false
	for i, w := range argWords[:len(argWords)-1] {
		v, exact, glob := state.evalWord(w, false, false)
		if glob {
			return "", "", nil, nil, false, false, hasRemote, false
		}
		if !exact {
			// A dynamic flag name is rejected fail-closed; a dynamic option value stays unguessed and marks envUnknown.
			if i == 0 || !codexWrapperValueFlags[args[len(args)-1]] {
				return "", "", nil, nil, false, false, hasRemote, false
			}
			raw := wordRawText(w)
			if raw == "" {
				return "", "", nil, nil, false, false, hasRemote, false
			}
			v = raw
			fixedUnknown = true
		}
		args = append(args, v)
	}
	args = append(args, "$@")
	if !FixedCodexWrapperArgs(args) {
		return "", "", nil, nil, false, false, hasRemote, false
	}

	// Evaluate call-leading assignments (A=1 B=2 exec codex ...).
	callFront := map[string]codexEvalVal{}
	callPathModified := false
	for _, a := range call.Assigns {
		if a.Name != nil && a.Name.Value == "PATH" {
			callPathModified = true
		}
		if a.Name == nil || !syntax.ValidName(a.Name.Value) || a.Append || a.Array != nil || a.Index != nil {
			envUnknown = true
			continue
		}
		v, exact, _ := state.evalWord(a.Value, true, false)
		callFront[a.Name.Value] = codexEvalVal{val: v, exact: exact}
		if !exact || a.Name.Value == "HOME" || a.Name.Value == "PATH" {
			envUnknown = true
		}
	}

	env = map[string]string{}
	if !reset {
		for k := range state.exported {
			if v, known := state.vars[k]; known && v.exact {
				env[k] = v.val
			} else {
				envUnknown = true
			}
		}
	}
	for k, v := range callFront {
		if v.exact {
			env[k] = v.val
		} else {
			delete(env, k)
			envUnknown = true
		}
	}
	for k, v := range front {
		if v.exact {
			env[k] = v.val
		} else {
			delete(env, k)
			envUnknown = true
		}
	}
	if _, setsHome := env["HOME"]; setsHome {
		envUnknown = true
	}
	_, setsPath := env["PATH"]
	if state.pathModified || callPathModified || setsPath {
		envUnknown = true
		if cmdVal == "codex" {
			// Bare codex lookup under a script-modified PATH resolves to a different executable than host PATH.
			return "", "", nil, nil, true, branch, hasRemote, false
		}
	}
	// A relative CODEX_HOME (including literal single-quoted '$HOME/...' or escaped '\$HOME/...')
	// depends on runtime cwd; keep its literal value in env while failing closed via envUnknown.
	if ch, hasCH := env["CODEX_HOME"]; hasCH && ch != "" && !filepath.IsAbs(ch) {
		envUnknown = true
	}
	if varsUnknown || prefixUnknown || fixedUnknown || reset {
		envUnknown = true
	}
	if filepath.IsAbs(cmdVal) {
		program = cmdVal
	}
	if _, auditRemote, _, _ := CodexScriptStaticAudit(path, head, home, readHead, maxSize, headSize); auditRemote {
		return "", "", nil, nil, false, false, true, false
	}
	return program, "", env, args, envUnknown, branch, hasRemote, true
}

// CodexScriptHasRemote statically reports whether a script (or its forwarded helper)
// invokes codex with a --remote flag, even when discovery rejects the wrapper.
func CodexScriptHasRemote(
	path, head, home string,
	readHead func(string) (string, error),
	maxSize int64,
	headSize int,
) bool {
	if _, _, _, _, _, _, hasRemote, _ := ParseCodexScript(path, head, home, readHead, maxSize, headSize); hasRemote {
		return true
	}
	// Check forwarded helper target even if its args fail FixedCodexWrapperArgs due to --remote.
	if target := forwardedWrapperHelperPath(path, head, home); target != "" && readHead != nil {
		if st, err := os.Stat(target); err == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0 && st.Size() <= maxSize {
			if helperHead, err := readHead(target); err == nil {
				if _, _, _, _, _, _, hasRemote, _ := ParseCodexScript(target, helperHead, home, nil, maxSize, headSize); hasRemote {
					return true
				}
			}
		}
	}
	return false
}

// forwardedWrapperHelperPath returns the resolved absolute helper script path for a thin
// `exec /abs/helper ... "$@"` wrapper, or "" if head is not a thin forwarded wrapper.
func forwardedWrapperHelperPath(path, head, home string) string {
	if !strings.Contains(head, "exec") || !strings.Contains(head, "@") || !filepath.IsAbs(path) {
		return ""
	}
	stmts := launcherShellStatements(head)
	if len(stmts) != 1 {
		return ""
	}
	call := launcherSimpleCall(stmts[0])
	if call == nil || len(call.Args) < 3 || call.Args[0].Lit() != "exec" || shellcmd.LauncherQuotedParam(call.Args[len(call.Args)-1]) != "@" {
		return ""
	}
	shell := forwardedScriptState{vars: map[string]string{"0": path, "HOME": home}, headSize: 16 << 10}
	target, ok := shell.word(call.Args[1], false, false)
	if !ok || !filepath.IsAbs(target) || filepath.Base(target) == "claude" || filepath.Base(target) == "codex" {
		return ""
	}
	return target
}

// ScriptProbeFingerprint computes a content-based fingerprint for a static PATH script and
// any forwarded helper script it references. In-place edits, symlink retargeting, deletions,
// and helper edits all change the fingerprint immediately.
func ScriptProbeFingerprint(
	path, home string,
	readHead func(string) (string, error),
	maxSize int64,
) string {
	if path == "" {
		return ""
	}
	h := sha256.New()
	hashFile := func(label, p string) string {
		fmt.Fprintf(h, "%s:%s\x00", label, p)
		if real, err := filepath.EvalSymlinks(p); err == nil {
			fmt.Fprintf(h, "real:%s\x00", real)
		}
		st, err := os.Stat(p)
		if err != nil {
			fmt.Fprintf(h, "stat-err:%v\x00", err)
			return ""
		}
		fmt.Fprintf(h, "mode:%o:size:%d:mtime:%d\x00", st.Mode(), st.Size(), st.ModTime().UnixNano())
		if !st.Mode().IsRegular() || st.Mode()&0o111 == 0 || st.Size() > maxSize {
			h.Write([]byte("ineligible\x00"))
			return ""
		}
		if readHead == nil {
			return ""
		}
		head, err := readHead(p)
		if err != nil {
			fmt.Fprintf(h, "head-err:%v\x00", err)
			return ""
		}
		h.Write([]byte("head:"))
		h.Write([]byte(head))
		h.Write([]byte{0})
		return head
	}
	head := hashFile("script", path)
	if helper := forwardedWrapperHelperPath(path, head, home); helper != "" {
		_ = hashFile("helper", helper)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// CloneEnvMap returns a shallow copy of env (or an empty map when env is nil).
func CloneEnvMap(env map[string]string) map[string]string {
	if len(env) == 0 {
		return map[string]string{}
	}
	return maps.Clone(env)
}

func isSafeAuditSetupCmd(cmd string) bool {
	switch cmd {
	case ":", "true", "false", "mkdir", "touch", "echo", "test", "[", "shift":
		return true
	}
	return false
}

// CodexScriptStaticAudit inspects a shell script AST (and any forwarded/chained helper
// scripts up to depth 4) sequentially with variable tracking for security-relevant Codex
// properties even when discovery rejects the script:
//   - readonlyConflict: explicit or dangling permission/sandbox/config flags before or after "$@"
//   - hasRemote: --remote or --remote-auth-token-env (and = forms), including non-final or variable-indirected calls
//   - setsHome: any CODEX_HOME or HOME assignment (including fully quoted env/export forms)
//   - unverified: any call, dynamic command/argument, control-flow branch, or unparseable script
//     that cannot be statically verified safe (callers treat unverified as fail-closed).
func CodexScriptStaticAudit(
	path, head, home string,
	readHead func(string) (string, error),
	maxSize int64,
	headSize int,
) (readonlyConflict, hasRemote, setsHome, unverified bool) {
	return codexScriptStaticAuditWithCLI(path, head, home, readHead, maxSize, headSize, nil, nil)
}

// codexScriptStaticAuditWithCLI also gives note, unless it is nil, every reason that rules a script out for all
// sessions and its place (CodexWrapperRefusal, which then ignores unverified).
func codexScriptStaticAuditWithCLI(
	path, head, home string,
	readHead func(string) (string, error),
	maxSize int64,
	headSize int,
	isCLI func(string) bool,
	note func(reason, where string),
) (readonlyConflict, hasRemote, setsHome, unverified bool) {
	seen := map[string]bool{}
	if path != "" {
		seen[filepath.Clean(path)] = true
	}
	type audited struct {
		file         string
		pathModified bool
	}
	done := map[audited]bool{} // a script two branches call is read once
	// unread: the audit did not read target. A program that is no script, or is not there, has nothing to read.
	unread := func(target string) {
		unverified = true
		if note == nil || isCLI(target) {
			return
		}
		if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
			note(CodexWrapperUnreadable, target)
		}
	}

	var auditFile func(target string, depth int, inheritedPathModified bool)
	var auditAbsCodexTarget func(target string, depth int, inheritedPathModified bool)
	var auditStmts func(stmts []*syntax.Stmt, state *codexASTState, depth int)

	mergeBranchMutations := func(parent, child *codexASTState) {
		if child.homeModified {
			parent.homeModified = true
		}
		if child.pathModified {
			parent.pathModified = true
		}
		for k, cv := range child.vars {
			pv, existed := parent.vars[k]
			if !existed || pv != cv {
				parent.vars[k] = codexEvalVal{val: cv.val, exact: false}
			}
		}
		for k := range parent.vars {
			if _, ok := child.vars[k]; !ok {
				parent.vars[k] = codexEvalVal{exact: false}
			}
		}
	}

	checkAssignHome := func(a *syntax.Assign, st *codexASTState) {
		if a.Name != nil && (a.Name.Value == "CODEX_HOME" || a.Name.Value == "HOME") {
			setsHome = true
		}
		if a.Name == nil && a.Value != nil {
			if k, _, ok := st.evalEnvWordAssignment(a.Value); ok && (k == "CODEX_HOME" || k == "HOME") {
				setsHome = true
			}
		}
	}

	auditWordListForFlags := func(st *codexASTState, words []*syntax.Word) {
		var rawArgs []string
		for _, w := range words {
			if isPureScriptArgsWord(w) {
				rawArgs = append(rawArgs, "$@")
				continue
			}
			if wordMentionsScriptArgs(w) {
				unverified = true
				raw := wordRawText(w)
				if IsCodexRemoteFlag(raw) {
					hasRemote = true
				}
				rawArgs = append(rawArgs, raw)
				continue
			}
			v, exact, glob := st.evalWord(w, false, false)
			if !exact || glob {
				unverified = true
				v = wordRawText(w)
			}
			if IsCodexRemoteFlag(v) {
				hasRemote = true
			}
			rawArgs = append(rawArgs, v)
		}
		if CodexReadonlyConflict(rawArgs) {
			readonlyConflict = true
		}
	}

	auditCmd := func(cmd syntax.Command, state *codexASTState, depth int) {
		if cmd == nil {
			return
		}
		switch c := cmd.(type) {
		case *syntax.DeclClause:
			variant := ""
			if c.Variant != nil {
				variant = c.Variant.Value
			}
			for _, a := range c.Args {
				checkAssignHome(a, state)
			}
			switch variant {
			case "export", "local", "readonly", "declare", "typeset":
				if state.applyAssigns(c.Args, variant == "export") {
					// Unknown value on a non-home variable stays tracked with exact=false;
					// any call that later references it will mark unverified.
					for _, a := range c.Args {
						if a.Name == nil && a.Value != nil {
							if _, _, ok := state.evalEnvWordAssignment(a.Value); !ok {
								unverified = true
								state.forget()
							}
						}
					}
				}
			default:
				unverified = true
				state.forget()
			}
		case *syntax.CallExpr:
			for _, a := range c.Assigns {
				checkAssignHome(a, state)
			}
			if len(c.Args) == 0 {
				state.applyAssigns(c.Assigns, false)
				return
			}
			callState := state.clone()
			if len(c.Assigns) > 0 {
				callState.applyAssigns(c.Assigns, false)
			}
			if note != nil {
				state.noteCall(c, depth, callState.pathModified)
			}
			if name, _, _ := state.evalWord(c.Args[0], false, false); !filepath.IsAbs(name) && !isSafeAuditSetupCmd(name) && name != "set" && name != "cd" {
				defer state.forget() // a builtin or a function
			}
			for _, w := range c.Args {
				if k, _, ok := callState.evalEnvWordAssignment(w); ok && (k == "CODEX_HOME" || k == "HOME") {
					setsHome = true
				}
			}
			first, firstExact, firstGlob := callState.evalWord(c.Args[0], false, false)
			if firstExact && !firstGlob {
				switch first {
				case "unset":
					for _, arg := range c.Args[1:] {
						name, nameExact, _ := callState.evalWord(arg, false, false)
						if !nameExact {
							unverified = true
							state.homeModified = true
							state.pathModified = true
							setsHome = true
							continue
						}
						if name == "HOME" || name == "CODEX_HOME" {
							state.homeModified = true
							setsHome = true
						}
						if name == "PATH" {
							state.pathModified = true
						}
						delete(state.vars, name)
						delete(state.exported, name)
					}
					return
				case "set":
					words := make([]string, len(c.Args))
					safe := true
					for i, arg := range c.Args {
						v, exact, _ := callState.evalWord(arg, false, false)
						if !exact {
							safe = false
							break
						}
						words[i] = v
					}
					if !safe || !IsSafeWrapperSetCommand(words) {
						unverified = true
					}
					return
				case ".", "source", "eval":
					unverified = true
					return
				}
			}
			idx, front, reset, prefixUnknown, prefixOK := callState.splitCodexCallPrefix(c.Args)
			for k := range front {
				if k == "CODEX_HOME" || k == "HOME" {
					setsHome = true
				}
				if k == "PATH" {
					callState.pathModified = true
				}
			}
			if reset || prefixUnknown || !prefixOK || idx < 0 || idx >= len(c.Args) {
				unverified = true
				if idx >= 0 && idx < len(c.Args) {
					auditWordListForFlags(callState, c.Args[idx+1:])
				}
				return
			}
			cmdVal, cmdExact, cmdGlob := callState.evalWord(c.Args[idx], false, false)
			if !cmdExact || cmdGlob {
				unverified = true
				auditWordListForFlags(callState, c.Args[idx+1:])
				return
			}
			if filepath.Base(cmdVal) == "codex" {
				auditWordListForFlags(callState, c.Args[idx+1:])
				if cmdVal == "codex" {
					if callState.pathModified {
						unverified = true
					}
					return
				}
				if !filepath.IsAbs(cmdVal) {
					// Relative paths such as ./codex or ../codex depend on runtime cwd; fail closed.
					unverified = true
					return
				}
				auditAbsCodexTarget(cmdVal, depth+1, callState.pathModified)
				return
			}
			if isSafeAuditSetupCmd(cmdVal) {
				for _, arg := range c.Args[idx+1:] {
					if !launcherReadOnlyWord(arg) {
						unverified = true
						break
					}
				}
				return
			}
			if filepath.IsAbs(cmdVal) && readHead != nil && depth < 4 {
				if st, err := os.Stat(cmdVal); err == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0 && st.Size() <= maxSize {
					if nextHead, err := readHead(cmdVal); err == nil && len(codexShellStatements(nextHead, note != nil)) > 0 {
						auditFile(cmdVal, depth+1, callState.pathModified)
						return
					}
				}
			}
			unverified = true
			if filepath.IsAbs(cmdVal) {
				unread(cmdVal)
			}
		case *syntax.IfClause:
			unverified = true
			for cur := c; cur != nil; cur = cur.Else {
				condState := state.clone()
				auditStmts(cur.Cond, condState, depth)
				mergeBranchMutations(state, condState)
				thenState := state.clone()
				auditStmts(cur.Then, thenState, depth)
				mergeBranchMutations(state, thenState)
			}
		case *syntax.BinaryCmd:
			unverified = true
			if c.X != nil {
				auditStmts([]*syntax.Stmt{c.X}, state, depth)
			}
			if c.Y != nil {
				yState := state.clone()
				auditStmts([]*syntax.Stmt{c.Y}, yState, depth)
				mergeBranchMutations(state, yState)
			}
		case *syntax.Block:
			unverified = true
			bState := state.clone()
			auditStmts(c.Stmts, bState, depth)
			mergeBranchMutations(state, bState)
		case *syntax.Subshell:
			unverified = true
			sState := state.clone()
			auditStmts(c.Stmts, sState, depth)
		case *syntax.WhileClause:
			unverified = true
			wState := state.clone()
			wState.forget()
			auditStmts(c.Cond, wState, depth)
			auditStmts(c.Do, wState, depth)
			mergeBranchMutations(state, wState)
		case *syntax.ForClause:
			unverified = true
			fState := state.clone()
			fState.forget()
			auditStmts(c.Do, fState, depth)
			mergeBranchMutations(state, fState)
		case *syntax.CaseClause:
			unverified = true
			for _, item := range c.Items {
				cState := state.clone()
				auditStmts(item.Stmts, cState, depth)
				mergeBranchMutations(state, cState)
			}
		case *syntax.FuncDecl:
			unverified = true
			if c.Body != nil {
				fnState := state.clone()
				fnState.forget()
				auditStmts([]*syntax.Stmt{c.Body}, fnState, depth)
				state.pathModified = state.pathModified || fnState.pathModified
			}
		case *syntax.TestClause, *syntax.ArithmCmd, *syntax.LetClause:
			unverified = true
		default:
			unverified = true
			state.refuse(CodexWrapperArguments, c)
		}
	}

	auditStmts = func(stmts []*syntax.Stmt, state *codexASTState, depth int) {
		for _, stmt := range stmts {
			if stmt == nil {
				continue
			}
			if stmt.Background || stmt.Coprocess || stmt.Negated || len(stmt.Redirs) != 0 {
				unverified = true
			}
			auditCmd(stmt.Cmd, state, depth)
		}
	}

	auditHead := func(file, src string, depth int, inheritedPathModified bool) {
		stmts := codexShellStatements(src, note != nil)
		if len(stmts) == 0 {
			unread(file)
			return
		}
		state := &codexASTState{
			vars:         map[string]codexEvalVal{},
			exported:     map[string]bool{},
			home:         home,
			pathModified: inheritedPathModified,
			headSize:     headSize,
			file:         file,
			note:         note,
		}
		if note != nil {
			state.vars["0"] = codexEvalVal{val: file, exact: true}
		}
		auditStmts(stmts, state, depth)
	}

	auditFile = func(target string, depth int, inheritedPathModified bool) {
		clean := filepath.Clean(target)
		call := audited{clean, inheritedPathModified}
		if done[call] {
			unverified = true
			return
		}
		defer func() { done[call] = true }()
		if seen[clean] {
			unread(clean)
			return
		}
		seen[clean] = true
		if readHead == nil || depth > 4 {
			unread(clean)
			return
		}
		st, err := os.Stat(clean)
		if err != nil || !st.Mode().IsRegular() || st.Mode()&0o111 == 0 || st.Size() > maxSize {
			unread(clean)
			return
		}
		if st.Size() > int64(headSize) {
			unverified = true
		}
		nextHead, err := readHead(clean)
		if err != nil {
			unread(clean)
			return
		}
		auditHead(clean, nextHead, depth, inheritedPathModified)
	}

	auditAbsCodexTarget = func(target string, depth int, inheritedPathModified bool) {
		if isCLI != nil && isCLI(target) {
			return
		}
		if readHead == nil {
			if isCLI != nil {
				unverified = true
			}
			return
		}
		if depth > 4 {
			unread(target)
			return
		}
		st, err := os.Stat(target)
		if err != nil || !st.Mode().IsRegular() || st.Mode()&0o111 == 0 {
			unread(target)
			return
		}
		if st.Size() > maxSize {
			if isCLI != nil {
				unread(target)
			}
			return
		}
		nextHead, err := readHead(target)
		if err != nil {
			if isCLI != nil || err.Error() != "not a script" {
				unread(target)
			}
			return
		}
		if len(codexShellStatements(nextHead, note != nil)) == 0 {
			unread(target)
			return
		}
		auditFile(target, depth, inheritedPathModified)
	}

	if agent, fprog, fhelper, _, fenv, fargs, fUnknown, fRemote, fOK := ParseForwardedWrapper(path, head, home, readHead, nil, maxSize, headSize); fOK && agent == "codex" {
		if fenv["CODEX_HOME"] != "" || fenv["HOME"] != "" {
			setsHome = true
		}
		if CodexReadonlyConflict(fargs) {
			readonlyConflict = true
		}
		if fRemote {
			hasRemote = true
		}
		if fUnknown {
			unverified = true
		}
		if fhelper != "" {
			seen[filepath.Clean(fhelper)] = true
		}
		if filepath.IsAbs(fprog) {
			auditAbsCodexTarget(fprog, 1, false)
		} else if fprog != "" {
			unverified = true
		}
		return readonlyConflict, hasRemote, setsHome, unverified
	}

	auditHead(path, head, 0, false)
	if target := forwardedWrapperHelperPath(path, head, home); target != "" && !seen[filepath.Clean(target)] {
		auditFile(target, 1, false)
	}
	return readonlyConflict, hasRemote, setsHome, unverified
}

// PeelCodexWrapperChain audits and strips up to 4 layers of Codex PATH wrapper scripts
// until reaching a verified Codex CLI executable accepted by isCLI. Unaudited scripts,
// unknown environments, relative CODEX_HOME overrides, remote wrappers, permission/sandbox
// conflicts (including --dangerously-bypass-approvals-and-sandbox / --yolo), and loops fail closed.
func PeelCodexWrapperChain(
	bin, pathVar, dir, home string,
	env map[string]string,
	launchArgs, seen []string,
	isCLI func(string) bool,
	probeScript func(path, home string) (agent, program string, senv map[string]string, sargs []string, envUnknown, hasRemote, ok bool),
) (finalBin string, finalArgs []string, finalEnv map[string]string, missing, refused bool) {
	if CodexReadonlyConflict(launchArgs) {
		return "", nil, nil, false, true
	}
	finalArgs = append([]string(nil), launchArgs...)
	finalEnv = CloneEnvMap(env)
	for depth := 0; depth < 4; depth++ {
		if bin == "" {
			return "", nil, nil, true, false
		}
		if isCLI(bin) {
			return bin, finalArgs, finalEnv, false, false
		}
		if SameAnyFile(bin, seen) {
			return "", nil, nil, false, true
		}
		agent, prog, senv, sargs, envUnknown, hasRemote, ok := probeScript(bin, home)
		if !ok || agent != "codex" || envUnknown || hasRemote || CodexReadonlyConflict(sargs) {
			return "", nil, nil, false, true
		}
		if prog != "" && !filepath.IsAbs(prog) {
			return "", nil, nil, false, true
		}
		if _, setsPath := senv["PATH"]; setsPath {
			return "", nil, nil, false, true
		}
		if ch := senv["CODEX_HOME"]; ch != "" && !filepath.IsAbs(ch) {
			return "", nil, nil, false, true
		}
		maps.Copy(finalEnv, senv)
		finalArgs = append(append([]string(nil), sargs...), finalArgs...)
		seen = append(seen, bin)
		if filepath.IsAbs(prog) {
			bin = prog
		} else {
			bin = ResolveNextCodexOnPath(pathVar, dir, seen)
		}
	}
	return "", nil, nil, false, true
}

// CodexWrapperChainSafeForDefaultHome reports whether wrapperPath (already verified on layer 0)
// resolves within 4 layers to a verified native Codex CLI accepted by isCLI without any layer
// overriding CODEX_HOME, passing --remote, modifying PATH, using a relative target, or having
// an unknown environment.
func CodexWrapperChainSafeForDefaultHome(
	wrapperPath, prog, pathVar, home string,
	isCLI func(string) bool,
	probeScript func(path, home string) (agent, program string, senv map[string]string, sargs []string, envUnknown, hasRemote, ok bool),
) bool {
	if prog != "" && !filepath.IsAbs(prog) {
		return false
	}
	if agent, _, senv, _, envUnknown, hasRemote, ok := probeScript(wrapperPath, home); !ok || agent != "codex" || envUnknown || senv["CODEX_HOME"] != "" || hasRemote {
		return false
	} else if _, setsPath := senv["PATH"]; setsPath {
		return false
	}
	seen := []string{wrapperPath}
	cand := prog
	if cand == "" {
		cand = ResolveNextCodexOnPath(pathVar, "", seen)
	}
	for depth := 0; depth < 4 && cand != ""; depth++ {
		if isCLI(cand) {
			return true
		}
		if SameAnyFile(cand, seen) {
			return false
		}
		agent, nextProg, senv, _, envUnknown, hasRemote, ok := probeScript(cand, home)
		if !ok || agent != "codex" || envUnknown || senv["CODEX_HOME"] != "" || hasRemote {
			return false
		}
		if nextProg != "" && !filepath.IsAbs(nextProg) {
			return false
		}
		if _, setsPath := senv["PATH"]; setsPath {
			return false
		}
		seen = append(seen, cand)
		if filepath.IsAbs(nextProg) {
			cand = nextProg
		} else {
			cand = ResolveNextCodexOnPath(pathVar, "", seen)
		}
	}
	return false
}

// ResolveCanonicalCodexResumeTarget resolves a verified native Codex binary behind a
// canonical PATH wrapper that overrides CODEX_HOME, sets --remote, or cannot be fully audited.
func ResolveCanonicalCodexResumeTarget(
	wrapperPath, pathVar, home, bundled string,
	isCLI func(string) bool,
	probeScript func(path, home string) (agent, program string, senv map[string]string, sargs []string, envUnknown, hasRemote, ok bool),
) string {
	seen := []string{wrapperPath}
	cand := ""
	if _, prog, senv, _, _, _, ok := probeScript(wrapperPath, home); ok && filepath.IsAbs(prog) && senv["PATH"] == "" {
		cand = prog
	} else {
		cand = ResolveNextCodexOnPath(pathVar, "", seen)
	}
	for depth := 0; depth < 4 && cand != ""; depth++ {
		if isCLI(cand) {
			return cand
		}
		if SameAnyFile(cand, seen) {
			break
		}
		agent, nextProg, senv, _, envUnknown, hasRemote, nok := probeScript(cand, home)
		if !nok || agent != "codex" || envUnknown || senv["CODEX_HOME"] != "" || hasRemote {
			break
		}
		if nextProg != "" && !filepath.IsAbs(nextProg) {
			break
		}
		if _, setsPath := senv["PATH"]; setsPath {
			break
		}
		seen = append(seen, cand)
		if filepath.IsAbs(nextProg) {
			cand = nextProg
		} else {
			cand = ResolveNextCodexOnPath(pathVar, "", seen)
		}
	}
	if bundled != "" && isCLI(bundled) {
		return bundled
	}
	return ""
}

// CanCommitProbeCache reports whether a completed launcher probe may safely be written back
// into probeCache without endorsing stale results with a newer file fingerprint or overwriting
// a concurrent refresh/update.
func CanCommitProbeCache(
	startEpoch, curEpoch, startGen, curGen uint64,
	preFile, startFP, probeFile, probeFP, curFile, nowFP string,
) (boundFP string, ok bool) {
	if curEpoch != startEpoch || curGen != startGen {
		return "", false
	}
	if probeFile == "" {
		if curFile != "" && curFile != preFile {
			return "", false
		}
		return "", true
	}
	if probeFP == "" || nowFP == "" || nowFP != probeFP {
		return "", false
	}
	if preFile != "" && preFile == probeFile && startFP != "" && startFP != probeFP {
		return "", false
	}
	if curFile != "" && curFile != probeFile {
		return "", false
	}
	return probeFP, true
}

// RunCachedProbe coordinates cached launcher probing with generation and content-fingerprint
// validation so stale probe results can never overwrite concurrent refreshes or bind a newer
// file fingerprint to an older probe result.
func RunCachedProbe[T any](
	lock, unlock func(),
	readState func() (epoch, gen uint64, hasAt bool, age time.Duration, cached T, cachedFile, cachedFP string),
	curFileFn func() string,
	fpFn func(string) string,
	runProbe func() (val T, probeFile, probeFP string, err error),
	commit func(val T, probeFile, boundFP string),
	evict func(),
	ttl time.Duration,
) (T, error) {
	curFile := curFileFn()
	startFP := ""
	if curFile != "" {
		startFP = fpFn(curFile)
	}
	lock()
	startEpoch, startGen, hasAt, age, cached, cachedFile, cachedFP := readState()
	unlock()
	if hasAt && age < ttl {
		if cachedFile == "" && curFile == "" {
			return cached, nil
		}
		target := curFile
		if target == "" {
			target = cachedFile
		}
		if cachedFile != "" && target == cachedFile && cachedFP != "" && fpFn(target) == cachedFP {
			return cached, nil
		}
	}
	val, probeFile, probeFP, err := runProbe()
	if err != nil {
		lock()
		curEpoch, curGen, _, _, _, _, _ := readState()
		if curEpoch == startEpoch && curGen == startGen {
			evict()
		}
		unlock()
		return val, err
	}
	curNow := curFileFn()
	lock()
	curEpoch, curGen, _, _, _, _, _ := readState()
	nowFP := ""
	if probeFile != "" {
		nowFP = fpFn(probeFile)
	}
	if boundFP, ok := CanCommitProbeCache(startEpoch, curEpoch, startGen, curGen, curFile, startFP, probeFile, probeFP, curNow, nowFP); ok {
		commit(val, probeFile, boundFP)
	}
	unlock()
	return val, nil
}

// CodexArgvCommandIndex skips leading KEY=VAL assignments in argv and returns the index
// of the command token, or -1 when argv has no command token.
func CodexArgvCommandIndex(argv []string) int {
	for i, w := range argv {
		if k, _, hasEq := strings.Cut(w, "="); hasEq && syntax.ValidName(k) {
			continue
		}
		return i
	}
	return -1
}

// CodexArgvCommandPath skips leading KEY=VAL assignments in argv and returns the command
// token if it is an absolute path, or "".
func CodexArgvCommandPath(argv []string) string {
	if i := CodexArgvCommandIndex(argv); i >= 0 && filepath.IsAbs(argv[i]) {
		return argv[i]
	}
	return ""
}

// CodexArgvInvokesBareCodex reports whether argv's command token (after leading KEY=VAL
// assignments) is bare "codex", which resolves through PATH.
func CodexArgvInvokesBareCodex(argv []string) bool {
	i := CodexArgvCommandIndex(argv)
	return i >= 0 && argv[i] == "codex"
}

// CodexArgvUsesUnsafeLookup reports whether argv invokes Codex via a cwd-relative path
// (such as ./codex or ../codex) or overrides PATH before invoking bare "codex".
func CodexArgvUsesUnsafeLookup(argv []string) bool {
	i := CodexArgvCommandIndex(argv)
	if i < 0 {
		return false
	}
	cmd := argv[i]
	if cmd != "codex" && !filepath.IsAbs(cmd) && filepath.Base(cmd) == "codex" {
		return true
	}
	if cmd == "codex" {
		for _, kv := range argv[:i] {
			if k, _, ok := strings.Cut(kv, "="); ok && k == "PATH" {
				return true
			}
		}
	}
	return false
}

// CodexArgvReplaceCommand returns a clone of argv with its command token (after leading
// KEY=VAL assignments) replaced by target, preserving leading assignments and trailing arguments.
func CodexArgvReplaceCommand(argv []string, target string) []string {
	out := slices.Clone(argv)
	if i := CodexArgvCommandIndex(out); i >= 0 {
		out[i] = target
	}
	return out
}

// CodexArgvSplitEnvAndArgs splits argv into leading KEY=VAL assignments, the command token,
// and trailing arguments.
func CodexArgvSplitEnvAndArgs(argv []string) (envAssigns []string, cmd string, args []string) {
	i := CodexArgvCommandIndex(argv)
	if i < 0 {
		return slices.Clone(argv), "", nil
	}
	return slices.Clone(argv[:i]), argv[i], slices.Clone(argv[i+1:])
}

// CodexArgvSkipAssignments returns argv starting from the first non-assignment token.
func CodexArgvSkipAssignments(argv []string) []string {
	if i := CodexArgvCommandIndex(argv); i >= 0 {
		return argv[i:]
	}
	return nil
}

// IsWindowsNativeCodexBin reports whether path has a Windows executable or batch-shim
// extension allowed by model.run before codexStartProgram enforces npm-shim verification.
// PowerShell scripts (.ps1) and extensionless wrappers fail closed.
func IsWindowsNativeCodexBin(path string) bool {
	if path == "" {
		return false
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".exe", ".com", ".cmd", ".bat":
		return true
	default:
		return false
	}
}

func codexWrapperChainReachesBareCodex(
	startPath, nodeBin string,
	isCLI func(string) bool,
	probeProgram func(string) (agent, program string, ok bool),
) (reachesBare, unverified bool) {
	cur := startPath
	var seen []string
	for depth := 0; depth < 4; depth++ {
		if cur == "" || cur == nodeBin || isCLI(cur) {
			return false, false
		}
		if SameAnyFile(cur, seen) {
			return false, true
		}
		seen = append(seen, cur)
		agent, prog, ok := probeProgram(cur)
		if !ok || agent != "codex" {
			return false, depth > 0
		}
		if prog == "" {
			return true, false
		}
		if !filepath.IsAbs(prog) {
			return false, true
		}
		cur = prog
	}
	return false, cur != "" && cur != nodeBin && !isCLI(cur)
}

// CodexScriptRemoteAudit checks whether launcher/argv invokes a Codex wrapper script
// (directly, via absolute path, via bare "codex" on PATH, or via a wrapper chaining to
// bare "codex") that passes remote flags or contains an unverified command invocation.
func CodexScriptRemoteAudit(
	launcher string,
	argv []string,
	nodeBin string,
	isCLI func(string) bool,
	audit func(string) (roConflict, hasRemote, setsHome, unverified bool),
	hasRemoteFn func(string) bool,
	probeProgram func(string) (agent, program string, ok bool),
	cachedScript, canonicalBin string,
) (hasRemote, unverified bool) {
	if CodexArgvUsesUnsafeLookup(argv) {
		unverified = true
	}
	check := func(p string) {
		if p == "" || p == nodeBin || isCLI(p) {
			return
		}
		_, rem, _, unv := audit(p)
		if rem || hasRemoteFn(p) {
			hasRemote = true
		}
		if unv {
			unverified = true
		}
	}
	if cmdPath := CodexArgvCommandPath(argv); cmdPath != "" {
		check(cmdPath)
		if cmdPath != nodeBin && !isCLI(cmdPath) {
			reachesBare, chainUnv := codexWrapperChainReachesBareCodex(cmdPath, nodeBin, isCLI, probeProgram)
			if chainUnv {
				unverified = true
			}
			if reachesBare {
				check(canonicalBin)
			}
		}
		return hasRemote, unverified
	}
	check(cachedScript)
	if launcher == "codex" || CodexArgvInvokesBareCodex(argv) {
		check(canonicalBin)
	}
	return hasRemote, unverified
}

// CodexArgvScriptReadonlyUnsupported reports whether launcher/argv invokes a Codex wrapper
// script (directly, via absolute path, or via bare "codex") that cannot safely accept
// Persona's read-only permission flags.
func CodexArgvScriptReadonlyUnsupported(
	launcher string,
	argv []string,
	nodeBin string,
	isCLI func(string) bool,
	pathUnsupported func(string) bool,
	audit func(string) (roConflict, hasRemote, setsHome, unverified bool),
	probeProgram func(string) (agent, program string, ok bool),
	cachedScript string,
	cachedUnsupported bool,
	canonicalBin string,
) bool {
	if CodexArgvUsesUnsafeLookup(argv) {
		return true
	}
	if cmdPath := CodexArgvCommandPath(argv); cmdPath != "" {
		if cmdPath == nodeBin || isCLI(cmdPath) {
			return false
		}
		if pathUnsupported(cmdPath) {
			return true
		}
		roConflict, hasRemote, _, unverified := audit(cmdPath)
		if roConflict || hasRemote || unverified {
			return true
		}
		reachesBare, chainUnv := codexWrapperChainReachesBareCodex(cmdPath, nodeBin, isCLI, probeProgram)
		if chainUnv {
			return true
		}
		if reachesBare && canonicalBin != "" && !isCLI(canonicalBin) {
			rc, rem, _, unv := audit(canonicalBin)
			return rc || rem || unv
		}
		return false
	}
	if cachedScript != "" && launcher == "codex" && pathUnsupported(cachedScript) {
		return true
	}
	if launcher == "codex" || CodexArgvInvokesBareCodex(argv) {
		if cachedUnsupported {
			return true
		}
		if canonicalBin != "" && !isCLI(canonicalBin) {
			roConflict, hasRemote, _, unverified := audit(canonicalBin)
			return roConflict || hasRemote || unverified
		}
	}
	return false
}

// BuildCodexArchiveDirectArgs rewrites bare "codex" in argv to nativeBin, returning the
// executable path, argument list (<extraArgs...> <sub> <thread>), and environment with
// leading KEY=VAL assignments applied (excluding CODEX_HOME, which the caller pins).
func BuildCodexArchiveDirectArgs(argv []string, nativeBin, sub, thread string, baseEnv []string) (bin string, cmdArgs []string, env []string) {
	envAssigns, resolvedBin, extraArgs := CodexArgvSplitEnvAndArgs(CodexArgvReplaceCommand(argv, nativeBin))
	cmdArgs = append(append([]string(nil), extraArgs...), sub, thread)
	env = slices.Clone(baseEnv)
	for _, kv := range envAssigns {
		k, _, hasEq := strings.Cut(kv, "=")
		if !hasEq || k == "CODEX_HOME" {
			continue
		}
		env = slices.DeleteFunc(env, func(e string) bool {
			ek, _, _ := strings.Cut(e, "=")
			return ek == k
		})
		env = append(env, kv)
	}
	return resolvedBin, cmdArgs, env
}

// DiscoveredShellPath extracts the login shell's original PATH section from launcherScript output.
func DiscoveredShellPath(body string) string {
	parts := strings.SplitN(body, "\x1d", 11)
	if len(parts) < 10 {
		return ""
	}
	return strings.TrimRight(parts[9], "\r\n")
}

// CodexWrapperLookupPath returns the login-shell PATH when launcher discovery has loaded a
// non-empty one, smoothly falling back to procPath otherwise.
func CodexWrapperLookupPath(loaded bool, shellPath, procPath string) string {
	if loaded && shellPath != "" {
		return shellPath
	}
	return procPath
}

// AuditCanonicalCodexResumeTarget checks whether canonical wrapper path p is safe for the
// default Codex home under lookupPath; when unsafe, it resolves a verified native Codex
// target from lookupPath or bundled CLI.
func AuditCanonicalCodexResumeTarget(
	p, lookupPath, home, bundled string,
	isCLI func(string) bool,
	probeScript func(path, home string) (agent, program string, senv map[string]string, sargs []string, envUnknown, hasRemote, ok bool),
) (unsafe bool, nativeBin string) {
	if target := PnpmCodexTarget(p); target != "" {
		return true, target // run the codex.js itself
	}
	if agent, prog, senv, _, envUnknown, hasRemote, ok := probeScript(p, home); ok && agent == "codex" && !envUnknown && senv["CODEX_HOME"] == "" && !hasRemote {
		if CodexWrapperChainSafeForDefaultHome(p, prog, lookupPath, home, isCLI, probeScript) {
			return false, ""
		}
	}
	return true, ResolveCanonicalCodexResumeTarget(p, lookupPath, home, bundled, isCLI, probeScript)
}

// MergeCodexArchiveBaseEnv builds the base environment for a direct alias archive/unarchive
// command targeting a verified native Codex binary. When the login-shell environment probe
// succeeds, its variables are used (matching the interactive-shell archive path); otherwise
// it falls back to procEnv, applying fallbackPath to PATH when non-empty.
func MergeCodexArchiveBaseEnv(procEnv []string, shellEnv map[string]string, fallbackPath string) []string {
	if len(shellEnv) > 0 {
		keys := make([]string, 0, len(shellEnv))
		for k := range shellEnv {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		out := make([]string, 0, len(keys)+1)
		hasPath := false
		for _, k := range keys {
			v := shellEnv[k]
			if k == "PATH" {
				hasPath = true
				if v == "" && fallbackPath != "" {
					v = fallbackPath
				}
			}
			out = append(out, k+"="+v)
		}
		if !hasPath && fallbackPath != "" {
			out = append(out, "PATH="+fallbackPath)
		}
		return out
	}
	out := slices.Clone(procEnv)
	if fallbackPath != "" {
		out = slices.DeleteFunc(out, func(e string) bool {
			k, _, _ := strings.Cut(e, "=")
			return k == "PATH"
		})
		out = append(out, "PATH="+fallbackPath)
	}
	return out
}

// PlanCodexArchiveDirect decides whether a Codex archive/unarchive launcher must bypass an
// unsafe canonical PATH wrapper via direct execution of a verified native binary, and returns
// the resolved executable, argv, and merged shell+alias environment.
func PlanCodexArchiveDirect(
	argv []string,
	ok bool,
	canonicalTarget func() (unsafe bool, nativeBin string),
	shellEnvFn func() map[string]string,
	sub, thread string,
	procEnv []string,
	fallbackPath string,
) (bin string, cmdArgs, env []string, handled bool, err error) {
	if ok && CodexArgvUsesUnsafeLookup(argv) {
		return "", nil, nil, true, errors.New("codex archive: refusing launcher with relative Codex path or PATH override")
	}
	if !ok || !CodexArgvInvokesBareCodex(argv) {
		return "", nil, nil, false, nil
	}
	unsafe, nativeBin := canonicalTarget()
	if !unsafe {
		return "", nil, nil, false, nil
	}
	if nativeBin == "" {
		return "", nil, nil, true, errors.New("codex archive: refusing wrapper that overrides CODEX_HOME or --remote without a verified native binary")
	}
	var shellEnv map[string]string
	if shellEnvFn != nil {
		shellEnv = shellEnvFn()
	}
	baseEnv := MergeCodexArchiveBaseEnv(procEnv, shellEnv, fallbackPath)
	bin, cmdArgs, env = BuildCodexArchiveDirectArgs(argv, nativeBin, sub, thread, baseEnv)
	return bin, cmdArgs, env, true, nil
}

// ReadScriptHead reads a script's first maxLines lines (capped at headSize bytes) and returns
// an error for non-scripts (missing #! or NUL bytes).
func ReadScriptHead(path string, maxLines, headSize int) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	magic := make([]byte, 2)
	if _, err := io.ReadFull(f, magic); err != nil || string(magic) != "#!" {
		return "", errors.New("not a script")
	}
	rest, err := io.ReadAll(io.LimitReader(f, int64(headSize-2)))
	if err != nil {
		return "", err
	}
	b := append(magic, rest...)
	if bytes.IndexByte(b, 0) >= 0 {
		return "", errors.New("not a script")
	}
	var lines []string
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 4<<10), headSize)
	for sc.Scan() && len(lines) < maxLines {
		lines = append(lines, sc.Text())
	}
	return strings.Join(lines, "\n"), nil
}

// AuditCodexScriptFile reads path's header and runs CodexScriptStaticAudit, marking truncated
// or unreadable non-CLI files as unverified (fail-closed).
func AuditCodexScriptFile(
	path, home string,
	maxSize int64,
	headSize, maxLines int,
	isCLI func(string) bool,
) (readonlyConflict, hasRemote, setsHome, unverified bool) {
	if path == "" {
		return false, false, false, false
	}
	readHead := func(p string) (string, error) { return ReadScriptHead(p, maxLines, headSize) }
	head, err := readHead(path)
	if err != nil {
		if (isCLI != nil && isCLI(path)) || err.Error() == "not a script" {
			return false, false, false, false
		}
		return false, false, false, true
	}
	readonlyConflict, hasRemote, setsHome, unverified = codexScriptStaticAuditWithCLI(path, head, home, readHead, maxSize, headSize, isCLI, nil)
	if !hasRemote && CodexScriptHasRemote(path, head, home, readHead, maxSize, headSize) {
		hasRemote = true
	}
	if st, serr := os.Stat(path); serr == nil && (st.Size() > int64(headSize) || strings.Count(head, "\n")+1 >= maxLines) {
		unverified = true
	}
	return readonlyConflict, hasRemote, setsHome, unverified
}

// ScriptShown formats a wrapper script path relative to home with a leading "~/" when under home.
func ScriptShown(path, home string) string {
	if rel, err := filepath.Rel(home, path); err == nil && home != "" && path != "" && !strings.HasPrefix(rel, "..") {
		return "~/" + filepath.ToSlash(rel)
	}
	return path
}

// CodexSubcommandShell formats the interactive-shell script that invokes `<launcher> <sub> "$@"`.
// When launcher is already a quoted or bare absolute executable path, it invokes that path directly
// with sub and "$@" instead of wrapping a bare `codex` function (which would never match an absolute path).
func CodexSubcommandShell(launcher, sub string) string {
	if strings.HasPrefix(launcher, "/") || strings.HasPrefix(launcher, "'/") || strings.HasPrefix(launcher, `"/`) {
		return launcher + " " + sub + ` "$@"`
	}
	return `__persona_args=("$@")
function codex { builtin command codex "$@" ` + sub + ` "${__persona_args[@]}"; }
function command { if [[ "$1" == codex ]]; then shift; \codex "$@"; else builtin command "$@"; fi; }
` + launcher
}

// CodexRunProbeFilePrelude checks whether the login shell resolves `codex` to a PATH
// file before probe stubs shadow it, printing base env and the file path without running it.
func CodexRunProbeFilePrelude(probeEnv, probeShellEnv, probeMarker string) string {
	return `__jp_codex_file=
if [ -n "${ZSH_VERSION-}" ]; then
  case "$(whence -w codex 2>/dev/null)" in *": command"|*": hashed") __jp_codex_file=$(whence -p codex 2>/dev/null) ;; esac
elif [ "$(type -t codex 2>/dev/null)" = file ]; then
  __jp_codex_file=$(type -P codex 2>/dev/null)
fi
if [ -n "$__jp_codex_file" ]; then
` + probeEnv + "\n" + probeShellEnv + `
  printf '%s\n' "` + probeMarker + ` file $__jp_codex_file"
  exit 0
fi
`
}

// DiscoveredCodexPaths extracts the canonical PATH codex executable from launcherScript
// output and reports whether it is an unshadowed audited Codex wrapper script.
func DiscoveredCodexPaths(body, bashAliasMark string, bashAliases func(string) string, isWrapper func(string) bool) (bin, script string) {
	parts := strings.SplitN(body, "\x1d", 10)
	if len(parts) < 9 {
		return "", ""
	}
	p := strings.TrimSpace(parts[2])
	if !filepath.IsAbs(p) || slices.Contains(strings.Fields(parts[8]), "codex") {
		if !filepath.IsAbs(p) {
			return "", ""
		}
		return p, ""
	}
	aliases := parts[1]
	if a, ok := strings.CutPrefix(aliases, bashAliasMark); ok && bashAliases != nil {
		aliases = bashAliases(a)
	}
	for _, rec := range strings.Split(aliases, "\x1e") {
		if name, _, ok := strings.Cut(rec, "\x1f"); ok && name == "codex" {
			return p, ""
		}
	}
	if isWrapper != nil && isWrapper(p) {
		return p, p
	}
	return p, ""
}

// SameAnyFile reports whether candidate refers to the same file (lexically or by inode)
// as any entry in paths.
func SameAnyFile(candidate string, paths []string) bool {
	clean := filepath.Clean(candidate)
	cst, cerr := os.Stat(clean)
	for _, p := range paths {
		if p == "" {
			continue
		}
		if filepath.Clean(p) == clean {
			return true
		}
		if cerr == nil {
			if pst, perr := os.Stat(p); perr == nil && os.SameFile(cst, pst) {
				return true
			}
		}
	}
	return false
}

// ResolveNextCodexOnPath finds the first executable "codex" entry on pathVar that is not
// already in skip (compared lexically and by inode).
func ResolveNextCodexOnPath(pathVar, dir string, skip []string) string {
	for _, entry := range filepath.SplitList(pathVar) {
		if entry == "" {
			entry = dir
		}
		if entry == "" {
			continue
		}
		candidate := filepath.Join(entry, "codex")
		st, err := os.Stat(candidate)
		if err != nil || !st.Mode().IsRegular() || st.Mode()&0o111 == 0 {
			continue
		}
		if SameAnyFile(candidate, skip) {
			continue
		}
		return candidate
	}
	return ""
}
