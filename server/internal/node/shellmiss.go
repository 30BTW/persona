package node

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
)

// A start types its command into a new tab whose shell is not the one the launchers were listed in (#1642): herdr's
// panes may run in a container whose ~/.bashrc returns early, another shell than the node's login shell, or a bash
// login shell that reads ~/.bash_profile. That shell answers the command it cannot run with a line of its own within
// a second, and claude never comes; without reading that line the start waited claudeStartWait and blamed a busy
// machine. shellMisses reads those lines, startProbe decides which of them ends the start, and how.

// What a start's screen says the tab's shell could not run is read in nodekit (shellmiss_screen.go).
type shellMiss = nodekit.ShellMiss

const (
	missNotFound   = nodekit.ShellMissNotFound
	missNoSuchFile = nodekit.ShellMissNoSuchFile
	missPermission = nodekit.ShellMissPermission
)

var mayHaveShellMiss = nodekit.MayHaveShellMiss

// startProbe is what waitReady looks for on a start's screen while claude has not come: the tab's shell saying it
// cannot run the start's command (#1642).
type startProbe struct {
	anchor    string // the session id, which the typed command holds
	program   string // the command's first word: the launcher's name, or the personad of a managed one
	launcher  string // the launcher the start runs
	paneShell string // the shell the tab is thought to run (paneShells), when the line names none; "" unknown
	// listed says whether the node lists launcher (nil: it does), asked only when the tab's shell has no such command:
	// one the login shell does not have either (removed from the rc file, a stale name) is no terminal's problem.
	listed func() bool
	// startFile is the start file the typed line sources ("" when the command was typed out), firstWord the typed
	// line's first word: the shell answering for either one did not take the line itself (rejects, #2570).
	startFile, firstWord string
	// acceptBypass: the start asked Claude for bypass itself (--permission-mode bypassPermissions, or a plan that goes on
	// in bypass), the user's choice in Persona, so waitReady accepts Claude Code's Bypass Permissions confirmation.
	acceptBypass bool
	// declineExternalImports is set for starts inside the node's disposable plugin worktrees.
	declineExternalImports bool
}

// typed has the probe know the line a start typed (typedStart): the start file it sources and its first word.
func (p *startProbe) typed(t *typedStart) {
	if p == nil || t == nil {
		return
	}
	p.startFile = t.path
	if f := strings.Fields(t.line); len(f) > 0 {
		p.firstWord = f[0]
	}
}

// startLineRejected is the error of a start whose typed line the tab's shell did not take: something before the shell's
// line editor (a startup question reading one key) ate its first characters, and the shell answered for the rest
// (#2570). Nothing ran: the start may type the line again (control.go).
type startLineRejected struct{ line string }

func (e *startLineRejected) Error() string {
	return fmt.Sprintf("the new tab's shell did not take the start line: it printed %q", e.line)
}

// rejects: m, a not-found line after the start's typed line, is the shell answering for that line with its head cut
// off: the start file itself (". " eaten, the file is not executable), or a tail of the line's first word ("nset"
// for "unset").
func (p *startProbe) rejects(m shellMiss) bool {
	if !m.AfterLast() {
		return false
	}
	if p.startFile != "" && (m.Word() == p.startFile || strings.Trim(m.Word(), `'"`) == p.startFile) {
		return true
	}
	return p.firstWord != "" && m.Word() != "" && len(m.Word()) < len(p.firstWord) && strings.HasSuffix(p.firstWord, m.Word())
}

// knows: word is a command the start's own line runs, which only that line's not-found line names in another language:
// the start's program, claude, the start file, or a tail of the typed line's first word (rejects).
func (p *startProbe) knows(word string) bool {
	switch {
	case word == p.program, filepath.Base(word) == "claude":
		return true
	case p.startFile != "" && word == p.startFile:
		return true
	}
	return p.firstWord != "" && len(word) < len(p.firstWord) && strings.HasSuffix(p.firstWord, word)
}

// mayBeRejected: the screen has a word of a POSIX shell's parse error or ends on a continuation prompt.
func mayBeRejected(screen string) bool { return nodekit.MayBeRejected(screen, "") }

// mayBeRejected adds PowerShell's words for a start that typed the PowerShell handoff.
func (p *startProbe) mayBeRejected(screen string) bool {
	return p != nil && nodekit.MayBeRejected(screen, p.firstWord) || mayBeRejected(screen)
}

// rejectedLine is the line of screen saying the shell did not take the start's typed line as it was ("" for none).
func (p *startProbe) rejectedLine(screen string) string {
	if p == nil {
		return ""
	}
	return nodekit.RejectedLine(screen, p.anchor, p.firstWord)
}

// probeFor is the probe of a start of launcher under session id id, typed into a tab whose shells are shells.
func (n *Node) probeFor(ctx context.Context, id, launcher string, shells []string) *startProbe {
	program := launcher
	if _, ok := n.managed.Launcher(launcher); ok {
		program = n.bin
	}
	shell := ""
	for _, sh := range shells {
		if sh == windowsGitBashShell {
			shell = "bash"
			break
		}
		if sh != "" { // herdr on Windows names none
			shell = strings.TrimSuffix(strings.TrimPrefix(filepath.Base(sh), "-"), ".exe")
			break
		}
	}
	return &startProbe{anchor: id, program: program, launcher: launcher, paneShell: shell,
		listed: func() bool { return n.launcherListed(ctx, launcher) }}
}

// launcherListed: the node has launcher (plain claude, a managed one, a runtime's, one its login shell lists; the
// list a minute old at most). A list that cannot be read says nothing: taken as listed.
func (n *Node) launcherListed(ctx context.Context, name string) bool {
	if name == "claude" || name == traexAgent {
		return true
	}
	if _, ok := n.managed.Launcher(name); ok {
		return true
	}
	if n.runtimes.launcherRuntime(name) != nil {
		return true
	}
	list, err := n.launchers(ctx)
	return err != nil || slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == name })
}

