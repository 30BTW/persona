package herdr

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"pgregory.net/rapid"
)

func TestClaudeCommandLineSkipLiveRepliesPreservesGuardrails(t *testing.T) {
	deps := stubVisitorBuildDeps{}
	const (
		hooksDir   = "/home/owner/.persona/claude-hooks"
		displayDir = "/home/owner/.persona/claude-live-replies"
		roDir      = "/home/owner/.persona/ro-hooks"
		skillsDir  = "/home/owner/.persona/skills-plugin"
		sid        = "33333333-3333-4333-8333-333333333301"
	)

	// Default: Display plugin is included alongside Hooks and ReadonlyHooksPlugin.
	normal := ClaudeCommandLine(deps, Launch{
		Launcher:         "claude",
		Hooks:            hooksDir,
		Display:          displayDir,
		DispatchReadonly: true,
		Plugins:          true,
	}, "--session-id "+sid, Dquote)
	if !strings.Contains(normal, "--plugin-dir "+displayDir) {
		t.Fatalf("default ClaudeCommandLine missing live replies plugin: %s", normal)
	}
	if !strings.Contains(normal, "--plugin-dir "+hooksDir) || !strings.Contains(normal, "--plugin-dir "+roDir) {
		t.Fatalf("default ClaudeCommandLine missing hooks/readonly plugin: %s", normal)
	}

	// Defense in depth: SkipLiveReplies suppresses Display even if a caller populates Display,
	// while preserving Hooks, ReadonlyHooksPlugin, and skills Plugins.
	light := ClaudeCommandLine(deps, Launch{
		Launcher:         "claude",
		Hooks:            hooksDir,
		Display:          displayDir,
		SkipLiveReplies:  true,
		DispatchReadonly: true,
		Plugins:          true,
	}, "--session-id "+sid, Dquote)
	if strings.Contains(light, displayDir) {
		t.Fatalf("SkipLiveReplies ClaudeCommandLine leaked live replies plugin: %s", light)
	}
	if !strings.Contains(light, "--plugin-dir "+hooksDir) || !strings.Contains(light, "--plugin-dir "+roDir) || !strings.Contains(light, "--plugin-dir "+skillsDir) {
		t.Fatalf("SkipLiveReplies ClaudeCommandLine dropped non-display plugins: %s", light)
	}
}

func TestRapidClaudeCommandLineSkipLiveRepliesInvariants(t *testing.T) {
	deps := stubVisitorBuildDeps{}
	const (
		hooksDir   = "/home/owner/.persona/claude-hooks"
		displayDir = "/home/owner/.persona/claude-live-replies"
		roDir      = "/home/owner/.persona/ro-hooks"
		sid        = "33333333-3333-4333-8333-333333333302"
	)
	rapid.Check(t, func(rt *rapid.T) {
		hasHooks := rapid.Bool().Draw(rt, "hasHooks")
		hasDisplay := rapid.Bool().Draw(rt, "hasDisplay")
		skipLive := rapid.Bool().Draw(rt, "skipLive")
		readonly := rapid.Bool().Draw(rt, "readonly")
		visitor := rapid.Bool().Draw(rt, "visitor")
		plugins := rapid.Bool().Draw(rt, "plugins")

		spec := Launch{
			Launcher:         "claude",
			DispatchReadonly: readonly,
			Visitor:          visitor,
			Plugins:          plugins,
			SkipLiveReplies:  skipLive,
		}
		if hasHooks {
			spec.Hooks = hooksDir
		}
		if hasDisplay {
			spec.Display = displayDir
		}

		cmd := ClaudeCommandLine(deps, spec, "--session-id "+sid, Dquote)
		wantDisplay := hasDisplay && !skipLive
		if strings.Contains(cmd, "--plugin-dir "+displayDir) != wantDisplay {
			rt.Fatalf("display presence = %v, want %v in %s", !wantDisplay, wantDisplay, cmd)
		}
		if strings.Contains(cmd, "--plugin-dir "+hooksDir) != hasHooks {
			rt.Fatalf("hooks presence changed under skipLive=%v: %s", skipLive, cmd)
		}
		wantReadonly := hasHooks && readonly
		if strings.Contains(cmd, "--plugin-dir "+roDir) != wantReadonly {
			rt.Fatalf("readonly presence changed under skipLive=%v: %s", skipLive, cmd)
		}
	})
}

