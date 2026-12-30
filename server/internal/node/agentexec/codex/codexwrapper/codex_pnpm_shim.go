package codexwrapper

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"github.com/nwverse/persona/server/internal/shellcmd"
)

// What pnpm's shims (pnpm 8 to 12, @pnpm/cmd-shim) consist of besides the exec lines: the variables they use to find
// their own folder, and the commands they run for that. A script with anything else in it is not one.
var (
	pnpmShimVars = []string{
		"basedir", "basedir_abs", "basedir_win", "exe", "msys", "os", "converted", "link", "hops", "target", "rest", "dir",
		"helper_path", "caller_path", "caller_path_set", "CDPATH", "NODE_PATH", "PATH",
	}
	pnpmShimCommands = []string{"[", ":", "cygpath", "dirname", "echo", "printf", "pwd", "readlink", "sed", "uname", "wslpath"}
	pnpmShimNodes    = []string{"node", "node.exe", `"$basedir/node"`, `"$basedir/node.exe"`}
)

// PnpmCodexTarget is the codex.js the pnpm shim at path runs, "" when path is not certain to be such a shim: every way
// through it must end in `exec node <its folder>/<one path>/node_modules/@openai/codex/bin/codex.js "$@"`, nothing else
// may be passed, exported or run, and that file must be the Codex CLI. The caller runs the file instead of the shim.
func PnpmCodexTarget(path string) string {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return ""
	}
	const size = 16 << 10
	if st, err := os.Stat(real); err != nil || !st.Mode().IsRegular() || st.Size() > size {
		return ""
	}
	src, err := ReadScriptHead(real, size, size)
	if err != nil || !strings.HasPrefix(src, "#!/bin/sh\n") {
		return ""
	}
	tree, err := syntax.NewParser().Parse(strings.NewReader(src), "")
	if err != nil || len(tree.Stmts) == 0 {
		return ""
	}
	execs, ok := pnpmShimExecs(tree.Stmts[len(tree.Stmts)-1])
	if !ok {
		return ""
	}
	target := ""
	for _, call := range execs {
		rel := pnpmShimScript(call)
		if rel == "" || target != "" && target != rel {
			return ""
		}
		target = rel
	}
	syntax.Walk(tree, func(node syntax.Node) bool {
		ok = ok && pnpmShimNode(node, execs)
		return ok
	})
	target = filepath.Join(filepath.Dir(real), target)
	cli, err := filepath.EvalSymlinks(target)
	if err != nil || !ok || !strings.HasSuffix(cli, "/node_modules/@openai/codex/bin/codex.js") {
		return ""
	}
	if st, err := os.Stat(cli); err != nil || !st.Mode().IsRegular() || st.Mode()&0o111 == 0 {
		return ""
	}
	return target
}

// pnpmShimExecs are the calls of the shim's last statement: an if whose every branch, a final else included, is one exec.
func pnpmShimExecs(last *syntax.Stmt) (execs []*syntax.CallExpr, ok bool) {
	clause, _ := last.Cmd.(*syntax.IfClause)
	for ; clause != nil; clause = clause.Else {
		if len(clause.Then) != 1 {
			return nil, false
		}
		call := launcherSimpleCall(clause.Then[0])
		if call == nil || len(call.Args) != 4 || call.Args[0].Lit() != "exec" {
			return nil, false
		}
		execs = append(execs, call)
		if clause.Else == nil { // the final else has no condition
			return execs, len(clause.Cond) == 0 && len(execs) > 1
		}
	}
	return nil, false
}

// pnpmShimScript is the path, from the shim's folder, of the script one of its exec lines runs; "" for any other call.
func pnpmShimScript(call *syntax.CallExpr) string {
	if !slices.Contains(pnpmShimNodes, wordRawText(call.Args[1])) || shellcmd.LauncherQuotedParam(call.Args[3]) != "@" {
		return ""
	}
	script := wordRawText(call.Args[2])
	for _, quote := range [][2]string{{`"$basedir/`, `"`}, {`"$basedir_abs"/'`, `'`}, {`"$basedir_win"/'`, `'`}} {
		if rel, ok := strings.CutPrefix(script, quote[0]); ok {
			if rel, ok = strings.CutSuffix(rel, quote[1]); ok && !strings.ContainsAny(rel, "\"'`$\\\n") {
				return rel
			}
		}
	}
	return ""
}

// pnpmShimNode: node is something a pnpm shim has.
func pnpmShimNode(node syntax.Node, execs []*syntax.CallExpr) bool {
	switch x := node.(type) {
	case *syntax.ParamExp:
		return x.Param != nil && (slices.Contains(pnpmShimVars, x.Param.Value) || slices.Contains([]string{"0", "1", "@", "?"}, x.Param.Value))
	case *syntax.Assign:
		if x.Name == nil || !slices.Contains(pnpmShimVars, x.Name.Value) || x.Append || x.Array != nil || x.Index != nil {
			return false
		}
		value := ""
		if x.Value != nil {
			value = wordRawText(x.Value)
		}
		switch x.Name.Value {
		case "PATH": // set for the helpers, then put back
			return value == "${helper_path:-/}" || value == "$caller_path"
		case "basedir", "basedir_abs", "basedir_win": // worked out, not written down
			return strings.ContainsAny(value, "$`")
		}
	case *syntax.DeclClause:
		return x.Variant.Value == "export" && len(x.Args) == 1 && x.Args[0].Name != nil && x.Args[0].Name.Value == "NODE_PATH"
	case *syntax.FuncDecl:
		return x.Name.Value == "run_helper"
	case *syntax.Redirect:
		return slices.Contains([]string{"/dev/null", "1", "2", "/proc/version"}, x.Word.Lit())
	case *syntax.CallExpr:
		return len(x.Args) == 0 || slices.Contains(execs, x) || pnpmShimCommand(x.Args)
	}
	return true
}

// pnpmShimCommand: words are a command a pnpm shim runs before its exec lines.
func pnpmShimCommand(words []*syntax.Word) bool {
	last := wordRawText(words[len(words)-1])
	switch name := words[0].Lit(); name {
	case "cd":
		return last == `"$basedir"`
	case "exit":
		return last == "$?"
	case "read":
		return last == "os"
	case "unset":
		return last == "PATH"
	case "command", "run_helper": // of another command, or of what run_helper was given
		for _, w := range words[1:] {
			if raw := wordRawText(w); !strings.HasPrefix(raw, "-") {
				return slices.Contains(pnpmShimCommands, raw) || slices.Contains([]string{`"$@"`, `"$1"`, "node", "node.exe"}, raw)
			}
		}
		return false
	default:
		return slices.Contains(pnpmShimCommands, name)
	}
}

// CodexShimArgv is argv with a bare codex replaced by the codex.js it stands for when script, the file codex is on PATH
// with no function or alias in front, is a pnpm shim; argv itself otherwise.
func CodexShimArgv(argv []string, script string) []string {
	if !CodexArgvInvokesBareCodex(argv) || CodexArgvUsesUnsafeLookup(argv) || script == "" {
		return argv
	}
	if target := PnpmCodexTarget(script); target != "" {
		return CodexArgvReplaceCommand(argv, target)
	}
	return argv
}
