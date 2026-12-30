//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package knowledge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/heavydisk"
)

// heavyLog records the knowledge base's log lines; safe for the lanes' goroutines.
type heavyLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *heavyLog) logf(format string, args ...any) {
	l.mu.Lock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
	l.mu.Unlock()
}

func (l *heavyLog) count(sub string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, line := range l.lines {
		if strings.Contains(line, sub) {
			n++
		}
	}
	return n
}

// hostTool stands for a backup or snapshot tool: its own descriptor on the lock file, flock(2) directly.
type hostTool struct {
	t *testing.T
	f *os.File
}

func newHostTool(t *testing.T, path string) *hostTool {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDONLY|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return &hostTool{t: t, f: f}
}

func (h *hostTool) try() error { return syscall.Flock(int(h.f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) }

func (h *hostTool) lock() {
	h.t.Helper()
	if err := h.try(); err != nil {
		h.t.Fatalf("host tool lock: %v", err)
	}
}

func (h *hostTool) unlock() {
	h.t.Helper()
	if err := syscall.Flock(int(h.f.Fd()), syscall.LOCK_UN); err != nil {
		h.t.Fatalf("host tool unlock: %v", err)
	}
}

// heavyDiskFixture is a knowledge base on a quiet synthetic host, its log, and the host tool on its lock file.
func heavyDiskFixture(t *testing.T) (*Component, *kb.Engine, *heavyLog, *hostTool) {
	t.Helper()
	log := &heavyLog{}
	c := kbServiceOn(t, newFakeHub(), nil, t.TempDir(), log.logf)
	c.kbPressure.sample = func() kbResourceSample { return kbResourceSample{} }
	c.heavyDisk.getenv = func(string) string { return "" }
	e := kbEng(t, c)
	return c, e, log, newHostTool(t, heavydisk.PathFor(e.Store.Dir, nil))
}

func TestHeavyDiskStepDefersWhileAHostToolHoldsTheLock(t *testing.T) {
	c, e, log, tool := heavyDiskFixture(t)
	path := heavydisk.PathFor(e.Store.Dir, nil)
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	tool.lock()
	ran := 0
	for i := 0; i < 3; i++ {
		if c.heavyDiskStep(context.Background(), e, kbHeavyScan, true, func(context.Context) { ran++ }) {
			t.Fatal("a heavy step ran while the host tool held the lock")
		}
	}
	if ran != 0 {
		t.Fatalf("the deferred step ran %d time(s)", ran)
	}
	if n := log.count("kb: heavy-disk: step=archive_scan action=yield reason=lock_held retry=next_round"); n != 1 {
		t.Fatalf("yield log lines = %d, want exactly one while the reason holds", n)
	}
	if n := log.count(path); n != 0 {
		t.Fatal("the log names the lock file's path")
	}
	tool.unlock()
	held := false
	if !c.heavyDiskStep(context.Background(), e, kbHeavyScan, true, func(ctx context.Context) {
		held = heavydisk.SessionFrom(ctx).Held()
		if err := tool.try(); !errors.Is(err, syscall.EWOULDBLOCK) {
			t.Errorf("host tool while the step runs: %v, want EWOULDBLOCK", err)
		}
	}) {
		t.Fatal("the step did not run after the host tool unlocked")
	}
	if !held {
		t.Fatal("the step's context carries no held session")
	}
	if n := log.count("kb: heavy-disk: step=archive_scan action=resume after=lock_held"); n != 1 {
		t.Fatalf("resume log lines = %d, want 1", n)
	}
	tool.lock() // released after the step: the host tool gets it at once
	tool.unlock()
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("the lock file changed inode or vanished: %v", err)
	}
}

