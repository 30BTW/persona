package probe

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

type testClock struct{ t time.Time }

func newTestClock() *testClock               { return &testClock{t: time.Unix(1_800_000_000, 0)} }
func (c *testClock) now() time.Time          { return c.t }
func (c *testClock) advance(d time.Duration) { c.t = c.t.Add(d) }

func testScanner(scan DiscoveryScan, calls *int) DiscoveryScanner {
	return func(context.Context) (DiscoveryScan, error) {
		if calls != nil {
			*calls++
		}
		return scan, nil
	}
}

func newDiscoveryTest() (*Discovery, *testClock) {
	clk := newTestClock()
	return NewDiscovery(clk.now), clk
}

func TestDiscoveryRefreshReusesFreshList(t *testing.T) {
	d, clk := newDiscoveryTest()
	first := []proto.Launcher{{Name: "a"}}
	if _, err := d.Refresh(context.Background(), false,
		testScanner(NewDiscoveryScan(first, nil, nil), nil), func() string { return "rc" }, nil); err != nil {
		t.Fatal(err)
	}
	clk.advance(time.Second)

	calls := 0
	got, err := d.Refresh(context.Background(), false,
		testScanner(NewDiscoveryScan([]proto.Launcher{{Name: "b"}}, nil, nil), &calls), func() string { return "rc" }, nil)
	if err != nil || calls != 0 || len(got) != 1 || got[0].Name != "a" {
		t.Fatalf("fresh list: err=%v calls=%d got=%+v", err, calls, got)
	}
}

func TestDiscoveryRefreshPublishEvictsProbeDetails(t *testing.T) {
	d, _ := newDiscoveryTest()
	detail := proto.LauncherDetail{Agent: "codex"}
	restore := DefaultLauncherCache.ForTestSet("codex", time.Now(), &detail)
	defer restore()

	calls := 0
	list := []proto.Launcher{{Name: "codex", Agent: "codex"}}
	scripts := map[string]string{"codex": "/bin/codex"}
	got, err := d.Refresh(context.Background(), true,
		testScanner(NewDiscoveryScan(list, nil, scripts), &calls), func() string { return "rc" }, nil)
	if err != nil || calls != 1 || len(got) != 1 {
		t.Fatalf("refresh: err=%v calls=%d got=%v", err, calls, got)
	}
	if _, ok := DefaultLauncherCache.CachedDetail("codex"); ok {
		t.Fatal("published discovery did not evict the stale probe detail")
	}
	if d.generation != 1 {
		t.Fatalf("generation = %d, want 1", d.generation)
	}
}

func TestDiscoveryInvalidateBumpsDetailEpoch(t *testing.T) {
	d, _ := newDiscoveryTest()
	d.mu.Lock()
	d.at = time.Now()
	d.scan.shellPath = "/shell"
	d.invalidated = 2
	d.mu.Unlock()

	DefaultLauncherCache.mu.Lock()
	epochBefore := DefaultLauncherCache.epoch
	DefaultLauncherCache.mu.Unlock()

	d.Invalidate()

	d.mu.Lock()
	invalidated := d.invalidated
	d.mu.Unlock()
	if d.Loaded() || invalidated != 3 {
		t.Fatalf("invalidation state loaded=%v invalidated=%d", d.Loaded(), invalidated)
	}
	if _, shellPath := d.CodexLookupInfo(); shellPath != "" {
		t.Fatalf("shellPath not cleared: %q", shellPath)
	}
	DefaultLauncherCache.mu.Lock()
	epochAfter := DefaultLauncherCache.epoch
	DefaultLauncherCache.mu.Unlock()
	if epochAfter != epochBefore+1 {
		t.Fatalf("detail epoch = %d, want %d", epochAfter, epochBefore+1)
	}
}