type backfillSkipLiveDeps struct {
	stubVisitorBuildDeps
	mu           sync.Mutex
	launches     map[string]Launch
	states       map[string]BackfillState
	paneSessions map[string]string
	liveCalls    int
	wg           sync.WaitGroup
	resumeLocks  ResumeLocks
}

func (d *backfillSkipLiveDeps) LockNode()                   { d.mu.Lock() }
func (d *backfillSkipLiveDeps) UnlockNode()                 { d.mu.Unlock() }
func (d *backfillSkipLiveDeps) Launches() map[string]Launch { return d.launches }
func (d *backfillSkipLiveDeps) EnsureLaunches() {
	if d.launches == nil {
		d.launches = map[string]Launch{}
	}
}
func (d *backfillSkipLiveDeps) ResumeLock(pane string) func() { return d.resumeLocks.Lock(pane) }
func (d *backfillSkipLiveDeps) AgyConversation(string, string) string {
	return ""
}
func (d *backfillSkipLiveDeps) NoteAgyConversationMode(string, string, string) {}
func (d *backfillSkipLiveDeps) EnsureAgyHooksForLaunch()                       {}
func (d *backfillSkipLiveDeps) HookConfigured() bool                           { return false }
func (d *backfillSkipLiveDeps) HookEnvVar() string                             { return "" }
func (d *backfillSkipLiveDeps) RefuseBareResumeArgv() []string                 { return nil }
func (d *backfillSkipLiveDeps) IsManagedLauncher(string) bool                  { return false }
func (d *backfillSkipLiveDeps) WaitAdd(delta int)                              { d.wg.Add(delta) }
func (d *backfillSkipLiveDeps) WaitDone()                                      { d.wg.Done() }
func (d *backfillSkipLiveDeps) HerdrPaneReporter(string) (ResumeReporter, bool) {
	return nil, false
}
func (d *backfillSkipLiveDeps) UpdatePersonaTabMove(context.Context, ResumeReporter, string, string, string) {
}
func (d *backfillSkipLiveDeps) DroppedResumeSeen(string) bool { return false }
func (d *backfillSkipLiveDeps) MarkDroppedResume(string)      {}
func (d *backfillSkipLiveDeps) BackfillClaudeMode(appMode string, _, _, _ bool) string {
	return appMode
}
func (d *backfillSkipLiveDeps) StateView(id string) (BackfillState, bool) {
	st, ok := d.states[id]
	return st, ok
}
func (d *backfillSkipLiveDeps) PaneSession(pane string) string     { return d.paneSessions[pane] }
func (d *backfillSkipLiveDeps) LayoutTabTokens() map[string]string { return nil }
func (d *backfillSkipLiveDeps) TabMark(string) (string, bool)      { return "", false }
func (d *backfillSkipLiveDeps) OtherSession(host.Agent) string     { return "" }
func (d *backfillSkipLiveDeps) LauncherAgentType(string) string    { return "claude" }
func (d *backfillSkipLiveDeps) ClaudeStartSettings(context.Context, string, string, string, ...string) (string, string) {
	return "", "/home/owner/.persona/claude-hooks"
}
func (d *backfillSkipLiveDeps) ClaudePowerShellStartSettings(_ context.Context, _, _, settings string) (string, error) {
	return settings, nil
}
func (d *backfillSkipLiveDeps) ClaudeModelArg(_, model string) string { return model }
func (d *backfillSkipLiveDeps) ClaudeLoadsPlugins(context.Context) bool {
	return true
}
func (d *backfillSkipLiveDeps) LiveRepliesPlugin(hooks string) string {
	d.mu.Lock()
	d.liveCalls++
	d.mu.Unlock()
	if hooks == "" {
		return ""
	}
	return "/home/owner/.persona/claude-live-replies"
}
func (d *backfillSkipLiveDeps) ApplySpaceClaudeLaunch(_ context.Context, _, _, settings string, dirs []string) (string, []string, error) {
	return settings, dirs, nil
}
func (d *backfillSkipLiveDeps) ClaudeReadonlyStartSettings(settings string) (string, error) {
	return settings, nil
}
func (d *backfillSkipLiveDeps) VisitorClaudeSettings(_, _, _, settings string, _ bool) (string, error) {
	return settings, nil
}
func (d *backfillSkipLiveDeps) RestorePersonaTab(context.Context, ResumeReporter, string, string) {}

