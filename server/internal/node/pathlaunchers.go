package node

import (
	"context"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"mvdan.cc/sh/v3/syntax"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// Wrapper scripts on PATH (#5954, #18891) let a user launch Claude Code, Codex, or Antigravity from an executable file.
// The launcher list takes them as launchers of source "path". Their text is only ever read, never run: the probe's
// stubs are shell functions, which a script (another process) does not see, so running one would start the real
// agent. What the probe would have found comes from the text instead (scriptProbe); the probe itself reports a
// launcher the shell finds as a file rather than run it (probeScript), whether or not the list has it.

// scriptHeadLines: how much of a file is read for the agent command, its first screen.
const scriptHeadLines = 40

// scriptMaxSize: anything bigger is no wrapper (a binary, a whole program) and is not opened.
const scriptMaxSize = 64 << 10

// scriptHeadSize: how much of a file is read at most, more than its first screen ever takes.
const scriptHeadSize = 16 << 10

// pathScanTimeout: how long a scan of PATH may take (a directory on a network mount that hangs); past it the last
// scan's scripts stand.
var pathScanTimeout = 3 * time.Second

// notScriptLaunchers are names that stand for an agent itself, never a wrapper's.
var notScriptLaunchers = []string{"claude", "codex", traexAgent, "omp", agyAgent, "dsh"}

type pathScan struct {
	list     []proto.Launcher
	settings map[string]string
	files    map[string]string
	agyEnvs  map[string]map[string]string
}

var lastPathScan struct {
	sync.Mutex
	running bool // a scan that ran out of time has not come back: no other starts until it does
	got     *pathScan
}

// pathLaunchers lists the first executable wrapper of each name on pathVar, skipping names shadowed by a function
// or alias. It returns Claude's --settings and each script's path keyed by name. On timeout it returns the last scan.
func pathLaunchers(pathVar string, taken map[string]bool) (list []proto.Launcher, settings, files map[string]string) {
	list, settings, files, _ = pathLaunchersWithAgyEnv(pathVar, taken)
	return list, settings, files
}

func pathLaunchersWithAgyEnv(pathVar string, taken map[string]bool) (list []proto.Launcher, settings, files map[string]string, agyEnvs map[string]map[string]string) {
	lastPathScan.Lock()
	defer lastPathScan.Unlock()
	if lastPathScan.running {
		return lastPathScan.got.resultWithAgyEnv(taken)
	}
	var s *pathScan // this call's own: another call's scan, still in its time, may be of another PATH
	late, ended := false, make(chan struct{})
	go func() {
		got := scanPath(pathVar, taken)
		lastPathScan.Lock()
		s, lastPathScan.got, lastPathScan.running = got, got, lastPathScan.running && !late
		lastPathScan.Unlock()
		close(ended)
	}()
	lastPathScan.Unlock() // while it scans; held again for the result
	select {
	case <-ended:
	case <-time.After(pathScanTimeout):
	}
	lastPathScan.Lock()
	if s == nil { // it ran out of time: this call and the ones after it get the last scan's scripts until it is back
		late, lastPathScan.running = true, true
		return lastPathScan.got.resultWithAgyEnv(taken)
	}
	return s.resultWithAgyEnv(taken)
}

// result is the scan without the names taken now (a function defined since it ran is what the shell runs).
func (s *pathScan) result(taken map[string]bool) ([]proto.Launcher, map[string]string, map[string]string) {
	list, settings, files, _ := s.resultWithAgyEnv(taken)
	return list, settings, files
}

func (s *pathScan) resultWithAgyEnv(taken map[string]bool) ([]proto.Launcher, map[string]string, map[string]string, map[string]map[string]string) {
	if s == nil {
		return nil, map[string]string{}, map[string]string{}, map[string]map[string]string{}
	}
	list := slices.DeleteFunc(slices.Clone(s.list), func(l proto.Launcher) bool { return taken[l.Name] })
	settings, files := mapsClone(s.settings), mapsClone(s.files)
	agyEnvs := maps.Clone(s.agyEnvs)
	for name := range taken {
		delete(settings, name)
		delete(files, name)
		delete(agyEnvs, name)
	}
	return list, settings, files, agyEnvs
}

func mapsClone(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func scanPath(pathVar string, taken map[string]bool) *pathScan {
	s := &pathScan{settings: map[string]string{}, files: map[string]string{}, agyEnvs: map[string]map[string]string{}}
	first := map[string]bool{}
	seenDir := map[string]bool{}
	for _, dir := range filepath.SplitList(pathVar) {
		if !filepath.IsAbs(dir) || seenDir[dir] {
			continue // "" and "." are the current directory, which says nothing about this machine
		}
		seenDir[dir] = true
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			name := e.Name()
			if first[name] || !shellcmd.NameRe.MatchString(name) || !(e.Type().IsRegular() || e.Type()&fs.ModeSymlink != 0) {
				continue
			}
			path := filepath.Join(dir, name)
			st, err := os.Stat(path) // a link (to a dotfiles checkout) counts as what it points to
			if err != nil || !st.Mode().IsRegular() || st.Mode()&0o111 == 0 {
				continue
			}
			first[name] = true // what the shell runs for name; a later directory's file of that name never runs
			if taken[name] || slices.Contains(notScriptLaunchers, name) || st.Size() > scriptMaxSize {
				continue
			}
			head, err := scriptHead(path)
			if err != nil {
				continue
			}
			w, ok := parsePathWrapper(path, head, userHome())
			if !ok {
				continue
			}
			l := proto.Launcher{Name: name, Model: w.model(), Source: "path"}
			if w.agent == "codex" {
				l.Agent, l.PromptOptional, l.RunHere = "codex", true, true
				l.ReadonlyUnsupported = w.codexReadonlyUnsupported()
				if dir := w.env["CODEX_HOME"]; filepath.IsAbs(dir) {
					l.QuotaScope = quotaProfileScope("codex", filepath.Clean(dir))
				}
			} else if w.agent == agyAgent {
				l.Agent, l.RunHere = agyAgent, true
				l.RemoteAgent = slices.Contains(w.args, agyRemoteAgentFlag)
				if env, ok := agyWrapperChannelEnv(w); ok {
					s.agyEnvs[name] = env
				}
			} else {
				l.BaseURL = w.shown("ANTHROPIC_BASE_URL")
				l.ConfigDir = shellcmd.LiteralPath(w.env["CLAUDE_CONFIG_DIR"], userHome())
				if w.settings != "" {
					s.settings[name] = w.settings
				}
			}
			s.list = append(s.list, l)
			s.files[name] = path
		}
	}
	slices.SortFunc(s.list, func(a, b proto.Launcher) int { return strings.Compare(a.Name, b.Name) })
	return s
}

// scriptHead is a script's first scriptHeadLines lines; an error for what is no script (no #!, or binary).
func scriptHead(path string) (string, error) {
	return nodekit.ReadScriptHead(path, scriptHeadLines, scriptHeadSize)
}

// wrapper is what a wrapper script's text says about the agent it starts.
type wrapper struct {
	agent      string            // empty for a forwarded Claude helper
	program    string            // resolved absolute target program when statically known
	helperPath string            // resolved helper path for forwarded wrappers
	env        map[string]string // exported variables and assignments in front of the command
	args       []string          // the agent's arguments, "$@" where the script's own go
	settings   string            // Claude's own --settings (the last one, as Claude Code takes it)
	// branch: the command may be skipped at runtime.
	branch     bool
	envUnknown bool // the script may have changed inherited variables the probe cannot reconstruct
}

func parseCodexWrapper(path, head, home string) (wrapper, bool) {
	if home == "" {
		home = userHome()
	}
	program, helperPath, env, args, envUnknown, branch, _, ok := nodekit.ParseCodexScript(
		path, head, home, scriptHead, scriptMaxSize, scriptHeadSize,
	)
	if !ok {
		return wrapper{}, false
	}
	return wrapper{
		agent:      "codex",
		program:    program,
		helperPath: helperPath,
		env:        env,
		args:       args,
		branch:     branch,
		envUnknown: envUnknown,
	}, true
}

func parsePathWrapper(path, head, home string) (wrapper, bool) {
	if w, ok := parseCodexWrapper(path, head, home); ok {
		return w, true
	}
	if w, ok := wrapperScript(head); ok {
		return w, true
	}
	return forwardedClaudeWrapper(path, head, home)
}

func codexScriptWrapper(path string) (wrapper, bool) {
	head, err := scriptHead(path)
	if err != nil {
		return wrapper{}, false
	}
	return parseCodexWrapper(path, head, userHome())
}

func codexScriptHasRemote(path, home string) bool {
	_, hasRemote, _, _ := codexScriptStaticAudit(path, home)
	return hasRemote
}

func codexScriptStaticAudit(path, home string) (readonlyConflict, hasRemote, setsHome, unverified bool) {
	if home == "" {
		home = userHome()
	}
	return nodekit.AuditCodexScriptFile(path, home, scriptMaxSize, scriptHeadSize, scriptHeadLines, codexdiscovery.IsCLIExecutable)
}

func scriptProbeFingerprint(path, home string) string {
	if home == "" {
		home = userHome()
	}
	return nodekit.ScriptProbeFingerprint(path, home, scriptHead, scriptMaxSize)
}

func agyWrapperChannelEnv(w wrapper) (map[string]string, bool) {
	if w.agent != agyAgent {
		return nil, false
	}
	return agy.WrapperChannelEnv(w.branch, w.envUnknown, w.env, w.args)
}

// shown is the variable k as the list shows it: "" when the text alone does not say (another variable, a command's
// output), never a guess.
func (w wrapper) shown(k string) string {
	if v := w.env[k]; !strings.ContainsAny(v, "$`") {
		return v
	}
	return ""
}

// model returns the fixed model flag value and also checks ANTHROPIC_MODEL for Claude.
func (w wrapper) model() string {
	if w.agent == "codex" {
		return nodekit.CodexWrapperModel(w.args)
	}
	for i, a := range w.args {
		if a == "--model" && i+1 < len(w.args) && !strings.ContainsAny(w.args[i+1], "$`") {
			return w.args[i+1]
		}
		if m, ok := strings.CutPrefix(a, "--model="); ok && !strings.ContainsAny(m, "$`") {
			return m
		}
	}
	if w.agent != "claude" && w.agent != "" {
		return ""
	}
	return w.shown("ANTHROPIC_MODEL")
}

// forwardsArgs: "$@" (or $*) among claude's arguments, which every wrapper Persona can start through has: the start
// passes its own (the session, the settings with Persona's hooks) after the launcher's name.
func forwardsArgs(args []string) bool {
	return slices.ContainsFunc(args, isScriptArgs)
}

func isScriptArgs(a string) bool { return a == "$@" || a == "${@}" || a == "$*" || a == "${*}" }

// fixedAgyArgs accepts interactive options and optionally the script's forwarded arguments. --remote-agent runs the
// conversations on remote agents; --project then names the remote project, a literal agyRemoteProjectRe accepts, and
// only beside --remote-agent (agy's local --project is not something a launcher picks).
func fixedAgyArgs(args []string, script bool) bool {
	remote, project := false, false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--sandbox" || arg == "--dangerously-skip-permissions" || script && isScriptArgs(arg) {
			continue
		}
		if arg == agyRemoteAgentFlag {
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
		if value == "" || strings.HasPrefix(value, "-") || isScriptArgs(value) {
			return false
		}
		if flag == "--project" && !agyRemoteProjectRe.MatchString(value) {
			return false
		}
	}
	return remote || !project
}

