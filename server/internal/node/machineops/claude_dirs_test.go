package machineops

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/usageledger"
)

type testDirHost struct {
	home   string
	dirs   []string
	scope  string
	scoped bool
}

func (h *testDirHost) Home() string                          { return h.home }
func (h *testDirHost) DataDir() string                       { return filepath.Join(h.home, "node") }
func (h *testDirHost) SessionScopeClaudeDir() (string, bool) { return h.scope, h.scoped }
func (h *testDirHost) StartDir() string                      { return "" }
func (h *testDirHost) SessionConfigDirs() []string           { return h.dirs }
func (h *testDirHost) ResolveDir(dir string, _ time.Time) (string, error) {
	real, ok := localpath.ProbeDirectory(dir)
	if !ok {
		return "", os.ErrNotExist
	}
	return real, nil
}
func (h *testDirHost) DirBudget() time.Duration { return time.Second }
func (h *testDirHost) OtherPersonaProfiles() func(string) bool {
	return func(string) bool { return false }
}
func (h *testDirHost) ParseSessionIdentity(string, os.FileInfo) (string, string, bool) {
	return "", "", false
}
func (h *testDirHost) SessionDirNames(dir string) ([]string, bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, true
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names, true
}
func (h *testDirHost) ResolveSettingsPath(path, cwd string) string {
	return claude.ResolveProcSettingsPath(path, cwd)
}
func (h *testDirHost) MissingKnownDirs([]string) []string { return nil }
func (h *testDirHost) RecordFoundDirs([]string)           {}
func (h *testDirHost) ReportClaudeDirs([]string)          {}
func (h *testDirHost) SaveBlockedAgentDirs([]string)      {}
func (h *testDirHost) InvalidateOfflineCache()            {}

type fakeSource struct {
	mu         sync.Mutex
	normal     func() (map[int]claude.ProcEnv, bool)
	fresh      func() (map[int]claude.ProcEnv, bool)
	complete   bool
	environ    map[int]string
	scanCalls  int
	freshCalls int
}

func (f *fakeSource) Scan(fresh bool) (map[int]claude.ProcEnv, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if fresh {
		f.freshCalls++
		if f.fresh != nil {
			return f.fresh()
		}
	}
	f.scanCalls++
	if f.normal != nil {
		return f.normal()
	}
	return map[int]claude.ProcEnv{}, f.complete
}
func (f *fakeSource) Environ(pid int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if env, ok := f.environ[pid]; ok {
		return env, nil
	}
	return "", os.ErrNotExist
}

func newTestDirs(t *testing.T, procs ProcessSource, dirs ...string) (*ClaudeDirs, *testDirHost) {
	t.Helper()
	h := &testDirHost{home: t.TempDir(), dirs: dirs}
	if procs == nil {
		procs = &fakeSource{normal: func() (map[int]claude.ProcEnv, bool) { return map[int]claude.ProcEnv{}, true }, complete: true}
	}
	return NewClaudeDirs(h, h, h, h, procs), h
}

func TestSearchDirsCacheSharesAndClones(t *testing.T) {
	c, _ := newTestDirs(t, nil)
	c.storeSearchIndex(claude.NewRawSessionFileIndex([]string{"/a", "/b"}))
	got := c.cachedSearchIndex().Dirs()
	if !slices.Equal(got, []string{"/a", "/b"}) {
		t.Fatalf("cache miss or wrong contents: %v", got)
	}
	got[0] = "mutated"
	if again := c.cachedSearchIndex().Dirs(); again[0] != "/a" {
		t.Fatalf("returned cache slice aliases storage: %v", again)
	}
}

func TestSearchDirsCacheExpiresAndGeneration(t *testing.T) {
	c, _ := newTestDirs(t, nil)
	c.storeSearchIndex(claude.NewRawSessionFileIndex([]string{"/a"}))
	c.searchMu.Lock()
	c.searchAt = time.Now().Add(-2 * searchDirsCacheTTL)
	c.searchMu.Unlock()
	if c.cachedSearchIndex() != nil {
		t.Fatal("expected expired cache to miss")
	}
	c.storeSearchIndex(claude.NewRawSessionFileIndex([]string{"/a"}))
	c.mu.Lock()
	c.scanGeneration++
	c.mu.Unlock()
	if c.cachedSearchIndex() != nil {
		t.Fatal("expected generation change to invalidate cache")
	}
}

