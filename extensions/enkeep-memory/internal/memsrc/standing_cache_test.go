package memsrc

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func makeStandingTestState(n int, marker string) *store.State {
	st := &store.State{
		Entries:    make(map[string]*entry.Entry, n),
		ActiveDays: []string{"2026-12-20", "2026-12-25"},
	}
	facets := []entry.Facet{entry.Interaction, entry.Workflow, entry.Judgement}
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("i-%02d", i)
		st.Entries[id] = &entry.Entry{
			ID:     id,
			Facet:  facets[i%len(facets)],
			Grain:  entry.Class,
			Text:   fmt.Sprintf("%s synthetic preference entry %02d", marker, i),
			Status: entry.Stable,
			Count:  3 + (n - i),
			Origin: entry.Behavior,
			First:  "2026-12-20",
			Last:   "2026-12-25",
			Leverage: &entry.Leverage{
				Reach:   entry.ReachCrossProject,
				Horizon: entry.HorizonLasting,
			},
		}
	}
	return st
}

// TestStandingCache_Concurrent4KAnd16KDoNotBlockEachOther verifies that concurrent
// cold 4K and 16K standing builds execute in parallel outside standingCache.mu
// (no mutual waiting) and both remain resident in separate cache slots afterward.
func TestStandingCache_Concurrent4KAnd16KDoNotBlockEachOther(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	st := makeStandingTestState(8, "concurrent")
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32

	restore := SetStandingBuildHooksForTest(func() {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		entered <- struct{}{}
		<-release
		inFlight.Add(-1)
	}, nil)
	defer restore()

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, room := range []int{4096, 16384} {
		wg.Add(1)
		go func(r int) {
			defer wg.Done()
			entries, err := StandingEntriesWithContext(context.Background(), st, nil, nil, Params{
				AsOfDay:         "2026-12-25",
				ResidentBytes:   r,
				StandingProfile: StandingProfileLegacy,
			})
			if err != nil {
				errs <- fmt.Errorf("room=%d: %w", r, err)
				return
			}
			if len(entries) == 0 {
				errs <- fmt.Errorf("room=%d: empty standing entries", r)
			}
		}(room)
	}

	// Both 4K and 16K must enter workStandingSet concurrently before either completes.
	for i := 0; i < 2; i++ {
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			close(release)
			t.Fatalf("only %d of 2 concurrent rooms (4K/16K) entered standing build; lock serialization detected", i)
		}
	}
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if maxInFlight.Load() < 2 {
		t.Fatalf("max concurrent standing builds = %d, want >= 2", maxInFlight.Load())
	}

	// Follow-up reads for both 4K and 16K must hit their respective slots without rebuilding.
	restore()
	buildsBefore := standingBuilds.Load()
	for _, room := range []int{4096, 16384} {
		if _, err := StandingEntriesWithContext(context.Background(), st, nil, nil, Params{
			AsOfDay:         "2026-12-25",
			ResidentBytes:   room,
			StandingProfile: StandingProfileLegacy,
		}); err != nil {
			t.Fatalf("warm read room=%d: %v", room, err)
		}
	}
	if got := standingBuilds.Load() - buildsBefore; got != 0 {
		t.Fatalf("warm 4K+16K reads triggered %d extra standing builds, want 0", got)
	}
}

