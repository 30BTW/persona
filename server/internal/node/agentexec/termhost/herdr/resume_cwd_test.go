package herdr

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
)

type claudeBuildStub struct {
	BuildDeps
	shell string
	ps    bool
}

func (s claudeBuildStub) Bin() string         { return "/opt/persona/personad" }
func (s claudeBuildStub) Home() string        { return "/home/me" }
func (s claudeBuildStub) Dir() string         { return "/home/me/.persona" }
func (s claudeBuildStub) Logf(string, ...any) {}
func (s claudeBuildStub) PSQuote(v string) string {
	return "'" + strings.ReplaceAll(v, "'", "''") + "'"
}
func (s claudeBuildStub) LauncherQ(name string, _ func(string) string) string { return name }
func (s claudeBuildStub) LauncherIn(name, dir string, q func(string) string) string {
	return "CLAUDE_CONFIG_DIR=" + q(dir) + " " + name
}
func (s claudeBuildStub) PluginDir() string                            { return "" }
func (s claudeBuildStub) WriteMCPConfig() error                        { return nil }
func (s claudeBuildStub) MCPConfigPath() string                        { return "/home/me/.persona/mcp.json" }
func (s claudeBuildStub) AllowedTools(string) string                   { return "mcp__persona__x" }
func (s claudeBuildStub) MCPSuffix(Launch, func(string) string) string { return "" }
func (s claudeBuildStub) ValidModes(string, string) error              { return nil }
func (s claudeBuildStub) PlanThenFlags(string, string) string          { return "" }
func (s claudeBuildStub) PaneShell() string                            { return s.shell }
func (s claudeBuildStub) RestoreShells(string) []string                { return []string{s.shell} }
func (s claudeBuildStub) PSPane(...string) bool                        { return s.ps }
func (s claudeBuildStub) TakesAssign(...string) bool                   { return !s.ps }
func (s claudeBuildStub) HerdrAgentName(kind string) string            { return kind }
func (s claudeBuildStub) WithHerdrAgent(agent, cmd string) string {
	if agent == "" {
		return cmd
	}
	return "HERDR_AGENT=" + agent + " " + cmd
}
func (s claudeBuildStub) AgentCommand(cmd string, q func(string) string, shells ...string) string {
	for _, sh := range shells {
		if strings.TrimPrefix(filepath.Base(sh), "-") == "fish" {
			return "PERSONA_HOME=" + q(s.Dir()) + " " + cmd
		}
	}
	return "unset A && PERSONA_HOME=" + q(s.Dir()) + " " + cmd
}
func (s claudeBuildStub) AgentStartCommand(cmd string, _ func(string) string, _ ...string) string {
	return "$env:PERSONA_HOME='C:\\persona'; " + cmd
}

// ClaudeResumeArgv prepends cd OUTSIDE AgentCommand so PERSONA_HOME/HERDR_AGENT/CLAUDE_CONFIG_DIR
// stay bound to claude rather than cd, with zero apostrophes on POSIX/fish/nu shells.
func TestClaudeResumeArgvWithDriftedResumeCwd(t *testing.T) {
	const id = "0d000000-0000-4000-8000-000000000001"
	spec := Launch{
		Launcher:  "claude",
		ConfigDir: "/home/me/.claude-qwen4",
		ResumeCwd: "/home/me/start proj",
	}

	for _, tc := range []struct {
		name       string
		shell      string
		wantPrefix string
	}{
		{"bash", "/bin/bash", `cd "/home/me/start proj" && unset A && PERSONA_HOME=/home/me/.persona HERDR_AGENT=claude CLAUDE_CONFIG_DIR=/home/me/.claude-qwen4 claude --resume ` + id},
		{"fish", "/usr/bin/fish", `cd "/home/me/start proj" && PERSONA_HOME=/home/me/.persona HERDR_AGENT=claude CLAUDE_CONFIG_DIR=/home/me/.claude-qwen4 claude --resume ` + id},
		{"nu", "/usr/bin/nu", `cd "/home/me/start proj"; unset A && PERSONA_HOME=/home/me/.persona HERDR_AGENT=claude CLAUDE_CONFIG_DIR=/home/me/.claude-qwen4 claude --resume ` + id},
	} {
		t.Run(tc.name, func(t *testing.T) {
			argv, ok := ClaudeResumeArgv(claudeBuildStub{shell: tc.shell}, spec, id)
			if !ok || len(argv) != 2 || argv[0] != "eval" {
				t.Fatalf("argv = %q ok=%v", argv, ok)
			}
			if !strings.HasPrefix(argv[1], tc.wantPrefix) {
				t.Fatalf("argv[1] = %q\nwant prefix %q", argv[1], tc.wantPrefix)
			}
			if strings.Contains(argv[1], "'") {
				t.Fatalf("apostrophe in resume_argv: %q", argv[1])
			}
		})
	}

	// PowerShell cd helper uses Set-Location -LiteralPath ... -ErrorAction Stop.
	stubPS := claudeBuildStub{shell: "pwsh", ps: true}
	if got := cdResumeCommand(stubPS, `C:\start proj`, "claude --resume "+id, stubPS.PSQuote, "pwsh"); got != `Set-Location -LiteralPath 'C:\start proj' -ErrorAction Stop; claude --resume `+id {
		t.Errorf("powershell cdResumeCommand = %q", got)
	}
}

