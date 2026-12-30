package orchestrator

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

var realPath = testRealPath

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond) // sleep-ok: bounded filesystem-readiness poll moved from the root waitFor helper
	}
	t.Fatal("timed out waiting for " + what)
}

func shellQuote(s string) string { return osproc.ShellQuote(s) }

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeExecutable(t *testing.T, path, body string) string {
	t.Helper()
	writeFile(t, path, body)
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// testHello is the subset of runtime hello the quota report tests use.
type testHello struct {
	Runtime string
	Agent   string
}

// runtimeConn is the test stand-in for the node root's runtime connection.
type runtimeConn struct {
	hello      testHello
	builtinAgy bool
	localAgy   bool
	pid        int
	agyACPPIDs map[string]int
	daemon     string
	closed     bool
}

type testClaudeDirs struct {
	mu       sync.Mutex
	known    []string
	byPID    map[string]string
	explicit []string
	scan     func() map[int]procEnv
}

// procEnv is the test stand-in for the root process environment snapshot; the
// quota harness drives directory lists from known/byPID instead of scanning.
type procEnv struct{}

var testGuestSettingsKeys = []string{
	"env", "model", "apiKeyHelper", "awsAuthRefresh", "awsCredentialExport",
	"forceLoginMethod", "forceLoginOrgUUID", "enableArtifact",
}

func keepTestGuestSettings(dst, from map[string]any) {
	for _, key := range testGuestSettingsKeys {
		v, ok := from[key]
		if !ok {
			continue
		}
		if key == "env" {
			merged, _ := dst["env"].(map[string]any)
			if merged == nil {
				merged = map[string]any{}
			}
			if incoming, ok := v.(map[string]any); ok {
				for k, val := range incoming {
					merged[k] = val
				}
			}
			dst["env"] = merged
			continue
		}
		dst[key] = v
	}
}

func testInteractiveShell() (string, error) {
	if _, err := exec.LookPath("zsh"); err == nil {
		return "zsh", nil
	}
	return "bash", nil
}

func newClaudeDirs() *testClaudeDirs { return &testClaudeDirs{byPID: map[string]string{}} }

type testCodices struct {
	mu     sync.Mutex
	config struct {
		Homes []string
	}
}

func newCodexRegistry() *testCodices { return &testCodices{} }

// rolloutCaches is the test shim for the root codex home cache.
var rolloutCaches = struct {
	sync.Mutex
	byHome map[string]struct{}
}{byHome: map[string]struct{}{}}

// Node is the test harness stand-in for the node root. The quota owner is
// embedded as usageWin with the same field name the old root tests used.
type Node struct {
	home, dir string
	cdirs     *testClaudeDirs
	codices   *testCodices

	claudeStartDir atomic.Pointer[string]
	managed        *testManaged
	sessionScope   *testScope

	usageWin Windows

	launchers       []proto.Launcher
	launcherScripts map[string]string
	cursorActive    bool

	// Filesystem scan blocking for lock-order tests.
	blockHome string
	entered   chan struct{}
	release   chan struct{}

	realPathHook func(string) string

	bindOnce sync.Once
}

type testManaged struct {
	mu   sync.Mutex
	byID map[string]proto.ManagedLauncher
}

type testScope struct{ claude string }

// launcherCache mirrors the root launcher cache the agy tests populate and inspect.
var launcherCache = struct {
	sync.Mutex
	list     []proto.Launcher
	scripts  map[string]string
	fetching bool
}{}

func cacheAgyUsageLaunchers(t *testing.T, launchers []proto.Launcher, scripts map[string]string, _ time.Time) {
	t.Helper()
	launcherCache.Lock()
	launcherCache.list = launchers
	launcherCache.scripts = scripts
	launcherCache.Unlock()
}

func newTestNode(t interface{ TempDir() string }, home, dir string) *Node {
	if home == "" {
		home = t.TempDir()
	}
	if dir == "" {
		dir = t.TempDir()
	}
	n := &Node{home: home, dir: dir, cdirs: &testClaudeDirs{}, codices: &testCodices{}, managed: &testManaged{byID: map[string]proto.ManagedLauncher{}}}
	n.usageWin = *NewWindows(n.sources(), n.ports(), home, dir, writeFileAtomicTest, nil, nil)
	n.usageWin.claudeCommandFn = n.usageWin.defaultClaudeCommand
	n.bindOnce.Do(func() {}) // construction already bound; keep later ensure calls from rebinding
	return n
}

// newQuotaTest mirrors newTestNode but accepts the testing.T for callers that
// build the node through the old literal shape.
func newQuotaTest(t interface{ TempDir() string }, home, dir string) *Node {
	return newTestNode(t, home, dir)
}

// ensure binds sources/paths after a test mutates n.dir or replaces the owner.
func (n *Node) ensure() {
	n.bindOnce.Do(func() {
		n.usageWin.sources = n.sources()
		n.usageWin.ports = n.ports()
		n.usageWin.SyncPaths(n.home, n.dir)
		n.usageWin.claudeCommandFn = func(ctx context.Context, dir string, env []string, args []string, end bool) (*exec.Cmd, error) {
			if claudeUsageCommand != nil {
				return claudeUsageCommand(ctx, dir, env, args, end)
			}
			return n.usageWin.defaultClaudeCommand(ctx, dir, env, args, end)
		}
	})
	// Tests and the local-services swap can change n.dir after construction.
	if n.usageWin.Dir() != n.dir {
		n.usageWin.SyncPaths(n.home, n.dir)
	}
}

func writeFileAtomicTest(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (n *Node) sources() Sources {
	return Sources{
		codexHomes:     n.usageCodexHomes,
		beginCodexScan: n.beginScan,
		claudeDirs:     n.usageClaudeDirs,
		claudeProcessDirs: func() []string {
			if n.cdirs == nil {
				return nil
			}
			n.cdirs.mu.Lock()
			defer n.cdirs.mu.Unlock()
			out := make([]string, 0, len(n.cdirs.byPID))
			for _, d := range n.cdirs.byPID {
				if d != "" {
					out = append(out, d)
				}
			}
			return out
		},
		claudeConfigPath: n.claudeConfigPathForDir,
		claudeStreamPlan: func(launcher, configDir string) ClaudeLocalPlan {
			home := n.home
			if n.sessionScope != nil {
				return ReadClaudeLocalPlan(usagequota.ClaudeGlobalConfigPath(home, n.sessionScope.claude))
			}
			switch {
			case configDir == "default":
				return ReadClaudeLocalPlan(usagequota.ClaudeGlobalConfigPath(home, ""))
			case configDir != "":
				return ReadClaudeLocalPlan(usagequota.ClaudeGlobalConfigPath(home, proto.ExpandHome(configDir, home)))
			case launcher != "" && n.dir != "":
				profileDir := filepath.Join(n.dir, "profiles", launcher)
				if abs, err := filepath.Abs(proto.ExpandHome(profileDir, home)); err == nil {
					profileDir = abs
				}
				return ReadClaudeLocalPlan(usagequota.ClaudeGlobalConfigPath(home, profileDir))
			default:
				return ClaudeLocalPlan{}
			}
		},
		usageLaunchers: func(context.Context) ([]proto.Launcher, map[string]string) {
			launcherCache.Lock()
			defer launcherCache.Unlock()
			return launcherCache.list, launcherCache.scripts
		},
		cachedLaunchers: func() []proto.Launcher {
			launcherCache.Lock()
			defer launcherCache.Unlock()
			return launcherCache.list
		},
		profileLaunchers: func() []proto.Launcher {
			launcherCache.Lock()
			defer launcherCache.Unlock()
			return launcherCache.list
		},
		runtimeLaunchers:  func() []proto.Launcher { return nil },
		driverRegistry:    func() *agentexec.Registry { return nil },
		cursorActiveSince: func(time.Time) bool { return n.cursorActive },
		dirReadable: func(dir string) bool {
			_, err := os.Stat(dir)
			return err == nil
		},
		profileEnv:       func(string) (map[string]string, error) { return map[string]string{"HOME": n.home}, nil },
		builtinAgyPath:   func() string { return "" },
		trackProfileCall: func(ctx context.Context, _ string) (context.Context, func()) { return ctx, func() {} },
		hostClosed: func(token any) bool {
			h, ok := token.(*runtimeConn)
			return ok && h.closed
		},
		localAgyStatus: func(context.Context, AgyOrigin) (usagequota.AgyIdentity, bool) {
			return usagequota.AgyIdentity{}, false
		},
		seedEnv:  func() []string { return os.Environ() },
		realPath: n.realPath,
	}
}

func testRealPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

func (n *Node) realPath(p string) string {
	if n.realPathHook != nil {
		return n.realPathHook(p)
	}
	return testRealPath(p)
}

func (n *Node) ports() Ports {
	return Ports{
		interactiveShell: func() (string, error) {
			if s := os.Getenv("SHELL"); s != "" {
				return s, nil
			}
			return "/bin/sh", nil
		},
		loginShell: func(ctx context.Context, command string) *exec.Cmd {
			shell := os.Getenv("SHELL")
			if shell == "" {
				shell = "/bin/bash"
			}
			return exec.CommandContext(ctx, shell, "-ic", command)
		},
		scriptPath:       func(p string) string { return osproc.ShellQuote(p) },
		commandInProfile: func(cmd, dir string, q func(string) string) string { return cmd },
		powerShellQuote:  func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" },
		localShellArgs:   func(args []string) string { return strings.Join(args, " ") },
		writeTempFile: func(dir, name, text string) (string, error) {
			p := filepath.Join(dir, name)
			return p, os.WriteFile(p, []byte(text), 0o600)
		},
		killGroupOnCancel: func(*exec.Cmd) {},
		msysCmdLine:       func(*exec.Cmd) {},
		claudeSettings: func(dir string) []byte {
			out := map[string]any{"disableAllHooks": true}
			if dir != "" {
				if b, err := os.ReadFile(filepath.Join(dir, "settings.json")); err == nil {
					var own map[string]any
					if json.Unmarshal(b, &own) == nil {
						keepTestGuestSettings(out, own)
					}
				}
			}
			encoded, _ := json.Marshal(out)
			return encoded
		},
		codexProxyEnv:    func(context.Context) []string { return nil },
		startCodexApp:    n.startFakeCodexApp,
		agyWrapperGemini: func(context.Context, int) string { return "" },
	}
}

func (n *Node) startFakeCodexApp(ctx context.Context, _cli, home, _tempDir string, env []string) (CodexAppSession, error) {
	for _, kv := range env {
		if strings.HasPrefix(kv, "HTTPS_PROXY=") && len(kv) > len("HTTPS_PROXY=") {
			_ = os.WriteFile(filepath.Join(home, "fixture-usage-https-proxy"), []byte(kv[len("HTTPS_PROXY="):]), 0o600)
		}
	}
	return &fakeCodexApp{home: home, ctx: ctx}, nil
}

type fakeCodexApp struct {
	home string
	ctx  context.Context
}

func (a *fakeCodexApp) Call(ctx context.Context, _method string, _params any, out any) error {
	body, err := os.ReadFile(filepath.Join(a.home, "fixture-usage-result"))
	if err != nil {
		return err
	}
	if string(body) == "block" {
		_ = os.WriteFile(filepath.Join(a.home, "fixture-usage-started"), nil, 0o600)
		<-ctx.Done()
		return ctx.Err()
	}
	return json.Unmarshal(body, out)
}

func (a *fakeCodexApp) Close() error { return nil }

func (n *Node) usageCodexHomes() []string {
	homes := []string{n.codexHome()}
	if n.codices != nil {
		n.codices.mu.Lock()
		for _, h := range n.codices.config.Homes {
			if h != "" && !containsTestString(homes, h) {
				homes = append(homes, h)
			}
		}
		n.codices.mu.Unlock()
	}
	return homes
}

func containsTestString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

func (n *Node) beginScan() CodexScan {
	return &testCodexScan{home: n.codexHome(), node: n}
}

type testCodexScan struct {
	home string
	node *Node
}

func (s *testCodexScan) Rollouts(home string) []CodexRolloutFile {
	if s.node.blockHome != "" && filepath.Clean(home) == filepath.Clean(s.node.blockHome) {
		if s.node.entered != nil {
			close(s.node.entered)
		}
		if s.node.release != nil {
			<-s.node.release
		}
	}
	root := filepath.Join(home, "sessions")
	var files []string
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".jsonl") {
			return nil
		}
		files = append(files, path)
		return nil
	})
	sort.Slice(files, func(i, j int) bool { return files[i] > files[j] })
	out := make([]CodexRolloutFile, 0, len(files))
	for _, f := range files {
		if st, err := os.Stat(f); err == nil {
			out = append(out, CodexRolloutFile{path: f, modTime: st.ModTime()})
		}
	}
	return out
}

