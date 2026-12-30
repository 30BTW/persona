package codexwrapper

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// Why a start through a Codex wrapper script is refused. The first four rule the script out for every session: Codex
// would run, or could run, where Persona cannot follow it. The others matter only where the script must be fully
// understood (read-only sessions, visitors, a launch hook). The words are node-codex-start.<reason>.
const (
	CodexWrapperRemote      = "wrapper_remote"      // it passes --remote
	CodexWrapperArguments   = "wrapper_arguments"   // it builds a command or an argument only when it runs, which may be --remote
	CodexWrapperLookup      = "wrapper_lookup"      // it runs whichever program a relative path, a changed PATH or a variable gives
	CodexWrapperUnreadable  = "wrapper_unreadable"  // it, or a script it calls, is no shell script, too long, too deep or cannot be opened
	CodexWrapperPermissions = "wrapper_permissions" // it sets permission options of its own
	CodexWrapperUnverified  = "wrapper_unverified"  // it does more than the static audit can follow
	CodexWrapperHook        = "wrapper_hook"        // any of them while a launch hook must see the process that runs the agent
	CodexWrapperResume      = "wrapper_resume"      // any of them on a resume, which must find the thread's home

	codexWrapperBare = "bare" // no refusal: it names a plain codex, so the one on PATH is read too
)

// CodexWrapperDoubt is what keeps the node from vouching for the wrapper scripts launcher's argv runs and where, as the
// apps show it ("~/bin/codex:3"); two empty strings when there is no such script or all of it is understood. With
// readonly, for a script a read-only session was refused, it is never empty and tells permission options apart.
func CodexWrapperDoubt(
	launcher string, argv []string, nodeBin, home string, maxSize int64, readonly bool,
	isCLI func(string) bool,
	audit func(string) (roConflict, hasRemote, setsHome, unverified bool),
	probeProgram func(string) (agent, program string, ok bool),
	cachedScript, canonicalBin string,
) (reason, where string) {
	where, conflict := launcher, ""
	var scripts []string
	hasRemote, unverified := CodexScriptRemoteAudit(launcher, argv, nodeBin, isCLI,
		func(p string) (bool, bool, bool, bool) {
			permissions, remote, setsHome, unknown := audit(p)
			if len(scripts) == 0 {
				where = ScriptShown(p, home)
			}
			if permissions && conflict == "" {
				conflict = ScriptShown(p, home)
			}
			scripts = append(scripts, p)
			return permissions, remote, setsHome, unknown
		},
		func(string) bool { return false }, // audit says it
		probeProgram, cachedScript, canonicalBin)
	if hasRemote || unverified {
		for _, p := range scripts {
			if reason, at := CodexWrapperRefusal(p, home, canonicalBin, maxSize, isCLI); reason == CodexWrapperRemote || reason != "" && (!readonly || conflict == "") {
				return reason, ScriptShown(at, home)
			}
		}
		if CodexArgvUsesUnsafeLookup(argv) {
			return CodexWrapperLookup, launcher
		}
	}
	switch {
	case hasRemote:
		return CodexWrapperRemote, where
	case readonly && conflict != "":
		return CodexWrapperPermissions, conflict
	case readonly || unverified:
		return CodexWrapperUnverified, where
	}
	return "", ""
}

// CodexWrapperStartRefusal is why a new session does not start, nil when it may. An ordinary session starts through a
// script that only could not be verified (pnpm's and asdf's shims, a wrapper that loads an env file). A restricted one
// (read-only, a visitor's) and any start under a launch hook need the script understood in full.
func CodexWrapperStartRefusal(reason, script string, hooked, restricted bool) error {
	switch {
	case reason == "" || reason == CodexWrapperUnverified && !hooked && !restricted:
		return nil
	case hooked:
		reason = CodexWrapperHook
	}
	return CodexWrapperError("codex_launcher", reason, script, "")
}

// CodexWrapperError refuses a request before anything ran. The hub words it by its reason and script in the user's
// language (apierr reasonKeys); an older hub shows this message. Without a reason it is the plain read-only refusal.
// launchers, when there are any, are the ones that can take the request instead.
func CodexWrapperError(code, reason, script, launchers string) error {
	data := map[string]string{"delivered": "none"}
	message := i18n.T(i18n.Default, "rpc-errors.readonly_unsupported")
	if reason != "" {
		data["reason"], data["script"] = reason, script
		message = i18n.T(i18n.Default, "node-codex-start."+reason, i18n.Args{"script": script})
	}
	if launchers != "" {
		data["launchers"] = launchers
	}
	raw, _ := json.Marshal(data)
	return &rpc.Error{Code: code, Message: message, Data: raw}
}