type fakeBackfillReporter struct {
	mu      sync.Mutex
	reports []struct {
		pane string
		argv []string
	}
}

func (r *fakeBackfillReporter) ServerID(context.Context, host.PaneRef) string      { return "srv-1" }
func (r *fakeBackfillReporter) ServerVersion(context.Context, host.PaneRef) string { return "0.9.9" }
func (r *fakeBackfillReporter) PaneReportResume(_ context.Context, p host.PaneRef, _, _, _ string, argv []string) error {
	r.mu.Lock()
	r.reports = append(r.reports, struct {
		pane string
		argv []string
	}{pane: p.ID, argv: append([]string(nil), argv...)})
	r.mu.Unlock()
	return nil
}

type fakeBackfillDeps struct {
	claudeBuildStub
	mu       sync.Mutex
	launches map[string]Launch
	states   map[string]BackfillState
	panes    map[string]string
	wg       sync.WaitGroup
	locks    ResumeLocks
}

func (d *fakeBackfillDeps) LockNode()                                       { d.mu.Lock() }
func (d *fakeBackfillDeps) UnlockNode()                                     { d.mu.Unlock() }
func (d *fakeBackfillDeps) Launches() map[string]Launch                     { return d.launches }
func (d *fakeBackfillDeps) EnsureLaunches()                                 {}
func (d *fakeBackfillDeps) ResumeLock(pane string) func()                   { return d.locks.Lock(pane) }
func (d *fakeBackfillDeps) WaitAdd(delta int)                               { d.wg.Add(delta) }
func (d *fakeBackfillDeps) WaitDone()                                       { d.wg.Done() }
func (d *fakeBackfillDeps) HerdrPaneReporter(string) (ResumeReporter, bool) { return nil, false }
func (d *fakeBackfillDeps) UpdatePersonaTabMove(context.Context, ResumeReporter, string, string, string) {
}
func (d *fakeBackfillDeps) DroppedResumeSeen(string) bool                  { return false }
func (d *fakeBackfillDeps) MarkDroppedResume(string)                       {}
func (d *fakeBackfillDeps) PaneSession(pane string) string                 { return d.panes[pane] }
func (d *fakeBackfillDeps) LayoutTabTokens() map[string]string             { return nil }
func (d *fakeBackfillDeps) TabMark(string) (string, bool)                  { return "", false }
func (d *fakeBackfillDeps) OtherSession(host.Agent) string                 { return "" }
func (d *fakeBackfillDeps) LauncherAgentType(string) string                { return "" }
func (d *fakeBackfillDeps) AgyConversation(string, string) string          { return "" }
func (d *fakeBackfillDeps) NoteAgyConversationMode(string, string, string) {}
func (d *fakeBackfillDeps) EnsureAgyHooksForLaunch()                       {}
func (d *fakeBackfillDeps) HookConfigured() bool                           { return false }
func (d *fakeBackfillDeps) HookEnvVar() string                             { return "" }
func (d *fakeBackfillDeps) RefuseBareResumeArgv() []string                 { return nil }
func (d *fakeBackfillDeps) IsManagedLauncher(string) bool                  { return false }
func (d *fakeBackfillDeps) StateView(id string) (BackfillState, bool) {
	st, ok := d.states[id]
	return st, ok
}
func (d *fakeBackfillDeps) ClaudeStartSettings(context.Context, string, string, string, ...string) (string, string) {
	return "", ""
}
func (d *fakeBackfillDeps) ClaudePowerShellStartSettings(_ context.Context, _, _, settings string) (string, error) {
	return settings, nil
}
func (d *fakeBackfillDeps) ClaudeModelArg(string, string) string    { return "" }
func (d *fakeBackfillDeps) ClaudeLoadsPlugins(context.Context) bool { return false }
func (d *fakeBackfillDeps) LiveRepliesPlugin(string) string         { return "" }
func (d *fakeBackfillDeps) ApplySpaceClaudeLaunch(_ context.Context, _, _, settings string, dirs []string) (string, []string, error) {
	return settings, dirs, nil
}
func (d *fakeBackfillDeps) ClaudeReadonlyStartSettings(settings string) (string, error) {
	return settings, nil
}
func (d *fakeBackfillDeps) VisitorClaudeSettings(_, _, _, settings string, _ bool) (string, error) {
	return settings, nil
}
func (d *fakeBackfillDeps) RestorePersonaTab(context.Context, ResumeReporter, string, string) {}
func (d *fakeBackfillDeps) BackfillClaudeMode(string, bool, bool, bool) string                { return "" }