func TestHeavyDiskStepYieldsToHostPressureUpToItsCap(t *testing.T) {
	c, e, log, _ := heavyDiskFixture(t)
	var mu sync.Mutex
	pressured := true
	c.kbPressure.sample = func() kbResourceSample {
		mu.Lock()
		defer mu.Unlock()
		if pressured {
			return kbResourceSample{ioFull10: 99}
		}
		return kbResourceSample{}
	}
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	c.heavyDisk.now = func() time.Time { return now }
	step := func() bool {
		return c.heavyDiskStep(context.Background(), e, kbHeavyPrune, true, func(context.Context) {})
	}
	if step() {
		t.Fatal("a heavy step ran under host pressure")
	}
	now = now.Add(kbHeavyDiskPressureMax - time.Second)
	if step() {
		t.Fatal("a heavy step ran under host pressure before its cap")
	}
	if n := log.count("step=daily_prune action=yield reason=host_pressure"); n != 1 {
		t.Fatalf("pressure yield log lines = %d, want 1", n)
	}
	now = now.Add(2 * time.Second)
	if !step() {
		t.Fatal("a heavy step still deferred past kbHeavyDiskPressureMax: it would starve")
	}
	// A step that does not yield to pressure (its caller has its own pressure gate) runs under pressure at once.
	if !c.heavyDiskStep(context.Background(), e, kbHeavyIndex, false, func(context.Context) {}) {
		t.Fatal("a step without pressure yielding deferred to pressure")
	}
	// A quiet moment ends the run of deferrals: the next pressure starts a fresh cap.
	mu.Lock()
	pressured = false
	mu.Unlock()
	if !c.heavyDisk.pressureDefers(kbHeavyPrune, true) {
		t.Fatal("first deferral of a fresh run")
	}
	if c.heavyDisk.pressureDefers(kbHeavyPrune, false) {
		t.Fatal("deferred without pressure")
	}
	if !c.heavyDisk.pressureDefers(kbHeavyPrune, true) {
		t.Fatal("a quiet sample did not reset the cap")
	}
}

func TestHeavyDiskStepHonorsACancelledContext(t *testing.T) {
	c, e, _, tool := heavyDiskFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if c.heavyDiskStep(ctx, e, kbHeavyScan, true, func(context.Context) { t.Error("ran with a cancelled context") }) {
		t.Fatal("a step ran with a cancelled context")
	}
	tool.lock() // nothing was left held
	tool.unlock()
}

func TestStartupPassesWaitForTheHeavyDiskLock(t *testing.T) {
	c, e, _, tool := heavyDiskFixture(t)
	tool.lock()
	c.kbStartupPasses(context.Background(), e)
	if c.kb.passed || c.kb.startupStep != 0 {
		t.Fatalf("startup passes advanced while the host tool held the lock: passed=%v step=%d", c.kb.passed, c.kb.startupStep)
	}
	tool.unlock()
	c.kbStartupPasses(context.Background(), e)
	if !c.kb.passed {
		t.Fatal("startup passes did not finish once the lock was free")
	}
	if report, err := e.ReconcileLegacyItemMetadata(t.Context()); err != nil || !report.Skipped {
		t.Fatalf("startup did not complete legacy metadata reconciliation: %+v, %v", report, err)
	}
}

func TestArchiveScanStaysDueWhileTheLockIsHeld(t *testing.T) {
	c, e, _, tool := heavyDiskFixture(t)
	// The archive scan's cadence moved to the chat-compression/project lanes; their scans embed kbScans.
	r := &kbScans{}
	tool.lock()
	if _, _, ok := c.dueHeavyDisk(context.Background(), e, kbHeavyScan, r.due); ok {
		t.Fatal("the archive scan started while the host tool held the lock")
	}
	if !r.due(time.Now()) {
		t.Fatal("a deferred archive scan is no longer due")
	}
	tool.unlock()
	_, s, ok := c.dueHeavyDisk(context.Background(), e, kbHeavyScan, r.due)
	if !ok || !s.Held() {
		t.Fatalf("the archive scan did not start once the lock was free: ok=%v", ok)
	}
	s.End()
	r.ran(time.Now(), false)
	if _, _, ok := c.dueHeavyDisk(context.Background(), e, kbHeavyScan, r.due); ok {
		t.Fatal("a scan that is not due took the lock")
	}
}

