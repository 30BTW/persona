package agy

import (
	"path/filepath"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/netproxy"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

const (
	RemoteLauncherName = "agy-remote-cli"
	RemoteDisplayName  = "Antigravity CLI (remote)"
	RemoteAgentFlag    = "--remote-agent"
)

var remoteProjectRe = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

// TerminalLauncher reports whether launcher, of agent kind kind, can run the Antigravity CLI in a terminal pane: the
// computer's launchers (asked only for an Antigravity kind) have it, or the CLI itself.
func TerminalLauncher(kind, launcher string, launchers func() ([]proto.Launcher, error)) bool {
	if kind != "agy" {
		return false
	}
	list, err := launchers()
	return err == nil && slices.ContainsFunc(list, func(l proto.Launcher) bool {
		return l.Name == launcher || l.Name == "agy" && l.Agent == "agy"
	})
}

// FixedArgs accepts the interactive agy options and, for a script, the forwarded arguments.
func FixedArgs(args []string, script bool) bool {
	remote, project := false, false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--sandbox" || arg == "--dangerously-skip-permissions" || script && shellcmd.IsScriptArgs(arg) {
			continue
		}
		if arg == RemoteAgentFlag {
			remote = true
			continue
		}
		flag, value, inline := strings.Cut(arg, "=")
		switch flag {
		case "--mode", "--model", "--effort", "--settings":
		case "--project":
			if project {
				return false
			}
			project = true
		default:
			return false
		}
		if !inline {
			i++
			if i == len(args) {
				return false
			}
			value = args[i]
		}
		if value == "" || strings.HasPrefix(value, "-") || shellcmd.IsScriptArgs(value) {
			return false
		}
		if flag == "--project" && !remoteProjectRe.MatchString(value) {
			return false
		}
	}
	return remote || !project
}

// WrapperChannelEnv returns the validated ACP channel environment a wrapper may set, or nil when it is not eligible.
func WrapperChannelEnv(branch, envUnknown bool, env map[string]string, args []string) (map[string]string, bool) {
	if branch || envUnknown || len(env) == 0 {
		return nil, false
	}
	for _, arg := range args {
		if !shellcmd.IsScriptArgs(arg) && arg != "--dangerously-skip-permissions" {
			return nil, false
		}
	}
	for key, value := range env {
		switch key {
		case "AGY_ACCOUNT", "GEMINI_API_KEY", "GOOGLE_GEMINI_BASE_URL", "PERSONA_AGY_MODEL_PROVIDER":
		default:
			return nil, false
		}
		if value == "" || strings.ContainsAny(value, "$`") || strings.HasPrefix(value, "~") {
			return nil, false
		}
	}
	return env, true
}

// ParseAlias reads an alias's words as one interactive agy command.
func ParseAlias(words []string) (proto.Launcher, map[string]string, bool) {
	args, env, envUnknown, ok := aliasArgs(words)
	if !ok {
		return proto.Launcher{}, nil, false
	}
	row := proto.Launcher{
		Agent: AgentName, Source: "zshrc", RunHere: true,
		Model: model(args), RemoteAgent: slices.Contains(args, RemoteAgentFlag),
	}
	channel, ok := WrapperChannelEnv(false, envUnknown, env, args)
	if !ok {
		return row, nil, true
	}
	return row, channel, true
}

func aliasArgs(words []string) (args []string, env map[string]string, envUnknown bool, ok bool) {
	env = map[string]string{}
	for len(words) > 0 && words[0] == "export" {
		end := slices.Index(words, ";")
		if end < 2 || slices.ContainsFunc(words[1:end], func(w string) bool {
			return !shellcmd.AssignRe.MatchString(w) && !shellcmd.NameRe.MatchString(w)
		}) {
			return nil, nil, false, false
		}
		for _, w := range words[1:end] {
			if k, v, ok := strings.Cut(w, "="); ok {
				env[k] = v
			} else {
				envUnknown = true
			}
		}
		words = words[end+1:]
	}
	if slices.ContainsFunc(words, func(w string) bool {
		return slices.Contains([]string{";", "&&", "||", "|", "|&", "&"}, w)
	}) {
		return nil, nil, false, false
	}
	words = shellcmd.NormalizeWrapperEnv(words, shellcmd.AssignRe.MatchString)
	i, reset := shellcmd.CommandEnvironment(words, env)
	if i < 0 || filepath.Base(words[i]) != AgentName || !FixedArgs(words[i+1:], false) {
		return nil, nil, false, false
	}
	return words[i+1:], env, envUnknown || reset || shellcmd.WrapperEnvOptions(words[:i]), true
}

func model(args []string) string {
	for i, a := range args {
		if a == "--model" && i+1 < len(args) && !strings.ContainsAny(args[i+1], "$`") {
			return args[i+1]
		}
		if m, ok := strings.CutPrefix(a, "--model="); ok && !strings.ContainsAny(m, "$`") {
			return m
		}
	}
	return ""
}