// TestStandingCache_FourSlotsAndSnapshotSwitchDropsAll verifies 4 distinct
// room/profile slots coexist without thrashing and switching snapshots drops all
// previous slots immediately.
func TestStandingCache_FourSlotsAndSnapshotSwitchDropsAll(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	st1 := makeStandingTestState(6, "snap-one")
	combos := []struct {
		room    int
		profile string
	}{
		{4096, StandingProfileLegacy},
		{16384, StandingProfileLegacy},
		{4096, StandingProfileCore15},
		{16384, StandingProfileApplicability},
	}

	buildsBefore := standingBuilds.Load()
	for _, c := range combos {
		if _, err := StandingEntriesWith(st1, nil, nil, Params{
			AsOfDay:         "2026-12-25",
			ResidentBytes:   c.room,
			StandingProfile: c.profile,
		}); err != nil {
			t.Fatalf("cold %+v: %v", c, err)
		}
	}
	if got := standingBuilds.Load() - buildsBefore; got != 4 {
		t.Fatalf("4 distinct combos triggered %d builds, want 4", got)
	}

	// Re-reading all 4 combos must hit cache with 0 rebuilds.
	buildsMid := standingBuilds.Load()
	for _, c := range combos {
		if _, err := StandingEntriesWith(st1, nil, nil, Params{
			AsOfDay:         "2026-12-25",
			ResidentBytes:   c.room,
			StandingProfile: c.profile,
		}); err != nil {
			t.Fatalf("warm %+v: %v", c, err)
		}
	}
	if got := standingBuilds.Load() - buildsMid; got != 0 {
		t.Fatalf("4-slot warm reads triggered %d builds, want 0", got)
	}

	// Switching to a new snapshot drops all old slots immediately.
	st2 := makeStandingTestState(6, "snap-two")
	if _, err := StandingEntriesWith(st2, nil, nil, Params{
		AsOfDay:         "2026-12-25",
		ResidentBytes:   4096,
		StandingProfile: StandingProfileLegacy,
	}); err != nil {
		t.Fatalf("st2 read: %v", err)
	}
	standingCache.mu.RLock()
	gotSt := standingCache.st
	gotSlots := len(standingCache.slots)
	standingCache.mu.RUnlock()
	if gotSt != st2 || gotSlots != 1 {
		t.Fatalf("after snapshot switch: st_match=%t slots=%d, want true and 1", gotSt == st2, gotSlots)
	}
}