// Backfill resolves non-default CLAUDE_CONFIG_DIR and drifted ResumeCwd both during
// cold backfill and when an already-held Claude pane later cd's into another directory,
// without re-reporting on steady polls or re-checking unchanged symlinked cwds.
func TestBackfillInfersProfileAndCdOnDriftedCwd(t *testing.T) {
	const (
		idCold  = "0d000000-0000-4000-8000-000000000011"
		idLive  = "0d000000-0000-4000-8000-000000000012"
		start   = "/home/me/start-proj"
		drifted = "/home/me/drifted-proj"
		profile = "/home/me/.claude-qwen4"
	)
	deps := &fakeBackfillDeps{
		claudeBuildStub: claudeBuildStub{shell: "/bin/bash"},
		launches:        map[string]Launch{},
		panes: map[string]string{
			"w1:p9":  idCold,
			"w1:p10": idLive,
		},
		states: map[string]BackfillState{
			idCold: {Launcher: "claude", Cwd: drifted},
			idLive: {Launcher: "claude", ConfigDir: profile, Cwd: start},
		},
	}
	rep := &fakeBackfillReporter{}
	calls := 0
	resolve := func(id, _, _, paneCwd string) (string, string) {
		calls++
		if paneCwd == drifted {
			return profile, start
		}
		return profile, ""
	}

	// 1. Cold backfill: empty ConfigDir + drifted cwd gets both CLAUDE_CONFIG_DIR and cd prefix.
	Backfill(deps, []host.Agent{
		{Agent: "claude", PaneID: "w1:p9", Cwd: drifted},
	}, rep, func(string) bool { return false }, resolve)
	deps.wg.Wait()
	if len(rep.reports) != 1 || rep.reports[0].pane != "w1:p9" {
		t.Fatalf("cold backfill reports = %+v", rep.reports)
	}
	gotCold := rep.reports[0].argv[1]
	if !strings.HasPrefix(gotCold, "cd "+Dquote(start)+" && ") || !strings.Contains(gotCold, "CLAUDE_CONFIG_DIR="+profile) {
		t.Fatalf("cold backfill argv = %q", gotCold)
	}

	// 2. Live drift: held in start (no cd), then pane cd's to drifted -> re-reports with cd prefix.
	rep.reports = nil
	Backfill(deps, []host.Agent{
		{Agent: "claude", PaneID: "w1:p10", Cwd: start},
	}, rep, func(string) bool { return false }, resolve)
	deps.wg.Wait()
	if len(rep.reports) != 1 || strings.HasPrefix(rep.reports[0].argv[1], "cd ") {
		t.Fatalf("initial non-drifted report should not prepend cd: %+v", rep.reports)
	}

	// Unresolved/symlink-equivalent drift is memoized via driftCheckedCwd and does not busy-loop.
	rep.reports = nil
	callsBefore := calls
	Backfill(deps, []host.Agent{
		{Agent: "claude", PaneID: "w1:p10", Cwd: "/home/me/start-link"},
	}, rep, func(string) bool { return false }, resolve)
	deps.wg.Wait()
	if calls != callsBefore+1 || len(rep.reports) != 0 {
		t.Fatalf("first symlink check: calls=%d (before=%d) reports=%+v", calls, callsBefore, rep.reports)
	}
	Backfill(deps, []host.Agent{
		{Agent: "claude", PaneID: "w1:p10", Cwd: "/home/me/start-link"},
	}, rep, func(string) bool { return false }, resolve)
	deps.wg.Wait()
	if calls != callsBefore+1 {
		t.Fatalf("steady symlink poll re-ran resolver: calls=%d want %d", calls, callsBefore+1)
	}

	// Real drift to driftedDir triggers re-report with cd prefix, then steady polls stay quiet.
	Backfill(deps, []host.Agent{
		{Agent: "claude", PaneID: "w1:p10", Cwd: drifted},
	}, rep, func(string) bool { return false }, resolve)
	deps.wg.Wait()
	if len(rep.reports) != 1 || !strings.HasPrefix(rep.reports[0].argv[1], "cd "+Dquote(start)+" && ") {
		t.Fatalf("drifted pane did not re-report cd: %+v", rep.reports)
	}
	rep.reports = nil
	Backfill(deps, []host.Agent{
		{Agent: "claude", PaneID: "w1:p10", Cwd: drifted},
	}, rep, func(string) bool { return false }, resolve)
	deps.wg.Wait()
	if len(rep.reports) != 0 {
		t.Fatalf("steady drifted pane re-reported unexpectedly: %+v", rep.reports)
	}
}