func TestIndexLaneDefersForTheLockWithoutFailureBackoff(t *testing.T) {
	c, e, log, tool := heavyDiskFixture(t)
	r := &kbIndexRuns{failed: 2, wait: kbIndexRetry, last: time.Now().Add(-kbIndexEveryBusy - time.Minute)}
	last := r.last
	e.Store.SearchIndexPurge()
	tool.lock()
	if c.kbIndexLane(context.Background(), e, r) {
		t.Fatal("the index lane ran while the host tool held the lock")
	}
	if r.failed != 2 || r.wait != kbIndexRetry || !r.last.Equal(last) {
		t.Fatalf("a lock deferral changed the failure bookkeeping: %+v", r)
	}
	if n := log.count("step=search_index action=yield reason=lock_held"); n != 1 {
		t.Fatalf("index yield log lines = %d, want 1", n)
	}
	tool.unlock()
	if !c.kbIndexLane(context.Background(), e, r) {
		t.Fatal("the index lane did not run once the lock was free")
	}
	tool.lock() // the run released it
	tool.unlock()
}

// stopCtx is a context the test ends with the error it chooses, so a wait's exit path is exact without a timer.
type stopCtx struct {
	context.Context
	once sync.Once
	done chan struct{}
	err  error
}

func newStopCtx(parent context.Context) *stopCtx {
	return &stopCtx{Context: parent, done: make(chan struct{})}
}

func (s *stopCtx) Done() <-chan struct{} { return s.done }

func (s *stopCtx) Err() error {
	select {
	case <-s.done:
		return s.err
	default:
		return nil
	}
}

func (s *stopCtx) stop(err error) { s.once.Do(func() { s.err = err; close(s.done) }) }

// waitingFixture starts waitForKBBackground under pressure with a held session and returns once it has given the
// lock back (the host tool can take it).
func waitingFixture(t *testing.T) (*hostTool, *heavydisk.Session, *stopCtx, <-chan error) {
	t.Helper()
	c, e, _, tool := heavyDiskFixture(t)
	c.kbPressure.sample = func() kbResourceSample { return kbResourceSample{fgWaiting: 1} }
	s, err := c.heavyDisk.lockFor(e.Store.Dir).Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.End)
	ctx := newStopCtx(heavydisk.WithSession(context.Background(), s))
	t.Cleanup(func() { ctx.stop(context.Canceled) })
	out := make(chan error, 1)
	go func() { out <- c.waitForKBBackground(ctx, e) }()
	for tool.try() != nil { // the wait gives the lock back right after its first pressure decision
		runtime.Gosched()
	}
	tool.unlock()
	return tool, s, ctx, out
}

func TestBackgroundWaitGivesTheLockBackAndStopsWhenTheHostTakesIt(t *testing.T) {
	tool, s, ctx, out := waitingFixture(t)
	tool.lock()
	ctx.stop(context.DeadlineExceeded) // the caller's own budget ran out: it would go on, so it must take the lock back
	if err := <-out; !errors.Is(err, heavydisk.ErrBusy) {
		t.Fatalf("wait after the host tool took the lock = %v, want heavydisk.ErrBusy", err)
	}
	if s.Held() {
		t.Fatal("a session that could not take the lock back reports Held")
	}
	tool.unlock()
}

func TestBackgroundWaitTakesTheLockBackBeforeTheJobGoesOn(t *testing.T) {
	tool, s, ctx, out := waitingFixture(t)
	ctx.stop(context.DeadlineExceeded)
	if err := <-out; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("wait = %v, want the caller's own deadline", err)
	}
	if !s.Held() {
		t.Fatal("the session did not take the lock back")
	}
	if err := tool.try(); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatalf("host tool after the job resumed: %v, want EWOULDBLOCK", err)
	}
}

func TestBackgroundWaitCancelledLeavesTheLockFree(t *testing.T) {
	tool, s, ctx, out := waitingFixture(t)
	ctx.stop(context.Canceled)
	if err := <-out; !errors.Is(err, context.Canceled) {
		t.Fatalf("wait = %v, want context.Canceled", err)
	}
	if s.Held() {
		t.Fatal("a cancelled wait took the lock back")
	}
	tool.lock()
	tool.unlock()
}