type recordingResumeReporter struct {
	mu      sync.Mutex
	reports map[string][]string
}

func (r *recordingResumeReporter) PaneReportResume(_ context.Context, ref host.PaneRef, _, _, _ string, argv []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.reports == nil {
		r.reports = map[string][]string{}
	}
	r.reports[ref.String()] = argv
	return nil
}

func (r *recordingResumeReporter) ServerID(context.Context, host.PaneRef) string      { return "srv-1" }
func (r *recordingResumeReporter) ServerVersion(context.Context, host.PaneRef) string { return "0.9.5" }

func TestBackfillPreservesPerSessionSkipLiveReplies(t *testing.T) {
	const (
		sidLight  = "33333333-3333-4333-8333-333333333311"
		sidNormal = "33333333-3333-4333-8333-333333333312"
	)
	deps := &backfillSkipLiveDeps{
		paneSessions: map[string]string{
			"w1:p1": sidLight,
			"w1:p2": sidNormal,
		},
		states: map[string]BackfillState{
			sidLight: {
				Launcher:         "claude",
				Cwd:              "/repo",
				DispatchReadonly: true,
				SkipLiveReplies:  true,
			},
			sidNormal: {
				Launcher: "claude",
				Cwd:      "/repo",
			},
		},
	}
	rep := &recordingResumeReporter{}
	agents := []host.Agent{
		{PaneID: "w1:p1", Agent: "claude", Cwd: "/repo"},
		{PaneID: "w1:p2", Agent: "claude", Cwd: "/repo"},
	}

	Backfill(deps, agents, rep, func(string) bool { return false }, nil)
	deps.wg.Wait()

	lightSpec := deps.launches["w1:p1"]
	normalSpec := deps.launches["w1:p2"]
	if !lightSpec.SkipLiveReplies || lightSpec.Display != "" {
		t.Fatalf("lightweight backfilled spec = %+v, want SkipLiveReplies=true and Display empty", lightSpec)
	}
	if normalSpec.SkipLiveReplies || normalSpec.Display != "/home/owner/.persona/claude-live-replies" {
		t.Fatalf("normal backfilled spec = %+v, want SkipLiveReplies=false and live replies Display", normalSpec)
	}
	if deps.liveCalls != 1 {
		t.Fatalf("LiveRepliesPlugin called %d times, want 1 (only for normal session)", deps.liveCalls)
	}
	lightCmd := strings.Join(rep.reports["w1:p1"], " ")
	if strings.Contains(lightCmd, "claude-live-replies") {
		t.Fatalf("lightweight backfilled resume_argv leaked live replies plugin: %s", lightCmd)
	}
	if !strings.Contains(lightCmd, "/home/owner/.persona/claude-hooks") || !strings.Contains(lightCmd, "/home/owner/.persona/ro-hooks") {
		t.Fatalf("lightweight backfilled resume_argv dropped hooks/readonly plugins: %s", lightCmd)
	}
	normalCmd := strings.Join(rep.reports["w1:p2"], " ")
	if !strings.Contains(normalCmd, "/home/owner/.persona/claude-live-replies") {
		t.Fatalf("normal backfilled resume_argv missing live replies plugin: %s", normalCmd)
	}
}