func TestSearchDirsCacheInvalidatedByConfigEdit(t *testing.T) {
	c, _ := newTestDirs(t, nil)
	c.storeSearchIndex(claude.NewRawSessionFileIndex([]string{"/a"}))
	c.SetBlockedClaude([]string{"/blocked"})
	if c.cachedSearchIndex() != nil {
		t.Fatal("blocked edit did not invalidate cache")
	}
	c.storeSearchIndex(claude.NewRawSessionFileIndex([]string{"/a"}))
	c.SetKnown([]string{filepath.Join(t.TempDir(), "known")}, nil)
	if c.cachedSearchIndex() != nil {
		t.Fatal("known edit did not invalidate cache")
	}
}

func TestSearchDirsMemoCoalescesWithinTTL(t *testing.T) {
	// The configured root must not be classified temporary even when t.TempDir lives under a short TMPDIR.
	oldRoots := usageledger.TempRoots
	usageledger.TempRoots = func() []string { return nil }
	t.Cleanup(func() { usageledger.TempRoots = oldRoots })
	home := t.TempDir()
	root := filepath.Join(home, "cfg")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	h := &testDirHost{home: home}
	c := NewClaudeDirs(h, h, h, h, &fakeSource{normal: func() (map[int]claude.ProcEnv, bool) { return map[int]claude.ProcEnv{}, true }, complete: true})
	c.mu.Lock()
	c.found = []string{root}
	c.scanned = time.Now()
	c.scanComplete = true
	c.mu.Unlock()
	first := c.searchIndexFor().Dirs()
	if len(first) == 0 {
		t.Fatal("expected the configured root")
	}
	if c.cachedSearchIndex() == nil {
		t.Fatal("first lookup did not populate the memo")
	}
	if time.Since(c.searchAt) > time.Second {
		t.Fatal("memo timestamp too old")
	}
	second := c.searchIndexFor().Dirs()
	if !slices.Equal(first, second) {
		t.Fatalf("memoized dirs changed within TTL: %v vs %v", first, second)
	}
}