func TestDiskStatsWalkDefersWhileTheLockIsHeld(t *testing.T) {
	c, e, log, tool := heavyDiskFixture(t)
	walks := 0
	var walkHeld bool
	c.kbDisk.measureFn = func(ctx context.Context, _ *kb.Store, _ func(context.Context) error) (int64, int64, error) {
		walks++
		walkHeld = heavydisk.SessionFrom(ctx).Held()
		return 4096, 512, nil
	}
	tool.lock()
	now := time.Now()
	c.kbDisk.nowFn = func() time.Time { return now }
	if done := c.maybeRefreshKBDisk(context.Background(), e, now); done != nil {
		<-done
	}
	if walks != 0 {
		t.Fatal("the disk walk ran while the host tool held the lock")
	}
	if n := log.count("step=disk_stats action=yield reason=lock_held"); n != 1 {
		t.Fatalf("stats yield log lines = %d, want 1", n)
	}
	if done := c.maybeRefreshKBDisk(context.Background(), e, now); done != nil {
		t.Fatal("a deferred walk was retried before its cooldown")
	}
	tool.unlock()
	later := now.Add(kbStatsDiskRetry + time.Second)
	done := c.maybeRefreshKBDisk(context.Background(), e, later)
	if done == nil {
		t.Fatal("no walk after the cooldown")
	}
	<-done
	if walks != 1 || !walkHeld {
		t.Fatalf("walks = %d held = %v, want one walk under the lock", walks, walkHeld)
	}
	snap, _ := c.kbDisk.snapshot(e.Store.Dir, later)
	if snap.Bytes != 4096 || snap.IndexBytes != 512 {
		t.Fatalf("snapshot after the walk = %+v", snap)
	}
}

func TestDiskStatsWalkStopsWhenTheHostTakesTheLockMidWalk(t *testing.T) {
	c, e, log, tool := heavyDiskFixture(t)
	var toolErr error
	c.kbDisk.measureFn = func(ctx context.Context, _ *kb.Store, _ func(context.Context) error) (int64, int64, error) {
		// What a yield that waited and found the lock taken returns.
		heavydisk.SessionFrom(ctx).Pause()
		toolErr = tool.try()
		return 0, 0, heavydisk.SessionFrom(ctx).Resume(ctx)
	}
	if done := c.maybeRefreshKBDisk(context.Background(), e, time.Now()); done != nil {
		<-done
	}
	if toolErr != nil {
		t.Fatalf("the host tool could not take the lock while the walk paused: %v", toolErr)
	}
	if n := log.count("step=disk_stats action=yield reason=lock_held"); n != 1 {
		t.Fatalf("stats yield log lines = %d, want 1", n)
	}
	if n := log.count("kb: stats: measuring the data directory"); n != 0 {
		t.Fatal("a lock deferral was logged as a failed measurement")
	}
	snap, _ := c.kbDisk.snapshot(e.Store.Dir, time.Now())
	if !snap.MeasuredAt.IsZero() {
		t.Fatalf("a deferred walk published a measurement: %+v", snap)
	}
	tool.unlock()
}

func TestHeavyDiskStepsAreSafeConcurrently(t *testing.T) {
	c, e, _, tool := heavyDiskFixture(t)
	steps := []string{kbHeavyScan, kbHeavyRecPrune, kbHeavyPrune, kbHeavyIndex, kbHeavyDiskStats, kbHeavyStartup}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for j := 0; j < 20; j++ {
				step := steps[(i+j)%len(steps)]
				c.heavyDiskStep(context.Background(), e, step, j%2 == 0, func(ctx context.Context) {
					s := heavydisk.SessionFrom(ctx)
					s.Pause()
					_ = s.Resume(ctx)
				})
			}
		}()
	}
	close(start)
	wg.Wait()
	tool.lock() // every step released its share
	tool.unlock()
}