// ParseProxyOverride inspects a bare agy alias or function definition for a static proxy-only passthrough.
func ParseProxyOverride(aliases, funcDef string) (map[string]string, bool) {
	if rawWords, hasAlias := findAliasRecord(aliases, AgentName); hasAlias {
		args, env, envUnknown, ok := aliasArgs(rawWords)
		if !ok || envUnknown || len(args) != 0 {
			return nil, false
		}
		return validateProxyEnv(env)
	}
	return parseProxyFunction(funcDef)
}

const proxyFunctionMaxSize = 64 << 10

func findAliasRecord(aliases, target string) ([]string, bool) {
	for _, rec := range strings.Split(aliases, "\x1e") {
		fields := strings.Split(rec, "\x1f")
		if len(fields) >= 2 && fields[0] == target {
			return fields[1 : len(fields)-1], true
		}
	}
	return nil, false
}

func parseProxyFunction(def string) (map[string]string, bool) {
	def = strings.TrimSpace(def)
	if def == "" || len(def) > proxyFunctionMaxSize {
		return nil, false
	}
	tree, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(def), "")
	if err != nil || len(tree.Stmts) != 1 {
		return nil, false
	}
	fnStmt := tree.Stmts[0]
	if fnStmt.Background || fnStmt.Coprocess || fnStmt.Negated || len(fnStmt.Redirs) != 0 {
		return nil, false
	}
	fn, ok := fnStmt.Cmd.(*syntax.FuncDecl)
	if !ok || fn.Name == nil || fn.Name.Value != AgentName || fn.Body == nil || len(fn.Body.Redirs) != 0 {
		return nil, false
	}
	block, ok := fn.Body.Cmd.(*syntax.Block)
	if !ok || len(block.Stmts) == 0 {
		return nil, false
	}

	env := map[string]string{}
	for _, stmt := range block.Stmts[:len(block.Stmts)-1] {
		if stmt.Background || stmt.Coprocess || stmt.Negated || len(stmt.Redirs) != 0 {
			return nil, false
		}
		decl, ok := stmt.Cmd.(*syntax.DeclClause)
		if !ok || decl.Variant == nil || decl.Variant.Value != "export" || len(decl.Args) == 0 {
			return nil, false
		}
		for _, a := range decl.Args {
			if !shellcmd.StaticAssign(env, a) {
				return nil, false
			}
		}
	}

	last := block.Stmts[len(block.Stmts)-1]
	if last.Background || last.Coprocess || last.Negated || len(last.Redirs) != 0 {
		return nil, false
	}
	call, ok := last.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Args) == 0 {
		return nil, false
	}
	for _, a := range call.Assigns {
		if !shellcmd.StaticAssign(env, a) {
			return nil, false
		}
	}

	args := call.Args
	for len(args) > 0 {
		w, ok := shellcmd.StaticWord(args[0])
		if !ok {
			return nil, false
		}
		switch w {
		case "command", "exec", "noglob":
			args = args[1:]
			if w == "command" && len(args) > 0 {
				if next, ok := shellcmd.StaticWord(args[0]); ok && next == "--" {
					args = args[1:]
				}
			}
		case "env":
			args = args[1:]
			for len(args) > 0 {
				aw, ok := shellcmd.StaticWord(args[0])
				if !ok {
					return nil, false
				}
				if aw == "--" {
					args = args[1:]
					break
				}
				if strings.HasPrefix(aw, "-") {
					return nil, false
				}
				if k, v, hasEq := strings.Cut(aw, "="); hasEq && k != "" {
					env[k] = v
					args = args[1:]
					continue
				}
				break
			}
		default:
			goto donePrefix
		}
	}
donePrefix:
	if len(args) != 2 {
		return nil, false
	}
	cmdWord, ok := shellcmd.StaticWord(args[0])
	if !ok || filepath.Base(cmdWord) != AgentName {
		return nil, false
	}
	if shellcmd.LauncherQuotedParam(args[1]) != "@" {
		return nil, false
	}
	return validateProxyEnv(env)
}

func validateProxyEnv(raw map[string]string) (map[string]string, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	out := make(map[string]string, len(raw)+2)
	hasProxyURL := false
	noProxy := netproxy.LoopbackNoProxy
	for k, v := range raw {
		switch k {
		case "HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy":
			valid := netproxy.ValidateShellProxyURL(v)
			if valid == "" {
				return nil, false
			}
			out[k] = valid
			hasProxyURL = true
		case "NO_PROXY", "no_proxy":
			trimmed := strings.TrimSpace(v)
			if trimmed != "" {
				if netproxy.HasUnsafeASCII(trimmed) {
					return nil, false
				}
				sanitized := netproxy.SanitizeShellNoProxy(trimmed)
				if sanitized == "" {
					return nil, false
				}
				noProxy = netproxy.MergeNoProxy(noProxy, sanitized)
			}
		default:
			return nil, false
		}
	}
	if !hasProxyURL {
		return nil, false
	}
	out["NO_PROXY"] = noProxy
	out["no_proxy"] = noProxy
	return out, true
}