// CodexResumeSafeArgv is argv for a resume: bare "codex" becomes the verified native binary target finds when the codex
// on PATH (script, as shown) is an unsafe wrapper. Leading assignments and trailing arguments stay.
func CodexResumeSafeArgv(argv []string, target func() (unsafe bool, nativeBin string), script string) ([]string, error) {
	if CodexArgvUsesUnsafeLookup(argv) {
		return nil, CodexWrapperError("codex_resume", CodexWrapperResume, argv[CodexArgvCommandIndex(argv)], "")
	}
	if !CodexArgvInvokesBareCodex(argv) {
		return argv, nil
	}
	unsafe, nativeBin := target()
	if !unsafe {
		return argv, nil
	}
	if nativeBin == "" {
		return nil, CodexWrapperError("codex_resume", CodexWrapperResume, script, "")
	}
	return CodexArgvReplaceCommand(argv, nativeBin), nil
}

// CodexWrapperRefusal runs the static audit over all of the wrapper script at path, and of the scripts it calls, and
// returns the first reason that rules it out for every session with the place ("<script>:<line>"), or two empty strings.
// Whether the script is certain to be safe is another question, which the audit answers from the head of the file.
// canonicalBin is the codex on PATH, read as well when a script names a plain codex; "" when there is none to read.
func CodexWrapperRefusal(path, home, canonicalBin string, maxSize int64, isCLI func(string) bool) (reason, where string) {
	found := map[string]string{}
	note := func(reason, where string) {
		if found[reason] == "" {
			found[reason] = where
		}
	}
	size := int(maxSize)
	readAll := func(p string) (string, error) {
		if st, err := os.Stat(p); err != nil || st.Size() > maxSize {
			return "", errors.New("cannot read all of it")
		}
		return ReadScriptHead(p, size, size)
	}
	if head, err := readAll(path); err != nil {
		note(CodexWrapperUnreadable, path)
	} else if _, hasRemote, _, _ := codexScriptStaticAuditWithCLI(path, head, home, readAll, maxSize, size, isCLI, note); hasRemote {
		note(CodexWrapperRemote, path)
	}
	for _, reason := range []string{CodexWrapperRemote, CodexWrapperArguments, CodexWrapperLookup, CodexWrapperUnreadable} {
		if where := found[reason]; where != "" {
			return reason, where
		}
	}
	if found[codexWrapperBare] != "" && canonicalBin != "" && !isCLI(canonicalBin) && !SameAnyFile(canonicalBin, []string{path}) {
		return CodexWrapperRefusal(canonicalBin, home, "", maxSize, isCLI)
	}
	return "", ""
}

// codexCodeRunners run a command given to them as text, which the audit does not look into.
var codexCodeRunners = []string{"eval", "alias", "sh", "bash", "dash", "zsh", "ksh", "python", "python3", "perl", "ruby"}