func TestHeavyDiskLockFollowsTheOverride(t *testing.T) {
	c, e, _, _ := heavyDiskFixture(t)
	override := t.TempDir() + "/host.lock"
	c.heavyDisk.getenv = func(key string) string {
		if key == heavydisk.EnvPath {
			return override
		}
		return ""
	}
	tool := newHostTool(t, override)
	tool.lock()
	if c.heavyDiskStep(context.Background(), e, kbHeavyScan, false, func(context.Context) {}) {
		t.Fatal("a step ran while the host tool held the overridden lock file")
	}
	tool.unlock()
	if !c.heavyDiskStep(context.Background(), e, kbHeavyScan, false, func(context.Context) {}) {
		t.Fatal("the step did not run on the free overridden lock file")
	}
}

func TestHeavyDiskStepRunsUnlockedWhenTheLockFileCannotBeOpened(t *testing.T) {
	c, e, log, _ := heavyDiskFixture(t)
	good := t.TempDir() + "/host.lock"
	path := t.TempDir() + "/missing-dir/host.lock" // its directory does not exist: no open can succeed
	c.heavyDisk.getenv = func(string) string { return path }
	ran := 0
	for i := 0; i < 2; i++ {
		if !c.heavyDiskStep(context.Background(), e, kbHeavyScan, false, func(ctx context.Context) {
			ran++
			if heavydisk.SessionFrom(ctx).Held() {
				t.Error("a step without a lock file reports a held session")
			}
		}) {
			t.Fatal("an unopenable lock file stopped the step")
		}
	}
	if ran != 2 {
		t.Fatalf("the step ran %d time(s), want 2", ran)
	}
	if n := log.count("kb: heavy-disk: step=archive_scan action=run_unlocked reason=lock_unavailable retry=every_round"); n != 1 {
		t.Fatalf("run_unlocked log lines = %d, want exactly one", n)
	}
	if n := log.count("missing-dir"); n != 0 {
		t.Fatal("the log names the lock file's path")
	}
	c.heavyDisk.getenv = func(string) string { return good }
	if !c.heavyDiskStep(context.Background(), e, kbHeavyScan, false, func(context.Context) {}) {
		t.Fatal("the step did not run once the lock file could be opened")
	}
	if n := log.count("kb: heavy-disk: step=archive_scan action=resume after=lock_unavailable"); n != 1 {
		t.Fatalf("resume log lines = %d, want 1", n)
	}
}

func TestIndexLaneThatLosesTheLockMidRunIsADeferral(t *testing.T) {
	c, e, log, tool := heavyDiskFixture(t)
	calls := 0
	var spun chan struct{}
	e.SetBackgroundWait(func(ctx context.Context) error {
		calls++
		if calls != 1 {
			return c.waitForKBBackground(ctx, e)
		}
		// A foreground read arrives at the update's first yield point; while the run waits it gives the lock
		// back, the host tool takes it, and the run's own wait then ends.
		c.kbPressure.noteInteraction(time.Now())
		stop := newStopCtx(ctx)
		spun = make(chan struct{})
		go func() {
			defer close(spun)
			for tool.try() != nil {
				runtime.Gosched()
			}
			stop.stop(context.DeadlineExceeded)
		}()
		return c.waitForKBBackground(stop, e)
	})
	r := &kbIndexRuns{failed: 2, wait: kbIndexRetry, last: time.Now().Add(-kbIndexEveryBusy - time.Minute)}
	last := r.last
	e.Store.SearchIndexPurge()
	if !c.kbIndexLane(context.Background(), e, r) {
		t.Fatal("the index lane did not start with the lock free")
	}
	if calls == 0 || spun == nil {
		t.Fatal("the update never reached its yield point")
	}
	<-spun
	if r.failed != 2 || r.wait != kbIndexRetry || !r.last.Equal(last) {
		t.Fatalf("losing the lock mid-run changed the failure bookkeeping: %+v", r)
	}
	if n := log.count("kb: heavy-disk: step=search_index action=yield reason=lock_held"); n != 1 {
		t.Fatalf("index yield log lines = %d, want 1", n)
	}
	if n := log.count("kb: search index:"); n != 0 {
		t.Fatal("a lock deferral was logged as an index failure")
	}
	tool.unlock()
	tool.lock() // the run released its share: nothing in the process still holds the file
	tool.unlock()
}