func (n *Node) usageClaudeDirs() []string {
	var out []string
	seen := map[string]bool{}
	add := func(dir string) {
		if dir == "" {
			return
		}
		if _, err := os.Stat(dir); err != nil {
			return
		}
		real := testRealPath(dir)
		if seen[real] {
			return
		}
		seen[real] = true
		out = append(out, dir)
	}
	add(filepath.Join(n.home, ".claude"))
	if inherited := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); inherited != "" {
		add(proto.ExpandHome(inherited, n.home))
	}
	if n.cdirs != nil {
		for _, d := range n.cdirs.known {
			add(d)
		}
	}
	return out
}

func (n *Node) claudeConfigPathForDir(dir string) string {
	if dir == "" {
		return ""
	}
	defaultUserDir := testRealPath(filepath.Join(n.home, ".claude"))
	if testRealPath(dir) != defaultUserDir {
		return usagequota.ClaudeGlobalConfigPath(n.home, dir)
	}
	defaultFile := usagequota.ClaudeGlobalConfigPath(n.home, "")
	explicitFile := usagequota.ClaudeGlobalConfigPath(n.home, dir)
	if n.explicitPlainClaudeDefaultDir(defaultUserDir) {
		return explicitFile
	}
	hasDefault := codexdiscovery.IsRegularFile(defaultFile)
	hasExplicit := codexdiscovery.IsRegularFile(explicitFile)
	if hasExplicit {
		if hasDefault {
			return ""
		}
		return explicitFile
	}
	if n.hasExplicitClaudeDefaultProfile(defaultUserDir) {
		if hasDefault {
			return ""
		}
		return explicitFile
	}
	return defaultFile
}