// finalForwardedCall verifies that the candidate is a standalone final command and forwards each argument intact.
// The line scanner alone cannot distinguish a quoted literal from an expansion or see a pipeline across lines.
func finalForwardedCall(text string, line int, segment string) bool {
	tree, err := syntax.NewParser().Parse(strings.NewReader(text), "")
	if err != nil || len(tree.Stmts) == 0 {
		return false
	}
	stmt := tree.Stmts[len(tree.Stmts)-1]
	call, ok := stmt.Cmd.(*syntax.CallExpr)
	if !ok || int(stmt.Pos().Line()) != line || stmt.Background || stmt.Coprocess || stmt.Negated || len(stmt.Redirs) != 0 {
		return false
	}
	raw := text[stmt.Pos().Offset():call.End().Offset()]
	return nodekit.WrapperSegmentMatchesCall(raw, segment) &&
		slices.ContainsFunc(call.Args, func(arg *syntax.Word) bool { return launcherQuotedParam(arg) == "@" })
}

func fixedClaudeArgs(args []string) bool { return nodekit.FixedClaudeWrapperArgs(args) }

// varRef is $NAME or ${NAME}; any other ${…} form (${A:-b}, ${A%/}) is left as written, which makes the value unknown.
var varRef = lazyre.New(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}|\$([A-Za-z_][A-Za-z0-9_]*)`)

// singleQuotedDollar: a line with a $ in single quotes, which the shell keeps as written (the words the line is split
// into have lost their quotes, so its values are not expanded at all).
var singleQuotedDollar = lazyre.New(`'[^']*\$[^']*'`)

// heredocStart: a here-document, whose body lines are text, not commands (<<EOF, <<-'EOF', <<"EOF"; not <<< word).
var heredocStart = lazyre.New(`(?:^|[^<])<<-?\s*['"]?([A-Za-z_][A-Za-z0-9_]*)['"]?`)

// blockOpen / blockClose / blockWords: a branch or a loop and its parts. A claude command inside one may not be what
// runs.
var (
	blockOpen  = []string{"if", "case", "while", "until", "for", "select"}
	blockClose = []string{"fi", "esac", "done"}
	blockWords = []string{"then", "else", "elif", "do"}
)

// wrapperScript reads a script's first screen line by line as the shell would run it top to bottom: assignments and
// exports, unset, then a command running Claude, Codex, or Antigravity through exec, env or command. Each must pass
// the script's arguments on and supply only options of its own. Claude can be inside a branch. Codex and Antigravity
// must be the standalone final command.
func wrapperScript(text string) (wrapper, bool) {
	vars := map[string]string{}
	exported := map[string]bool{}
	var varsUnknown, envUnknown, literalDollar, otherSetup bool
	depth := 0 // how many branches and loops the line is in
	heredoc := ""
	lines := logicalLines(text)
	for li, line := range lines {
		if heredoc != "" {
			if strings.TrimLeft(strings.TrimSpace(line), "\t") == heredoc {
				heredoc = ""
			}
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if m := heredocStart.FindStringSubmatch(line); m != nil {
			otherSetup = true
			heredoc = m[1]
			continue
		}
		literal := singleQuotedDollar.MatchString(line)
		literalDollar = literalDollar || literal || strings.Contains(line, `\$`)
		expand := func(v string) string {
			if literal {
				return v
			}
			return varRef.ReplaceAllStringFunc(v, func(ref string) string {
				m := varRef.FindStringSubmatch(ref)
				if x, ok := vars[m[1]+m[2]]; ok {
					return x
				}
				return ref
			})
		}
		segs, ok := shellcmd.Split(line)
		if !ok {
			otherSetup = true
			continue
		}
		seps := separators(line, segs)
		for si, seg := range segs {
			cmd := seg.Words
			if len(cmd) == 0 {
				continue
			}
			switch {
			case slices.Contains(blockOpen, cmd[0]):
				otherSetup = true
				depth++
				continue // its condition is no command of the script's own
			case slices.Contains(blockClose, cmd[0]):
				depth = max(0, depth-1)
				continue
			case slices.Contains(blockWords, cmd[0]):
				cmd = cmd[1:] // `then exec claude …` on one line: the command after the word
				if len(cmd) == 0 {
					continue
				}
			}
			// After && or ||, or inside a branch or a loop, a command may not run.
			guarded := depth > 0 || si > 0 && (seps[si-1] == "&&" || seps[si-1] == "||")
			switch {
			case cmd[0] == "export":
				varsUnknown = varsUnknown || guarded
				for _, w := range cmd[1:] {
					if k, v, ok := strings.Cut(w, "="); ok && shellcmd.AssignRe.MatchString(w) {
						vars[k], exported[k] = expand(v), true
					} else if shellcmd.NameRe.MatchString(w) {
						exported[w] = true
						if _, known := vars[w]; !known {
							otherSetup = true
						}
					} else {
						otherSetup = true
					}
				}
			case cmd[0] == "unset":
				envUnknown = true
				varsUnknown = varsUnknown || guarded || slices.Contains(cmd[1:], "HOME")
				for _, k := range cmd[1:] {
					delete(vars, k)
					delete(exported, k)
				}
			case !slices.ContainsFunc(cmd, func(w string) bool { return !shellcmd.AssignRe.MatchString(w) }): // A=1 B=2
				varsUnknown = varsUnknown || guarded
				for _, w := range cmd {
					k, v, _ := strings.Cut(w, "=")
					vars[k] = expand(v)
				}
			case cmd[0] == "exit" && !guarded:
				return wrapper{}, false // the script ends before it reaches an agent
			case cmd[0] == "." || cmd[0] == "source" || cmd[0] == "eval":
				varsUnknown = true
			case nodekit.IsSafeWrapperSetCommand(cmd):
				continue
			default:
				words := normalizeWrapperEnv(cmd)
				front := map[string]string{}
				i, reset := shellcmd.CommandEnvironment(words, front)
				if i < 0 {
					otherSetup = true
					continue
				}
				cmdWord := expand(words[i])
				agent := filepath.Base(cmdWord)
				if agent != "claude" && agent != agyAgent {
					otherSetup = true
					if slices.Contains(words[:i], "exec") {
						return wrapper{}, false // the script becomes something else here
					}
					continue
				}
				args := words[i+1:]
				if agent == agyAgent {
					if si != len(segs)-1 || !fixedAgyArgs(args, true) || !finalForwardedCall(strings.Join(lines, "\n"), li+1, seg.Text) {
						if !guarded && slices.Contains(words[:i], "exec") {
							return wrapper{}, false
						}
						continue
					}
				} else if !forwardsArgs(args) || !fixedClaudeArgs(args) || si > 0 && seps[si-1] == "|" || si < len(seps) && seps[si] == "|" {
					return wrapper{}, false
				}
				w := wrapper{agent: agent, env: map[string]string{}, branch: guarded,
					envUnknown: envUnknown || varsUnknown || (agent != "claude" && otherSetup) || reset || envOptions(words[:i])}
				if filepath.IsAbs(cmdWord) && !strings.ContainsAny(cmdWord, "$`") {
					w.program = cmdWord
				}
				if !reset {
					for k := range exported {
						if v, ok := vars[k]; ok {
							w.env[k] = v
						}
					}
				}
				for k, v := range front {
					w.env[k] = expand(v)
				}
				if _, setsHome := w.env["HOME"]; setsHome {
					w.envUnknown = true
				}
				for _, a := range args {
					w.args = append(w.args, expand(a))
				}
				if agent == "claude" && !guarded && !varsUnknown {
					settings := settingsArg(w.args)
					if !strings.ContainsAny(settings, "$`") || !literalDollar && shellcmd.LiteralPath(settings, userHome()) != "" {
						w.settings = settings
					}
				}
				return w, true
			}
		}
	}
	return wrapper{}, false
}

func envOptions(prefix []string) bool { return shellcmd.WrapperEnvOptions(prefix) }

func normalizeWrapperEnv(cmd []string) []string {
	return shellcmd.NormalizeWrapperEnv(cmd, shellcmd.AssignRe.MatchString)
}

func separators(line string, segs []shellcmd.Segment) []string {
	return nodekit.Separators(line, segs)
}

func logicalLines(text string) []string { return nodekit.LogicalLines(text) }

// scriptLauncher is where launcher name's script is when it is one on PATH, "" otherwise. The list is read first when
// it has not been since the node started.
func (n *Node) scriptLauncher(ctx context.Context, name string) string {
	launcherCache.Lock()
	loaded := !launcherCache.at.IsZero()
	launcherCache.Unlock()
	if !loaded {
		_, _ = n.launchers(ctx)
	}
	return n.cachedScriptLauncher(name)
}

func (n *Node) cachedScriptLauncher(name string) string {
	launcherCache.Lock()
	defer launcherCache.Unlock()
	if p := launcherCache.scripts[name]; p != "" {
		return p
	}
	if name == "codex" && !launcherCache.at.IsZero() {
		return launcherCache.codexScript
	}
	return ""
}

func (w wrapper) codexReadonlyUnsupported() bool {
	return w.branch || w.envUnknown || codexReadonlyConflict(w.args) || slices.ContainsFunc(w.args, func(arg string) bool {
		return !isScriptArgs(arg) && strings.ContainsAny(arg, "$`*?[")
	})
}

func codexPathReadonlyUnsupported(path string) bool {
	w, ok := codexScriptWrapper(path)
	return !ok || w.codexReadonlyUnsupported()
}

// scriptProbe is the probe of a wrapper script, read from its text: the agent, its arguments with args in
// place of the script's own, and the environment the script gives it. A value the text does not say (another
// variable, a command's output) is left out rather than passed on as written: it would go to a gateway as a key. A
// command inside a branch is not seen: which one runs, the text cannot say.
func scriptProbe(path string, args []string) (Probe, error) {
	return scriptProbeIn(path, userHome(), args)
}

func scriptProbeIn(path, home string, args []string) (Probe, error) {
	if home == "" {
		home = userHome()
	}
	beforeFP := scriptProbeFingerprint(path, home)
	head, err := scriptHead(path)
	if err != nil {
		return Probe{}, usagequota.ErrProbeUnseen
	}
	w, ok := parseCodexWrapper(path, head, home)
	if !ok {
		w, ok = wrapperScript(head)
	}
	if !ok || w.branch {
		return Probe{}, usagequota.ErrProbeUnseen
	}
	agent := w.agent
	if agent == "" {
		agent = "claude"
	}
	p := Probe{Agent: agent, Env: map[string]string{}, File: path, program: w.program, helperPath: w.helperPath, envUnknown: w.envUnknown}
	if beforeFP != "" && scriptProbeFingerprint(path, home) == beforeFP {
		p.fileFP = beforeFP
	}
	for _, a := range w.args {
		if isScriptArgs(a) {
			p.Args = append(p.Args, args...)
		} else {
			p.Args = append(p.Args, a)
		}
	}
	if agent == "codex" {
		// AST evaluation already expanded unquoted/double-quoted $HOME and kept single-quoted/escaped values literal.
		maps.Copy(p.Env, w.env)
	} else {
		_, setsHome := w.env["HOME"]
		for k, v := range w.env {
			if v == "" || w.shown(k) != "" {
				p.Env[k] = v
			} else if !w.envUnknown && !setsHome {
				if resolved := shellcmd.LiteralPath(v, home); resolved != "" {
					p.Env[k] = resolved
				} else {
					p.envUnknown = true
				}
			} else {
				p.envUnknown = true
			}
		}
	}
	if _, ok := p.Env["HOME"]; ok {
		p.envUnknown = true
	}
	return p, nil
}

// scriptText is a wrapper script for its launcher page: the path (from ~), then its first screen, anything that looks
// like a key or token masked.
func scriptText(path, home string) (string, error) {
	head, err := scriptHead(path)
	if err != nil {
		return "", err
	}
	return "# " + scriptShown(path, home) + "\n" + nodekit.RedactSecrets(strings.TrimSpace(head)), nil
}

// scriptShown is a wrapper script's path as the apps show it: from "~" under home.
func scriptShown(path, home string) string { return nodekit.ScriptShown(path, home) }