// TestStandingCache_CancelExitsImmediatelyAndReleasesHandles verifies that
// canceling ctx during StandingEntriesWithContext exits immediately while the
// detached background standingSF build retains ClaimsReadCache and its own
// LookupScoped cold-FD lease until completion, then releases both to 0.
func TestStandingCache_CancelExitsImmediatelyAndReleasesHandles(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	const asOf = "2026-12-14"
	dir := t.TempDir()
	stFile, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	stFile.Lock()
	stFile.S.ActiveDays = []string{"2026-08-01", asOf}
	for i := 0; i < 6; i++ {
		cid := fmt.Sprintf("stand-ctx-cold-%02d", i)
		stFile.S.Entries[cid] = &entry.Entry{
			ID: cid, Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
			Status: entry.Dormant, Origin: entry.Behavior,
			Text: fmt.Sprintf("Synthetic cold member %02d", i), First: "2026-08-01", Last: "2026-08-05", Count: 1,
		}
		hid := fmt.Sprintf("stand-ctx-hot-%02d", i)
		stFile.S.Entries[hid] = &entry.Entry{
			ID: hid, Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Class,
			Status: entry.Stable, Origin: entry.Behavior,
			Text: fmt.Sprintf("Synthetic hot container %02d", i), Members: []string{cid},
			First: asOf, Last: asOf, Count: 2,
			Leverage: &entry.Leverage{Reach: entry.ReachCrossProject, Horizon: entry.HorizonLasting},
		}
	}
	if err := stFile.Save(); err != nil {
		stFile.Unlock()
		t.Fatal(err)
	}
	if err := stFile.Retier(asOf); err != nil {
		stFile.Unlock()
		t.Fatal(err)
	}
	stFile.Unlock()
	if err := stFile.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	for _, e := range reopened.S.Entries {
		if e != nil {
			e.InvalidateColdClaimsSummary()
		}
	}

	buildStarted := make(chan struct{})
	releaseBuild := make(chan struct{})
	var onceStart sync.Once
	restore := SetStandingBuildHooksForTest(func() {
		onceStart.Do(func() {
			close(buildStarted)
			<-releaseBuild
		})
	}, nil)
	defer restore()

	outerRC := exitline.NewContainerClaimsReadCache(64)
	outerLC, releaseOuterLC := store.AcquireScopedEntryLookupCache(reopened.S)
	outerSrc := &exitline.ClaimsSource{
		Mode:              exitline.ClaimsReadOn,
		Lookup:            outerLC.Func(),
		LookupUncached:    false,
		LookupScoped:      true,
		CorrectionsLoaded: true,
		ReadCache:         outerRC,
	}

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, callErr := StandingEntriesWithContext(ctx, reopened.S, nil, nil, Params{
			AsOfDay:           asOf,
			ResidentBytes:     4096,
			StandingProfile:   StandingProfileApplicability,
			UnifiedLine:       true,
			ClaimsSource:      outerSrc,
			WireApplicability: true,
			WireSource:        outerSrc,
		})
		releaseOuterLC()
		outerRC.Clear()
		errCh <- callErr
	}()

	select {
	case <-buildStarted:
	case <-time.After(3 * time.Second):
		close(releaseBuild)
		t.Fatal("standing build did not start")
	}

	cancelAt := time.Now()
	cancel()

	select {
	case callErr := <-errCh:
		if !errors.Is(callErr, context.Canceled) {
			close(releaseBuild)
			t.Fatalf("after cancel got err=%v, want context.Canceled", callErr)
		}
		if elapsed := time.Since(cancelAt); elapsed > 500*time.Millisecond {
			close(releaseBuild)
			t.Fatalf("cancel took %v, want prompt exit", elapsed)
		}
	case <-time.After(2 * time.Second):
		close(releaseBuild)
		t.Fatal("StandingEntriesWithContext did not exit promptly on cancel")
	}

	// Background build must still hold its own independent cold-FD lease (refcount == 1).
	if refs := store.ScopedEntryLookupLeaseRefs(reopened.S); refs != 1 {
		close(releaseBuild)
		t.Fatalf("expected background standing build to hold 1 lease while running, got %d", refs)
	}

	close(releaseBuild)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		rLen, fLen := outerRC.Len()
		mLen, _ := outerRC.MemberStats()
		if store.ScopedEntryLookupLeaseRefs(reopened.S) == 0 && rLen == 0 && fLen == 0 && mLen == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if refs := store.ScopedEntryLookupLeaseRefs(reopened.S); refs != 0 {
		t.Fatalf("ScopedEntryLookupLeaseRefs after completion = %d, want 0", refs)
	}
	if rLen, fLen := outerRC.Len(); rLen != 0 || fLen != 0 {
		t.Fatalf("outer ClaimsReadCache not cleared after background release: readings=%d folds=%d", rLen, fLen)
	}
	if mLen, _ := outerRC.MemberStats(); mLen != 0 {
		t.Fatalf("outer ClaimsReadCache member cache not cleared after background release: members=%d", mLen)
	}
}