func (n *Node) explicitPlainClaudeDefaultDir(defaultUserDir string) bool {
	matchesDefault := func(raw string) bool {
		raw = strings.TrimSpace(raw)
		if raw == "" || raw == "default" {
			return false
		}
		return testRealPath(proto.ExpandHome(raw, n.home)) == defaultUserDir
	}
	if n.sessionScope != nil && matchesDefault(n.sessionScope.claude) {
		return true
	}
	if matchesDefault(os.Getenv("CLAUDE_CONFIG_DIR")) {
		return true
	}
	if d := n.claudeStartDir.Load(); d != nil && matchesDefault(*d) {
		return true
	}
	return false
}

func (n *Node) hasExplicitClaudeDefaultProfile(defaultUserDir string) bool {
	matchesDefault := func(raw string) bool {
		raw = strings.TrimSpace(raw)
		if raw == "" || raw == "default" {
			return false
		}
		return testRealPath(proto.ExpandHome(raw, n.home)) == defaultUserDir
	}
	if n.cdirs != nil {
		n.cdirs.mu.Lock()
		for _, dir := range n.cdirs.explicit {
			if matchesDefault(dir) {
				n.cdirs.mu.Unlock()
				return true
			}
		}
		for _, dir := range n.cdirs.byPID {
			if matchesDefault(dir) {
				n.cdirs.mu.Unlock()
				return true
			}
		}
		n.cdirs.mu.Unlock()
	}
	if n.managed != nil {
		n.managed.mu.Lock()
		for _, l := range n.managed.byID {
			for _, kv := range launcherEnvVars(l.Env) {
				if kv[0] == "CLAUDE_CONFIG_DIR" && matchesDefault(kv[1]) {
					n.managed.mu.Unlock()
					return true
				}
			}
		}
		n.managed.mu.Unlock()
	}
	return false
}