// verdict is what screen says of the start: the refusal it ends with (nil: none yet), and the last other not-found
// line after the command, for the timeout to name. shellBack says the tab's shell is back in front (or that the host
// cannot tell): a missing claude ends the start only then, since a launcher may go on after its first try.
func (p *startProbe) verdict(screen string, shellBack func() bool) (refused error, other string) {
	if strings.HasSuffix(p.startFile, ".ps1") {
		marker := "__PERSONA_START_EXIT__:" + filepath.Base(p.startFile) + ":"
		if _, rest, ok := strings.Cut(screen, marker); ok && shellBack() {
			code, _, _ := strings.Cut(rest, "\n")
			return refusal("launcher_failed", "The Windows Agent exited before becoming ready (exit "+strings.TrimSpace(code)+")", map[string]any{"launcher": p.launcher}), ""
		}
	}
	// `personad launch` found no program for a local launcher: its own line, after the typed command.
	if program, line, ok := nodekit.LocalProgramMiss(screen, p.anchor, p.launcher); ok {
		return refusal(proto.CodeLauncherMissing, line, map[string]any{"launcher": p.launcher, "program": program}), ""
	}
	for _, m := range nodekit.ShellMisses(screen, p.anchor, p.knows, p.startFile) {
		switch {
		case p.rejects(m):
			return &startLineRejected{line: m.Line()}, ""
		case m.Word() == p.program:
			// The command itself: only it can print its own name back, wherever the line is (fish reprints the
			// command after its error).
			if p.launcher == "claude" {
				return p.refusal(proto.CodeClaudeMissing, m), ""
			}
			return p.refusal(proto.CodeLauncherMissing, m), ""
		case m.AfterLast() && filepath.Base(m.Word()) == "claude":
			if shellBack() {
				return p.refusal(proto.CodeClaudeMissing, m), ""
			}
		case m.AfterLast():
			other = m.Line() // an rc file's or PROMPT_COMMAND's noise, or a command the launcher runs first
		}
	}
	return nil, other
}

// startMissWhere is the refusal data's where of a start the tab's shell could not run: the error is the terminal's,
// not the launcher's as the login shell has it (the hub words it so, and launcher health keeps it apart).
const startMissWhere = "terminal"

// refusal is the coded start refusal of m (docs/protocol/protocol.md "Error body"): the hub says it in the user's language
// with the launcher, the shell that could not run it and the shell the launchers are listed in (apierr.explain). A
// launcher the node does not list either is plain launcher_missing: gone from the login shell too, not the terminal's.
func (p *startProbe) refusal(code string, m shellMiss) error {
	pane := m.Shell()
	if pane == "" {
		pane = p.paneShell
	}
	tab := "the new tab's shell" // "the new tab's shell (bash)"
	if pane != "" {
		tab += " (" + pane + ")"
	}
	if code == proto.CodeLauncherMissing && m.Kind() == missNotFound && p.listed != nil && !p.listed() {
		return refusal(code, fmt.Sprintf("%s has no command %s: it printed %q, and this computer does not list that launcher either "+
			"(removed, or renamed?)", tab, m.Word(), m.Line()), map[string]any{"launcher": p.launcher, "missing": m.Word(), "line": m.Line()})
	}
	lshell, rc := launcherShell()
	var msg string
	switch {
	case code == proto.CodeClaudeMissing && p.launcher != "claude":
		msg = fmt.Sprintf("launcher %s ran in the new tab, but %s cannot find %s: it printed %q. "+
			"Install Claude Code where that shell finds it, or put it on that shell's PATH", p.launcher, tab, m.Word(), m.Line())
	case code == proto.CodeClaudeMissing:
		msg = fmt.Sprintf("%s cannot find %s: it printed %q. Persona finds it from %s (%s); "+
			"install Claude Code where the terminal's shell finds it, or put it on that shell's PATH", tab, m.Word(), m.Line(), lshell, rc)
	case m.Kind() != missNotFound:
		msg = fmt.Sprintf("%s cannot run %s, which starts launcher %s: it printed %q. "+
			"The terminal runs where that file is missing or cannot be run (a container, another user?)", tab, m.Word(), p.launcher, m.Line())
	default:
		msg = fmt.Sprintf("%s has no command %s: it printed %q. Persona lists launchers from %s (%s), "+
			"which has it; the terminal's shell reads other startup files (another shell, a container, or an rc file that returns early). "+
			"Define %s where the terminal's shell reads it, or add it to Persona as a model provider", tab, m.Word(), m.Line(), lshell, rc, p.launcher)
	}
	data := map[string]any{"launcher": p.launcher, "missing": m.Word(), "kind": m.Kind(), "line": m.Line(),
		"launcher_shell": lshell, "rc_file": rc, "where": startMissWhere}
	if pane != "" { // the hub says "the default shell" without it
		data["pane_shell"] = pane
	}
	return refusal(code, msg, data)
}

// shellBackOrUnknown: the pane's host names only shells in front of it, or cannot say what is in front.
func (n *Node) shellBackOrUnknown(ctx context.Context, pane string) bool {
	h, ref, err := n.paneHost(pane)
	if err != nil {
		return true
	}
	f, ok := h.(host.ForegroundNamer)
	if !ok {
		return true
	}
	names, err := f.PaneForeground(ctx, ref)
	if err != nil || len(names) == 0 {
		return true
	}
	for _, name := range names {
		if !paneShellProgram(name) {
			return false
		}
	}
	return true
}