// TestStandingCache_InvalidationDuringBuildOrBeforeInstallNeverServesOldData
// injects mark_wrong, delete, and snapshot_switch both during computation and
// immediately before cache install, verifying that subsequent reads never see
// withdrawn/old entries.
func TestStandingCache_InvalidationDuringBuildOrBeforeInstallNeverServesOldData(t *testing.T) {
	moments := []string{"in_build", "before_install"}
	mutations := []string{"mark_wrong", "delete", "snapshot_switch"}

	for _, moment := range moments {
		for _, mut := range mutations {
			t.Run(moment+"/"+mut, func(t *testing.T) {
				ClearPagePoolCache()
				t.Cleanup(ClearPagePoolCache)

				st1 := makeStandingTestState(4, "old-token")
				targetID := "i-00"

				paused := make(chan struct{})
				resume := make(chan struct{})
				var once sync.Once
				pauseFn := func() {
					once.Do(func() {
						close(paused)
						<-resume
					})
				}
				var restore func()
				if moment == "in_build" {
					restore = SetStandingBuildHooksForTest(pauseFn, nil)
				} else {
					restore = SetStandingBuildHooksForTest(nil, pauseFn)
				}
				defer restore()

				r1Done := make(chan []Entry, 1)
				go func() {
					got, _ := StandingEntriesWithContext(context.Background(), st1, nil, nil, Params{
						AsOfDay:         "2026-12-25",
						ResidentBytes:   4096,
						StandingProfile: StandingProfileLegacy,
					})
					r1Done <- got
				}()

				select {
				case <-paused:
				case <-time.After(3 * time.Second):
					close(resume)
					t.Fatalf("R1 did not reach %s hook", moment)
				}

				// Construct post-mutation state and invalidate cache while R1 is paused.
				st2 := makeStandingTestState(4, "old-token")
				switch mut {
				case "mark_wrong":
					st2.Entries[targetID].Verdicts = []entry.Verdict{{Mark: "wrong", At: "2026-12-25", By: "user"}}
				case "delete":
					st2.Entries[targetID].Deleted = true
				case "snapshot_switch":
					st2 = makeStandingTestState(4, "new-token")
				}
				ClearPagePoolCache()

				// Release R1 and wait for its stale build to finish (must NOT install into standingCache).
				close(resume)
				r1Entries := <-r1Done
				restore()

				r1HadTarget := false
				for _, e := range r1Entries {
					if e.ID == targetID {
						r1HadTarget = true
						break
					}
				}
				if !r1HadTarget {
					t.Fatalf("R1 did not include target %s in standing set (got %d entries); test would be vacuous", targetID, len(r1Entries))
				}

				// Also verify that even if R2 uses the same pointer pattern (after ClearPagePoolCache)
				// or the new snapshot st2, a new read started after withdrawal never sees old content.
				entries, err := StandingEntriesWithContext(context.Background(), st2, nil, nil, Params{
					AsOfDay:         "2026-12-25",
					ResidentBytes:   4096,
					StandingProfile: StandingProfileLegacy,
				})
				if err != nil {
					t.Fatalf("post-%s read: %v", mut, err)
				}
				for _, e := range entries {
					if (mut == "mark_wrong" || mut == "delete") && e.ID == targetID {
						t.Fatalf("post-%s read returned withdrawn entry %s", mut, targetID)
					}
					if mut == "snapshot_switch" && strings.Contains(e.Text, "old-token") {
						t.Fatalf("post-snapshot_switch read returned old-token entry: %q", e.Text)
					}
				}
				if len(entries) == 0 {
					t.Fatal("expected remaining active standing entries")
				}
			})
		}
	}
}

// TestStandingCache_InvalidationSkipsInstall verifies that when
// ClearPagePoolCache runs while R1 is paused in standingSF, R1 does not install
// its pre-invalidation result into standingCache after resuming.
func TestStandingCache_InvalidationSkipsInstall(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	st := makeStandingTestState(4, "skip-install")
	paused := make(chan struct{})
	resume := make(chan struct{})
	var once sync.Once
	restore := SetStandingBuildHooksForTest(func() {
		once.Do(func() {
			close(paused)
			<-resume
		})
	}, nil)
	defer restore()

	r1Done := make(chan error, 1)
	go func() {
		_, err := StandingEntriesWithContext(context.Background(), st, nil, nil, Params{
			AsOfDay:         "2026-12-25",
			ResidentBytes:   4096,
			StandingProfile: StandingProfileLegacy,
		})
		r1Done <- err
	}()

	select {
	case <-paused:
	case <-time.After(3 * time.Second):
		close(resume)
		t.Fatal("R1 did not pause inside standing build")
	}

	ClearPagePoolCache()
	close(resume)
	if err := <-r1Done; err != nil {
		t.Fatalf("R1 failed: %v", err)
	}

	standingCache.mu.RLock()
	gotSt := standingCache.st
	gotSlots := len(standingCache.slots)
	standingCache.mu.RUnlock()
	if gotSt != nil || gotSlots != 0 {
		t.Fatalf("expected standingCache to stay empty after invalidation during R1 build, got st_non_nil=%t slots=%d", gotSt != nil, gotSlots)
	}
	if _, standingRetained, _ := CacheRetained(); standingRetained {
		t.Fatal("CacheRetained reported standingState=true after invalidation during R1 build")
	}
}