func launcherEnvVars(raw string) [][2]string {
	return modelswitch.LauncherEnvVars(raw)
}

// claudeUsageCommand is the test-swapped probe command.
var claudeUsageCommand ClaudeUsageCommand

func defaultClaudeUsageCommand(ctx context.Context, configDir string, env []string, args []string, withEndMarker bool) (*exec.Cmd, error) {
	w := &Windows{ports: Ports{
		interactiveShell: func() (string, error) { return "/bin/sh", nil },
		loginShell: func(ctx context.Context, command string) *exec.Cmd {
			return exec.CommandContext(ctx, "/bin/bash", "-ic", command)
		},
		scriptPath:      osproc.ShellQuote,
		powerShellQuote: func(s string) string { return s },
		localShellArgs:  func(a []string) string { return strings.Join(a, " ") },
	}}
	return w.defaultClaudeCommand(ctx, configDir, env, args, withEndMarker)
}

func (n *Node) codexHome() string {
	return filepath.Join(n.home, ".codex")
}

func (n *Node) usageWindowCodexHomes() []string {
	n.ensure()
	return n.usageWin.codexHomes()
}

func (n *Node) usageWindowClaudeDirs() []string {
	return n.usageClaudeDirs()
}

// Old test-facing methods preserved on the harness.
func (n *Node) usageSnapshot() proto.UsageSnapshot {
	n.ensure()
	return n.usageWin.Snapshot()
}