func TestDiscoveryReadsReturnIndependentCopies(t *testing.T) {
	d, _ := newDiscoveryTest()
	scan := NewDiscoveryScan([]proto.Launcher{{Name: "a"}}, nil, map[string]string{"a": "/bin/a"}).
		WithAgy("", map[string]map[string]string{"a": {"K": "v"}})
	if _, err := d.Refresh(context.Background(), false, testScanner(scan, nil), func() string { return "rc" }, nil); err != nil {
		t.Fatal(err)
	}
	rows := d.List()
	rows[0].Name = "mutated"
	if got := d.List(); got[0].Name != "a" {
		t.Fatalf("List aliased cache: %+v", got)
	}
	_, _, _, _, scripts, _ := d.AgySnapshot()
	scripts["a"] = "mutated"
	if d.ScriptPath("a") != "/bin/a" {
		t.Fatalf("Scripts map aliased cache: %q", d.ScriptPath("a"))
	}
	envs := d.AgyEnvs()
	envs["a"]["K"] = "mutated"
	if got, _ := d.AgyEnv("a"); got["K"] != "v" {
		t.Fatalf("AgyEnvs map aliased cache: %+v", got)
	}
}

func TestDiscoveryCachedWithSettingsBackgroundRefreshAndChange(t *testing.T) {
	d, clk := newDiscoveryTest()
	old := []proto.Launcher{{Name: "old"}}
	if _, err := d.Refresh(context.Background(), false,
		testScanner(NewDiscoveryScan(old, nil, nil), nil), func() string { return "rc" }, nil); err != nil {
		t.Fatal(err)
	}
	clk.advance(DiscoveryListTTL + time.Minute)

	started := make(chan struct{}, 1)
	release := make(chan struct{})
	scanner := func(context.Context) (DiscoveryScan, error) {
		started <- struct{}{}
		<-release
		return NewDiscoveryScan([]proto.Launcher{{Name: "new"}}, nil, nil), nil
	}
	type change struct{ old, fresh []proto.Launcher }
	changed := make(chan change, 1)
	list, _ := d.CachedWithSettings(scanner, func() string { return "rc" },
		func(old, fresh []proto.Launcher) { changed <- change{old, fresh} })
	if len(list) != 1 || list[0].Name != "old" {
		t.Fatalf("cached reply = %+v", list)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("background scan did not start")
	}
	d.mu.Lock()
	fetching := d.fetching
	d.mu.Unlock()
	if !fetching {
		t.Fatal("fetching = false while scan runs")
	}
	close(release)
	select {
	case got := <-changed:
		if got.old[0].Name != "old" || got.fresh[0].Name != "new" {
			t.Fatalf("changed callback = %+v -> %+v", got.old, got.fresh)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("change callback did not run")
	}
}

func TestDiscoveryRefreshFailureKeepsLastList(t *testing.T) {
	d, clk := newDiscoveryTest()
	kept := []proto.Launcher{{Name: "kept"}}
	if _, err := d.Refresh(context.Background(), false,
		testScanner(NewDiscoveryScan(kept, nil, nil), nil), func() string { return "rc" }, nil); err != nil {
		t.Fatal(err)
	}
	clk.advance(DiscoveryListTTL + time.Minute)
	scan := func(context.Context) (DiscoveryScan, error) {
		return DiscoveryScan{}, errors.New("shell hung")
	}
	got, err := d.Refresh(context.Background(), false, scan, func() string { return "rc" }, nil)
	if err != nil || len(got) != 1 || got[0].Name != "kept" {
		t.Fatalf("fallback list = %v err=%v", got, err)
	}
	if !d.at.Equal(clk.now()) || !d.failed {
		t.Fatal("failed read did not start the retry interval")
	}
}

// The same startup-file stamp read inside one locked snapshot is returned with
// the list; a stamp change between snapshot and RC read must not verify.
func TestAgySnapshotKeepsStampUnderLock(t *testing.T) {
	d, _ := newDiscoveryTest()
	if _, err := d.Refresh(context.Background(), true,
		testScanner(NewDiscoveryScan([]proto.Launcher{{Name: "agy"}}, nil, nil), nil), func() string { return "rc" }, nil); err != nil {
		t.Fatal(err)
	}
	bin, rc, ready, _, _, _ := d.AgySnapshot()
	if !ready || rc != "rc" || bin != "" {
		t.Fatalf("snapshot = %q rc=%q ready=%v", bin, rc, ready)
	}
}

func TestForcedRefreshDoesNotReusePreExistingInFlightScan(t *testing.T) {
	d, clk := newDiscoveryTest()
	stamp := func() string { return "rc" }
	named := func(names ...string) (DiscoveryScan, error) {
		var list []proto.Launcher
		for _, name := range names {
			list = append(list, proto.Launcher{Name: name})
		}
		return NewDiscoveryScan(list, nil, nil), nil
	}
	if _, err := d.Refresh(t.Context(), true, func(context.Context) (DiscoveryScan, error) { return named("initial") }, stamp, nil); err != nil {
		t.Fatal(err)
	}
	clk.advance(DiscoveryListTTL + time.Minute)
	scan1Started, releaseScan1 := make(chan struct{}), make(chan struct{})
	unlockScan1 := sync.OnceFunc(func() { close(releaseScan1) })
	t.Cleanup(unlockScan1)
	var installed atomic.Bool
	var scans atomic.Int32
	scan := func(context.Context) (DiscoveryScan, error) {
		if scans.Add(1) == 1 {
			close(scan1Started)
			<-releaseScan1
			return named("claude")
		}
		if installed.Load() {
			return named("claude", "codex")
		}
		return named("claude")
	}
	type answer struct {
		list []proto.Launcher
		err  error
	}
	call := func(ctx context.Context, forced bool, onJoin func()) chan answer {
		done := make(chan answer, 1)
		go func() {
			ls, err := d.Refresh(ctx, forced, scan, stamp, onJoin)
			done <- answer{ls, err}
		}()
		return done
	}
	bgDone := call(context.Background(), false, nil)
	<-scan1Started
	// Install codex after scan #1 has begun: ordinary reads share scan #1, concurrent forced refreshes
	// coalesce into one new scan #2, and a canceled forced refresh returns without triggering a rescan.
	installed.Store(true)
	ordinaryJoined := make(chan struct{})
	ordinaryDone := call(context.Background(), false, func() { close(ordinaryJoined) })
	<-ordinaryJoined
	cancelCtx, cancel := context.WithCancel(context.Background())
	canceledJoined := make(chan struct{})
	canceledDone := call(cancelCtx, true, func() { close(canceledJoined) })
	<-canceledJoined
	cancel()
	if got := <-canceledDone; !errors.Is(got.err, context.Canceled) {
		t.Fatalf("canceled forced refresh = %v, %v; want context.Canceled", got.list, got.err)
	}
	forcedJoined := make(chan struct{}, 2)
	forcedDones := []chan answer{
		call(context.Background(), true, func() { forcedJoined <- struct{}{} }),
		call(context.Background(), true, func() { forcedJoined <- struct{}{} }),
	}
	<-forcedJoined
	<-forcedJoined
	unlockScan1()
	hasCodex := func(ls []proto.Launcher) bool {
		return slices.ContainsFunc(ls, func(l proto.Launcher) bool { return l.Name == "codex" })
	}
	for name, ch := range map[string]chan answer{"background": bgDone, "ordinary": ordinaryDone} {
		if got := <-ch; got.err != nil || hasCodex(got.list) {
			t.Fatalf("%s scan = %v, %v; want pre-install list", name, got.list, got.err)
		}
	}
	for i, ch := range forcedDones {
		if got := <-ch; got.err != nil || !hasCodex(got.list) {
			t.Fatalf("forced refresh %d returned stale pre-install list: %v, err=%v", i, got.list, got.err)
		}
	}
	if got := scans.Load(); got != 2 {
		t.Fatalf("scan count = %d, want 2 (pre-existing scan + single coalesced rescan)", got)
	}
}