func TestScopeProcessConfigDirAndSessionFileStayInScope(t *testing.T) {
	home := t.TempDir()
	scope := filepath.Join(home, "scope")
	outside := filepath.Join(home, "outside")
	for _, d := range []string{scope, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	src := &fakeSource{environ: map[int]string{4242: "CLAUDE_CONFIG_DIR=" + outside}}
	h := &testDirHost{home: home, scoped: true, scope: scope}
	c := NewClaudeDirs(h, h, h, h, src)

	if dir := c.ProcessConfigDir(4242); dir != "" {
		t.Fatalf("scoped process config dir = %q, want empty", dir)
	}
	file := c.SessionFile(4242)
	if strings.Contains(file, outside) {
		t.Fatalf("SessionFile returned an out-of-scope path: %q", file)
	}
	if file != "" && !strings.HasPrefix(file, scope+string(filepath.Separator)) {
		t.Fatalf("SessionFile = %q, want under scope %q", file, scope)
	}
}

func TestScopeListDirsOnlyListsDefault(t *testing.T) {
	home := t.TempDir()
	scope := filepath.Join(home, "scope")
	known := filepath.Join(home, "known")
	for _, d := range []string{scope, known} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h := &testDirHost{home: home, scoped: true, scope: scope}
	c := NewClaudeDirs(h, h, h, h, &fakeSource{normal: func() (map[int]claude.ProcEnv, bool) { return map[int]claude.ProcEnv{}, true }, complete: true})
	c.SetKnown([]string{known}, nil)

	dirs := c.ListDirs()
	if len(dirs) != 1 || dirs[0].Path != scope {
		t.Fatalf("scoped ListDirs = %+v, want only %q", dirs, scope)
	}
}

func TestDiscoveryMemoizesFoundRootResolution(t *testing.T) {
	home := t.TempDir()
	oldRoots := usageledger.TempRoots
	usageledger.TempRoots = func() []string { return []string{home} }
	t.Cleanup(func() { usageledger.TempRoots = oldRoots })

	h := &testDirHost{home: home}
	src := &fakeSource{normal: func() (map[int]claude.ProcEnv, bool) { return map[int]claude.ProcEnv{}, true }, complete: true}
	c := NewClaudeDirs(h, h, h, h, src)
	var roots []string
	byPID := map[int]string{}
	for i := range 8 {
		r := filepath.Join(home, "cfg-"+strconv.Itoa(i))
		if err := os.MkdirAll(r, 0o755); err != nil {
			t.Fatal(err)
		}
		roots, byPID[1000+i] = append(roots, r), r
	}
	c.mu.Lock()
	c.found = roots
	c.byPID = byPID
	c.scanned = time.Now()
	c.scanComplete = true
	c.mu.Unlock()

	calls := map[string]int{}
	_ = c.discover(func(dir string) (string, error) {
		calls[dir]++
		return filepath.EvalSymlinks(dir)
	}).roots
	for _, r := range roots {
		if calls[r] != 1 {
			t.Fatalf("root %s resolved %d times in one pass, want 1", r, calls[r])
		}
	}
}

// MCP config values the scan keeps from a claude command line and a ps -E line (moved from the node root).
func TestClaudeMCPConfigs(t *testing.T) {
	for _, tc := range []struct {
		argv []string
		want string
	}{
		{[]string{"claude", "--resume", "sid"}, ""},
		{[]string{"claude", "--settings", "/s.json", "--mcp-config", "/h/.persona/mcp.json", "--allowedTools", "x"}, "/h/.persona/mcp.json"},
		{[]string{"claude", "--mcp-config=/a.json", "--mcp-config", "/b.json", "/c.json", "--model", "m"}, "/a.json\x00/b.json\x00/c.json"},
		{[]string{"claude", "--", "--mcp-config", "/p.json"}, ""},
	} {
		if got := claude.MCPConfigs(tc.argv); got != tc.want {
			t.Errorf("%q: %q, want %q", tc.argv, got, tc.want)
		}
	}
	line := " 4242 claude --mcp-config /Users/a b/.persona/mcp.json --allowedTools x HOME=/Users/a b"
	parsed, complete := claude.ParsePSEnvChecked(line)
	if !complete {
		t.Fatal("complete ps line should parse completely")
	}
	if got := parsed[4242].MCPConfig; got != "/Users/a b/.persona/mcp.json" {
		t.Errorf("ps line MCPConfig = %q", got)
	}
	parsed, _ = claude.ParsePSEnvChecked(" 4242 claude --resume sid HOME=/h")
	if got := parsed[4242].MCPConfig; got != "" {
		t.Errorf("bare ps line MCPConfig = %q, want empty", got)
	}
}

func TestScannedConfigDirsWindowsAreOneDirectory(t *testing.T) {
	const native = `C:\Users\Example User\.persona\profiles\claude`
	scanned := map[int]claude.ProcEnv{1: {ConfigDir: native}, 2: {ConfigDir: strings.ReplaceAll(native, `\`, "/")}}
	c, _ := newTestDirs(t, &fakeSource{normal: func() (map[int]claude.ProcEnv, bool) { return scanned, true }})
	c.scanGOOS = "windows"
	if runtime.GOOS == "windows" {
		scanned[3] = claude.ProcEnv{ConfigDir: strings.ReplaceAll(native, `\`, "/") + "/"}
	}
	c.RefreshForce()
	if got := c.found; !slices.Equal(got, []string{native}) {
		t.Fatalf("found %q, want only %q", got, native)
	}
	if got := claude.ScannedConfigDir("darwin", "/Users/a/b/"); got != "/Users/a/b/" {
		t.Fatalf("off Windows the directory changed: %q", got)
	}
}

func TestPIDDirsReleasesDataLock(t *testing.T) {
	c, _ := newTestDirs(t, nil)
	c.mu.Lock()
	c.byPID[1] = "/x"
	c.mu.Unlock()
	if got := c.PIDDirs(); len(got) != 1 {
		t.Fatalf("PIDDirs = %v", got)
	}
	if !c.mu.TryLock() {
		t.Fatal("data lock still held after PIDDirs")
	}
	c.mu.Unlock()
}

func TestDiscoveryFreshScanReuseAndExpiry(t *testing.T) {
	home := t.TempDir()
	tempRoot := filepath.Join(home, "tmp")
	_ = os.MkdirAll(tempRoot, 0o755)
	oldRoots := usageledger.TempRoots
	usageledger.TempRoots = func() []string { return []string{tempRoot} }
	t.Cleanup(func() { usageledger.TempRoots = oldRoots })
	root := filepath.Join(tempRoot, "restarted")
	_ = os.MkdirAll(root, 0o755)

	live := false
	var normalCalls, freshCalls int
	src := &fakeSource{
		normal: func() (map[int]claude.ProcEnv, bool) {
			normalCalls++
			return nil, true
		},
		fresh: func() (map[int]claude.ProcEnv, bool) {
			freshCalls++
			if live {
				return map[int]claude.ProcEnv{4242: {ConfigDir: root}}, true
			}
			return nil, true
		},
	}
	h := &testDirHost{home: home}
	c := NewClaudeDirs(h, h, h, h, src)
	c.SetKnown([]string{root}, &[]string{})

	got := c.ExistingDirs()
	if slices.Contains(got, root) {
		t.Fatalf("expired root retained: %v", got)
	}
	if freshCalls != 1 {
		t.Fatalf("expected one forced fresh scan, got %d (normal %d)", freshCalls, normalCalls)
	}
	if normalCalls != 1 {
		t.Fatalf("expected one normal scan before the forced fresh scan, got %d", normalCalls)
	}
	var listedPaths []string
	for _, d := range c.ListDirs() {
		listedPaths = append(listedPaths, d.Path)
	}
	if slices.Contains(listedPaths, root) {
		t.Fatal("ListDirs retained a root discovery hid")
	}

	// Within the fresh window the snapshot is reused.
	_ = c.ExistingDirs()
	if freshCalls != 1 {
		t.Fatalf("fresh scan ran twice inside its window: %d", freshCalls)
	}

	// After the interval, a normal scan sees the process that started meanwhile.
	live = true
	c.mu.Lock()
	c.scanned = time.Now().Add(-claudeScanEvery - time.Second)
	c.mu.Unlock()
	got = c.ExistingDirs()
	if !slices.Contains(got, root) {
		t.Fatalf("post-expiry scan did not see live root: %v", got)
	}
	var running int
	for _, d := range c.ListDirs() {
		if d.Path == root {
			running = d.Running
		}
	}
	if running != 1 {
		t.Fatalf("ListDirs live root running = %d, want 1", running)
	}
}

func TestDiscoveryForcedExpirationUsesFreshScanner(t *testing.T) {
	home := t.TempDir()
	tempRoot := filepath.Join(home, "tmp")
	_ = os.MkdirAll(tempRoot, 0o755)
	oldRoots := usageledger.TempRoots
	usageledger.TempRoots = func() []string { return []string{tempRoot} }
	t.Cleanup(func() { usageledger.TempRoots = oldRoots })
	root := filepath.Join(tempRoot, "fresh")
	_ = os.MkdirAll(root, 0o755)

	var normalCalls, freshCalls int
	src := &fakeSource{
		normal: func() (map[int]claude.ProcEnv, bool) {
			normalCalls++
			return nil, true
		},
		fresh: func() (map[int]claude.ProcEnv, bool) {
			freshCalls++
			return map[int]claude.ProcEnv{4242: {ConfigDir: root}}, true
		},
	}
	h := &testDirHost{home: home}
	c := NewClaudeDirs(h, h, h, h, src)
	c.SetKnown([]string{root}, &[]string{})
	if got := c.ExistingDirs(); !slices.Contains(got, root) {
		t.Fatalf("forced scan hid a root the fresh scanner saw: %v", got)
	}
	if normalCalls != 1 || freshCalls != 1 {
		t.Fatalf("normal/fresh scans = %d/%d, want 1/1", normalCalls, freshCalls)
	}
}

func TestDiscoveryKeepsLiveAndExplicitAliases(t *testing.T) {
	for _, tc := range []struct {
		name     string
		explicit bool
	}{{"live", false}, {"explicit", true}} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			tempRoot := filepath.Join(home, "tmp")
			root := filepath.Join(tempRoot, "root")
			alias := filepath.Join(home, "alias")
			_ = os.MkdirAll(root, 0o755)
			_ = os.Symlink(root, alias)
			oldRoots := usageledger.TempRoots
			usageledger.TempRoots = func() []string { return []string{tempRoot} }
			t.Cleanup(func() { usageledger.TempRoots = oldRoots })

			src := &fakeSource{normal: func() (map[int]claude.ProcEnv, bool) {
				return map[int]claude.ProcEnv{4242: {ConfigDir: alias}}, true
			}}
			h := &testDirHost{home: home}
			c := NewClaudeDirs(h, h, h, h, src)
			if tc.explicit {
				c.SetKnown([]string{root}, &[]string{alias})
			} else {
				c.SetKnown([]string{root}, &[]string{})
			}
			got := c.ExistingDirs()
			if !slices.Contains(got, root) && !slices.Contains(got, alias) {
				t.Fatalf("temporary alias omitted: %v", got)
			}
		})
	}
}

func TestSessionFileFanoutSkipsExpiredRoot(t *testing.T) {
	home := t.TempDir()
	expired := filepath.Join(home, "ephemeral-config")
	allowed := filepath.Join(home, "allowed")
	for _, d := range []string{expired, allowed} {
		_ = os.MkdirAll(filepath.Join(d, "sessions"), 0o755)
	}
	oldRoots := usageledger.TempRoots
	usageledger.TempRoots = func() []string { return []string{expired} }
	t.Cleanup(func() { usageledger.TempRoots = oldRoots })

	pid := 555333
	expiredFile := filepath.Join(expired, "sessions", strconv.Itoa(pid)+".json")
	allowedFile := filepath.Join(allowed, "sessions", strconv.Itoa(pid)+".json")
	_ = os.WriteFile(expiredFile, []byte(`{"sessionId":"exp"}`), 0o600)
	_ = os.WriteFile(allowedFile, []byte(`{"sessionId":"ok"}`), 0o600)
	old := time.Now().Add(-time.Hour)
	_ = os.Chtimes(allowedFile, old, old)

	h := &testDirHost{home: home}
	c := NewClaudeDirs(h, h, h, h, &fakeSource{normal: func() (map[int]claude.ProcEnv, bool) { return map[int]claude.ProcEnv{}, true }, complete: true})
	c.mu.Lock()
	c.found = []string{expired, allowed}
	c.scanned = time.Now()
	c.scanComplete = true
	c.mu.Unlock()

	got := c.SessionFile(pid)
	if got == expiredFile {
		t.Fatalf("fan-out revived expired root file: %q", got)
	}
	if got != allowedFile {
		t.Fatalf("fan-out = %q, want %q", got, allowedFile)
	}
}

func TestResumeProfileAllowedConcurrentSetBlockedNoRace(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "custom-claude")
	h := &testDirHost{home: home}
	c := NewClaudeDirs(h, h, h, h, &fakeSource{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 200 {
			c.SetBlockedClaude([]string{dir})
			c.SetBlockedClaude(nil)
		}
	}()
	for range 200 {
		_ = c.ResumeProfileAllowed(dir)
	}
	<-done
}