func (n *Node) setUsageWindows(on bool) {
	n.ensure()
	n.usageWin.SetEnabled(on)
}

func (n *Node) setUsageWindowsDisabledProviders(p []string) {
	n.ensure()
	n.usageWin.SetDisabledProviders(p)
}

func (n *Node) refreshUsageWindows(ctx context.Context) {
	n.ensure()
	n.usageWin.Refresh(ctx, Scheduled)
}

func (n *Node) refreshUsageWindowsMode(ctx context.Context, mode RefreshMode) {
	n.ensure()
	n.usageWin.Refresh(ctx, mode)
}

func (n *Node) usageWindowsRefresh(ctx context.Context, _ struct{}) (proto.UsageSnapshot, error) {
	n.ensure()
	return n.usageWin.ManualRefresh(ctx)
}

func (n *Node) restoreUsageWindows(now time.Time) { n.ensure(); n.usageWin.Restore(now) }
func (n *Node) persistUsageWindows()              { n.ensure(); n.usageWin.persist() }
func (n *Node) writeUsageWindowsFile(a map[string]proto.UsageNodeAccount) error {
	n.ensure()
	return n.usageWin.store.Write(a)
}
func (n *Node) usageWindowsStore() *Store { n.ensure(); return n.usageWin.store }

func (n *Node) runtimeUsageWindows(h *runtimeConn, raw []byte, now time.Time) {
	n.ensure()
	n.usageWin.AcceptRuntimeReport(RuntimeReport{
		runtime: h.hello.Runtime, daemon: h.daemon != "", builtinAgy: h.builtinAgy,
		localAgy: h.localAgy, companion: h.pid, workerPIDs: h.agyACPPIDs,
	}, raw, now)
}