func TestIndexLaneReleasesTheLockWhenTheUpdatePanics(t *testing.T) {
	c, e, _, tool := heavyDiskFixture(t)
	e.SetBackgroundWait(func(context.Context) error { panic("synthetic update panic") })
	r := &kbIndexRuns{last: time.Now().Add(-kbIndexEveryBusy - time.Minute)}
	e.Store.SearchIndexPurge()
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("the synthetic panic did not reach the caller")
			}
		}()
		c.kbIndexLane(context.Background(), e, r) // RunLane's guard recovers this in production
	}()
	tool.lock() // the deferred End gave the share back
	tool.unlock()
}

func TestProjectScanAfterCompressionPressureCap(t *testing.T) {
	t.Setenv(kbArchiveMaintenanceEnv, "normal")
	c, e, _, _ := heavyDiskFixture(t)
	c.kbPressure.sample = func() kbResourceSample { return kbResourceSample{ioFull10: 99} }
	now := time.Now()
	c.heavyDisk.now = func() time.Time { return now }
	scans := &kbScanMaintenance{}
	c.kbMaintainScans(t.Context(), e, scans)
	if !scans.compression.last.IsZero() || !scans.projects.last.IsZero() {
		t.Fatal("heavy scans must initially defer under pressure")
	}
	now = now.Add(kbHeavyDiskPressureMax)
	c.kbMaintainScans(t.Context(), e, scans)
	if scans.compression.last.IsZero() {
		t.Fatal("compression did not run first at the pressure cap")
	}
	if scans.projects.last.IsZero() {
		t.Fatal("compression reset the due project scan's pressure budget")
	}
}

func TestSummaryScanUnderPressureAndHostLock(t *testing.T) {
	t.Setenv(kbArchiveMaintenanceEnv, "normal")
	c, e, _, tool := heavyDiskFixture(t)
	c.kbPressure.sample = func() kbResourceSample { return kbResourceSample{ioFull10: 99} }
	now := time.Now()
	c.heavyDisk.now = func() time.Time { return now }
	e.Store.RecordSourceEvents = func() bool { return true }
	putRetainSummary(t, e, "bridge", "Original.", nil)
	putRetainSummary(t, e, "garden", "Unchanged.", nil)
	path := e.Store.Path(kb.KindProject, "bridge", "summary.md")
	edit := func(text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		stamp := time.Now().Add(-time.Hour)
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	scans := &kbScanMaintenance{}
	scan := func(want int) {
		t.Helper()
		c.kbMaintainScans(t.Context(), e, scans)
		if !scans.projects.last.IsZero() {
			t.Fatal("full project scan ran under pressure before its cap")
		}
		events, err := e.Store.SourceEventReceipts(0, 10)
		if err != nil || len(events) != want {
			t.Fatalf("got %d receipts, want %d: %v", len(events), want, err)
		}
		for _, event := range events[2:] {
			ref := event.SourceRefs[0]
			if ref.SourceID != "project:bridge" {
				t.Fatal("unchanged project was republished")
			}
		}
	}
	edit("Changed.")
	tool.lock()
	scan(2)
	tool.unlock()
	scan(3)
	edit("Changed again.")
	scan(3) // Repeated kicks while the full scan is due must respect the summary interval.
	scans.summaries = scans.summaries.Add(-kbScanEvery)
	scan(4)
	scans.summaries = scans.summaries.Add(-kbScanEvery)
	scan(4)

	edit("Changed while offline.")
	st, err := kb.NewStore(e.Store.Dir)
	if err != nil {
		t.Fatal(err)
	}
	st.RecordSourceEvents = func() bool { return true }
	e = &kb.Engine{Store: st}
	scans = &kbScanMaintenance{}
	scan(5)
	scans.summaries = scans.summaries.Add(-kbScanEvery)
	scan(5)
}