// noteCall notes what in one call rules the script out. Every word is judged by its value. A word without one is
// refused, except the script's own "$@", the double-quoted value of a Codex option and quoted words before the program
// (exec -a "$0", env KEY="$VAL"). In a script the wrapper calls
// (depth > 0: a version manager's own) that holds for the calls that run Codex or hand "$@" on, and a program not named
// codex may get a quoted value the script itself worked out.
func (s *codexASTState) noteCall(call *syntax.CallExpr, depth int, pathModified bool) {
	s, words := s.clone(), call.Args
	at, _, _, _, ok := s.splitCodexCallPrefix(words)
	if !ok { // exec "$@", command -v NAME
		at = 0
	}
	pathModified = pathModified || s.pathModified
	program, exact, glob := s.evalWord(words[at], false, false)
	name, quiet := filepath.Base(program), isSafeAuditSetupCmd(program)
	runsCodex := strings.Contains(name, "codex")
	strict := depth == 0 || runsCodex || slices.ContainsFunc(words, handsOnScriptArgs)
	script := -1 // the word that is the program node runs
	switch program {
	case ".", "source", "cd", "exit", "return", "read", "printf", "unset":
		quiet = true
	case "command":
		quiet = !slices.ContainsFunc(words, handsOnScriptArgs)
	}
	if name == "node" || name == "node.exe" {
		exact = exact || oneQuotedWord(words[at]) && s.assignedAll(words[at]) // "$basedir/node"
		if script = at + 1; script >= len(words) || !s.officialCodexJS(words[script]) {
			s.refuse(CodexWrapperLookup, call)
		}
	}
	if !quiet && (!exact || glob) && strict && (depth == 0 || name == "codex" || !s.assignedAll(words[at])) { // "[" is a glob
		s.refuse(CodexWrapperLookup, call)
	}

	isCodex, value := false, false // a codex was named before this word; the word is the value of its option
	for i, w := range words {
		v, exact, glob := s.evalWord(w, false, false)
		flag, _, hasValue := strings.Cut(v, "=") // --model="$MODEL"
		if strings.Contains(v, "--remote") {
			s.refuse(CodexWrapperRemote, call)
		}
		switch {
		case quiet || handsOnScriptArgs(w):
		case exact && !glob:
			relative := strings.Contains(v, "/") && !filepath.IsAbs(v)
			if slices.Contains(codexCodeRunners, filepath.Base(v)) || strings.HasPrefix(v, "-S") || strings.HasPrefix(v, "--split-string") { // env -S
				s.refuse(CodexWrapperArguments, call)
			}
			if v == "codex" {
				s.refuse(codexWrapperBare, call)
			}
			if i >= at && (v == "codex" && pathModified || relative && (i == at || filepath.Base(v) == "codex" && !value)) {
				s.refuse(CodexWrapperLookup, call)
			}
		case i != at && i != script && strict && !(oneQuotedWord(w) && (i < at || value || isCodex && hasValue && codexWrapperValueFlags[flag] || depth > 0 && !runsCodex && s.assignedAll(w))):
			s.refuse(CodexWrapperArguments, call)
		}
		value = exact && !value && isCodex && codexWrapperValueFlags[v]
		isCodex = isCodex || strings.Contains(filepath.Base(v), "codex")
	}
}

func (s *codexASTState) refuse(reason string, node syntax.Node) {
	if s.note != nil {
		s.note(reason, fmt.Sprintf("%s:%d", s.file, node.Pos().Line()))
	}
}

// officialCodexJS: word is one path that ends in the npm package's own launcher, wherever its unknown front points.
func (s *codexASTState) officialCodexJS(word *syntax.Word) bool {
	v, _, glob := s.evalWord(word, false, false)
	return !glob && oneQuotedWord(word) && strings.HasSuffix(v, "/node_modules/@openai/codex/bin/codex.js")
}

// assignedAll: the script itself sets every variable in word, so none of it comes from the environment alone.
func (s *codexASTState) assignedAll(word *syntax.Word) bool {
	all := true
	syntax.Walk(word, func(node syntax.Node) bool {
		if p, ok := node.(*syntax.ParamExp); ok && p.Param != nil {
			_, set := s.vars[p.Param.Value]
			all = all && set
		}
		return true
	})
	return all
}

// forget leaves no variable but $0 with a known value, for code that may have set any of them.
func (s *codexASTState) forget() {
	for k := range s.vars {
		if s.note != nil && k != "0" {
			s.vars[k] = codexEvalVal{}
		}
	}
}

// handsOnScriptArgs: word is "$@", or a slice of it ("${@:2}"). What is in it was judged where it was given.
func handsOnScriptArgs(word *syntax.Word) bool {
	if len(word.Parts) != 1 {
		return false
	}
	quoted, ok := word.Parts[0].(*syntax.DblQuoted)
	if !ok || quoted.Dollar || len(quoted.Parts) != 1 {
		return false
	}
	p, ok := quoted.Parts[0].(*syntax.ParamExp)
	if !ok || p.Param == nil || p.Param.Value != "@" {
		return false
	}
	whole := *p
	whole.Slice = nil
	return shellcmd.LauncherParam(&whole)
}

// oneQuotedWord: whatever word expands to is one argument, as every expansion in it is double-quoted and none is a list.
func oneQuotedWord(word *syntax.Word) bool {
	one := true
	for _, part := range word.Parts {
		switch part.(type) {
		case *syntax.Lit, *syntax.SglQuoted, *syntax.DblQuoted:
		default:
			one = false
		}
	}
	syntax.Walk(word, func(node syntax.Node) bool {
		if p, ok := node.(*syntax.ParamExp); ok && (p.Param == nil || p.Param.Value == "@" || p.Excl || p.Index != nil || p.Names != 0) {
			one = false
		}
		return one
	})
	return one
}