func (n *Node) claudeStreamUsage(launcher, configDir string, line []byte, now time.Time) {
	n.ensure()
	n.usageWin.AcceptClaudeStream(launcher, configDir, line, now)
}

func (n *Node) noteAgyProfileUse(launcher string) { n.ensure(); n.usageWin.NoteProfileUse(launcher) }
func (n *Node) noteAgyProfileTurns(h *runtimeConn, list []proto.Session) {
	n.ensure()
	n.usageWin.NoteProfileTurns(h, list)
}
func (n *Node) readAgyProfileAfterUse(ctx context.Context, launcher string) {
	n.ensure()
	n.usageWin.readProfileAfterUse(ctx, launcher)
}
func (n *Node) runAgyAfterUse(ctx context.Context) { n.ensure(); n.usageWin.RunAgyAfterUse(ctx) }

func (n *Node) collectUsageWindows(now time.Time, homes []string) map[string]proto.UsageNodeAccount {
	n.ensure()
	return n.usageWin.collectWithClaudeDirs(now, homes, nil)
}
func (n *Node) collectUsageWindowsWithClaudeDirs(now time.Time, homes, dirs []string) map[string]proto.UsageNodeAccount {
	n.ensure()
	return n.usageWin.collectWithClaudeDirs(now, homes, dirs)
}
func (n *Node) collectClaudeCLIUsage(ctx context.Context, dirs []string, prev map[string]claudeProbeState, found map[string]proto.UsageNodeAccount) map[string]claudeProbeState {
	n.ensure()
	return n.usageWin.collectClaudeCLIUsage(ctx, dirs, prev, found)
}
func (n *Node) collectAgyWrapperUsage(ctx context.Context, prev map[string]agyProbeState, existing, found map[string]proto.UsageNodeAccount, force bool) map[string]agyProbeState {
	n.ensure()
	return n.usageWin.collectAgyWrapperUsage(ctx, prev, existing, found, force)
}
func (n *Node) probeAgyWrapperUsage(ctx context.Context, l agyLauncher) proto.UsageNodeAccount {
	n.ensure()
	return n.usageWin.probeAgyWrapperUsage(ctx, l)
}
func (n *Node) collectLocalUsageFiles(ctx context.Context, now time.Time) map[string]proto.UsageNodeAccount {
	n.ensure()
	return n.usageWin.collectLocalFiles(ctx, now)
}
func (n *Node) usageNow() time.Time { n.ensure(); return n.usageWin.nowTime() }

func (n *Node) withAgyProfileLaunchers(list []proto.Launcher) []proto.Launcher { return list }

func (n *Node) publishRuntimeList(h *runtimeConn, _ any, list []proto.Session, _, _, _ any) {
	n.noteAgyProfileTurns(h, list)
}

// old type names used by the migrated tests.
type agyUsageOrigin = AgyOrigin
type agyUsageIdentity = agyIdentity
type agyUsageProbe = agyProbeState
type agyUsageLauncher = agyLauncher
type claudeUsageProbe = claudeProbeState
type usageWindowsState = Windows

var agyRuntimeID = "agy"
var agyAgent = "agy"

type runtimeHello = testHello

// testNode mirrors the root testNode fixture enough for quota tests.
func testNode(t *testing.T) (*Node, string) {
	t.Helper()
	home := t.TempDir()
	n := newTestNode(t, home, filepath.Join(home, "node"))
	return n, home
}

func mkdir(t *testing.T, p string) string {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func agentExecutable(name string) (string, error) {
	return exec.LookPath(name)
}