// TestStandingCache_InvalidationPreventsCoalescingOnSameSnapshot verifies that
// after ClearPagePoolCache runs while R1 is still paused, a concurrent R2 with
// the exact same *store.State pointer and Params starts its own build instead
// of coalescing onto R1's stale in-flight singleflight call.
func TestStandingCache_InvalidationPreventsCoalescingOnSameSnapshot(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	st := makeStandingTestState(4, "no-coalesce")
	params := Params{
		AsOfDay:         "2026-12-25",
		ResidentBytes:   4096,
		StandingProfile: StandingProfileLegacy,
	}

	r1Paused := make(chan struct{})
	r1Release := make(chan struct{})
	var blockedFirst atomic.Bool
	restore := SetStandingBuildHooksForTest(func() {
		// Use atomic CAS rather than sync.Once so R2 never blocks on R1's hook.
		if blockedFirst.CompareAndSwap(false, true) {
			close(r1Paused)
			<-r1Release
		}
	}, nil)
	defer restore()

	r1Done := make(chan error, 1)
	go func() {
		_, err := StandingEntriesWithContext(context.Background(), st, nil, nil, params)
		r1Done <- err
	}()

	select {
	case <-r1Paused:
	case <-time.After(3 * time.Second):
		close(r1Release)
		t.Fatal("R1 did not pause inside standing build")
	}

	buildsBeforeR2 := standingBuilds.Load()
	ClearPagePoolCache()

	// R1 is still blocked; R2 uses the exact same st pointer and params and must
	// start a separate build without waiting for R1.
	r2Done := make(chan error, 1)
	go func() {
		_, err := StandingEntriesWithContext(context.Background(), st, nil, nil, params)
		r2Done <- err
	}()

	select {
	case err := <-r2Done:
		if err != nil {
			close(r1Release)
			<-r1Done
			t.Fatalf("R2 failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		close(r1Release)
		<-r1Done
		t.Fatal("R2 coalesced onto paused pre-invalidation R1 instead of starting its own build")
	}

	if got := standingBuilds.Load() - buildsBeforeR2; got != 1 {
		close(r1Release)
		<-r1Done
		t.Fatalf("expected R2 to perform 1 independent build while R1 remained paused, got delta=%d", got)
	}

	close(r1Release)
	if err := <-r1Done; err != nil {
		t.Fatalf("R1 failed: %v", err)
	}
	if got := standingBuilds.Load() - buildsBeforeR2; got != 2 {
		t.Fatalf("expected R1+R2 to execute 2 separate builds total, got delta=%d", got)
	}
}

// TestCacheDiagLogs_ColdSlowBuildAndSlowWaitContentFree verifies that cold
// builds, slow builds, and slow waits emit diagnostic logs containing only
// categories, numbers, and durations without leaking any entry text.
func TestCacheDiagLogs_ColdSlowBuildAndSlowWaitContentFree(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	const secretText = "PRIVATE_SECRET_PHRASE_NEVER_LOG"
	st := makeStandingTestState(4, secretText)

	var logMu sync.Mutex
	var logs []string
	cacheDiag.mu.Lock()
	prevLogf := cacheDiag.logf
	prevWait, prevBuild := cacheDiag.slowWait, cacheDiag.slowBuild
	cacheDiag.logf = func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	}
	cacheDiag.slowWait = 15 * time.Millisecond
	cacheDiag.slowBuild = 10 * time.Millisecond
	cacheDiag.mu.Unlock()
	defer func() {
		cacheDiag.mu.Lock()
		cacheDiag.logf = prevLogf
		cacheDiag.slowWait = prevWait
		cacheDiag.slowBuild = prevBuild
		cacheDiag.mu.Unlock()
	}()

	// Delay standing build slightly so both slow build and slow wait thresholds trigger.
	var once sync.Once
	restore := SetStandingBuildHooksForTest(func() {
		once.Do(func() { time.Sleep(30 * time.Millisecond) })
	}, nil)
	defer restore()

	if _, _, err := HubPageWithContext(context.Background(), st, nil, nil, Params{
		Contribution:  "memory",
		Limit:         50,
		AsOfDay:       "2026-12-25",
		ResidentBytes: 4096,
	}); err != nil {
		t.Fatalf("HubPageWithContext: %v", err)
	}

	logMu.Lock()
	snapshot := append([]string(nil), logs...)
	logMu.Unlock()

	var sawPoolBuild, sawStandingBuild, sawPoolWait, sawStandingWait bool
	for _, line := range snapshot {
		if strings.Contains(line, secretText) {
			t.Fatalf("diagnostic log leaked entry text: %q", line)
		}
		if strings.Contains(line, "memsrc: pool build: cold=true") {
			sawPoolBuild = true
		}
		if strings.Contains(line, "memsrc: standing build: cold=true") {
			sawStandingBuild = true
		}
		if strings.Contains(line, "memsrc: poolViewSF wait:") && strings.Contains(line, "outcome=rebuilt") {
			sawPoolWait = true
		}
		if strings.Contains(line, "memsrc: standingSF wait:") && strings.Contains(line, "outcome=ready") {
			sawStandingWait = true
		}
	}
	if !sawPoolBuild || !sawStandingBuild || !sawPoolWait || !sawStandingWait {
		t.Fatalf("missing expected diag logs (poolBuild=%t standingBuild=%t poolWait=%t standingWait=%t):\n%s",
			sawPoolBuild, sawStandingBuild, sawPoolWait, sawStandingWait, strings.Join(snapshot, "\n"))
	}
}

// TestCacheDiagLogs_NonColdSlowBuildAndFastSilent verifies that non-cold pool
// and standing builds emit logs when exceeding the slow-build threshold and
// stay silent when fast.
func TestCacheDiagLogs_NonColdSlowBuildAndFastSilent(t *testing.T) {
	// Default thresholds remain 2s wait / 500ms build.
	if w, b := diagThresholds(); w != 2*time.Second || b != 500*time.Millisecond {
		t.Fatalf("default diagThresholds() = (%v, %v), want (2s, 500ms)", w, b)
	}

	withDiagSink := func(t *testing.T, slowWait, slowBuild time.Duration) (reset func(), snapshot func() []string) {
		t.Helper()
		var mu sync.Mutex
		var lines []string
		cacheDiag.mu.Lock()
		prevLogf := cacheDiag.logf
		prevWait, prevBuild := cacheDiag.slowWait, cacheDiag.slowBuild
		cacheDiag.logf = func(format string, args ...any) {
			mu.Lock()
			lines = append(lines, fmt.Sprintf(format, args...))
			mu.Unlock()
		}
		cacheDiag.slowWait = slowWait
		cacheDiag.slowBuild = slowBuild
		cacheDiag.mu.Unlock()
		t.Cleanup(func() {
			cacheDiag.mu.Lock()
			cacheDiag.logf = prevLogf
			cacheDiag.slowWait = prevWait
			cacheDiag.slowBuild = prevBuild
			cacheDiag.mu.Unlock()
		})
		return func() {
				mu.Lock()
				lines = nil
				mu.Unlock()
			}, func() []string {
				mu.Lock()
				defer mu.Unlock()
				return append([]string(nil), lines...)
			}
	}

	t.Run("non_cold_slow_pool_build", func(t *testing.T) {
		ClearPagePoolCache()
		t.Cleanup(ClearPagePoolCache)

		st := makeStandingTestState(4, "non-cold-pool")
		clearLogs, getLogs := withDiagSink(t, 10*time.Second, 15*time.Millisecond)

		// Warm poolBase with 4K so the subsequent 16K view build reuses existingBase (coldBuild == false).
		if _, _, err := HubPageWithContext(context.Background(), st, nil, nil, Params{
			Contribution:  "memory",
			Limit:         50,
			AsOfDay:       "2026-12-25",
			ResidentBytes: 4096,
		}); err != nil {
			t.Fatalf("warm 4K HubPageWithContext: %v", err)
		}
		clearLogs()

		// Delay inside standingSet's onBuild hook so pagePoolViewCtx's elapsed time
		// exceeds slowBuild while coldBuild == false.
		var once sync.Once
		restore := SetStandingBuildHooksForTest(func() {
			once.Do(func() { time.Sleep(30 * time.Millisecond) })
		}, nil)
		defer restore()

		if _, _, err := HubPageWithContext(context.Background(), st, nil, nil, Params{
			Contribution:  "memory",
			Limit:         50,
			AsOfDay:       "2026-12-25",
			ResidentBytes: 16384,
		}); err != nil {
			t.Fatalf("non-cold 16K HubPageWithContext: %v", err)
		}

		got := getLogs()
		found := false
		for _, line := range got {
			if strings.Contains(line, "memsrc: pool build: cold=false") {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected non-cold slow pool build log (cold=false), got:\n%s", strings.Join(got, "\n"))
		}
	})

	t.Run("non_cold_slow_standing_build", func(t *testing.T) {
		ClearPagePoolCache()
		t.Cleanup(ClearPagePoolCache)

		st := makeStandingTestState(4, "non-cold-standing")
		clearLogs, getLogs := withDiagSink(t, 10*time.Second, 1*time.Nanosecond)

		// Warm 4K standing slot so the subsequent 16K standing build has coldBuild == false.
		if _, err := StandingEntriesWithContext(context.Background(), st, nil, nil, Params{
			AsOfDay:         "2026-12-25",
			ResidentBytes:   4096,
			StandingProfile: StandingProfileLegacy,
		}); err != nil {
			t.Fatalf("warm 4K StandingEntriesWithContext: %v", err)
		}
		clearLogs()

		if _, err := StandingEntriesWithContext(context.Background(), st, nil, nil, Params{
			AsOfDay:         "2026-12-25",
			ResidentBytes:   16384,
			StandingProfile: StandingProfileLegacy,
		}); err != nil {
			t.Fatalf("non-cold 16K StandingEntriesWithContext: %v", err)
		}

		got := getLogs()
		found := false
		for _, line := range got {
			if strings.Contains(line, "memsrc: standing build: cold=false") {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected non-cold slow standing build log (cold=false), got:\n%s", strings.Join(got, "\n"))
		}
	})

	t.Run("non_cold_fast_builds_silent", func(t *testing.T) {
		ClearPagePoolCache()
		t.Cleanup(ClearPagePoolCache)

		st := makeStandingTestState(4, "non-cold-fast")
		clearLogs, getLogs := withDiagSink(t, 10*time.Second, 10*time.Second)

		// Warm both poolBase and standingCache with 4K.
		if _, _, err := HubPageWithContext(context.Background(), st, nil, nil, Params{
			Contribution:  "memory",
			Limit:         50,
			AsOfDay:       "2026-12-25",
			ResidentBytes: 4096,
		}); err != nil {
			t.Fatalf("warm 4K HubPageWithContext: %v", err)
		}
		clearLogs()

		// Non-cold 16K build finishes well below 10s slowBuild/slowWait -> must emit zero logs.
		if _, _, err := HubPageWithContext(context.Background(), st, nil, nil, Params{
			Contribution:  "memory",
			Limit:         50,
			AsOfDay:       "2026-12-25",
			ResidentBytes: 16384,
		}); err != nil {
			t.Fatalf("fast non-cold 16K HubPageWithContext: %v", err)
		}

		if got := getLogs(); len(got) != 0 {
			t.Fatalf("expected zero logs for fast non-cold builds, got:\n%s", strings.Join(got, "\n"))
		}
	})
}
