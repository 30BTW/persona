package settings_test

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/db"
	"pgregory.net/rapid"
)

type countingStore struct {
	*platformtest.MemStore
	reads   atomic.Int64
	entered chan struct{}
	once    sync.Once
	gate    chan struct{}
}

func (s *countingStore) Setting(ctx context.Context, key string, dst any) (bool, error) {
	if key == settings.ProfileKey {
		s.reads.Add(1)
		if s.entered != nil {
			s.once.Do(func() { close(s.entered) })
		}
		if s.gate != nil {
			select {
			case <-s.gate:
			case <-ctx.Done():
				return false, ctx.Err()
			}
		}
	}
	return s.MemStore.Setting(ctx, key, dst)
}

func TestProfileCacheCoalescesConcurrentLoads(t *testing.T) {
	mem := new(platformtest.MemStore)
	if err := mem.PutSetting(t.Context(), settings.ProfileKey, "shared"); err != nil {
		t.Fatal(err)
	}
	st := &countingStore{MemStore: mem, entered: make(chan struct{}), gate: make(chan struct{})}
	cache := new(settings.ProfileCache[string])
	identity := func(v string, _ *int) string { return v }

	const n = 16
	var wg sync.WaitGroup
	results := make([]string, n)
	launch := func(idx int) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, ok := cache.Load(t.Context(), func() platform.Store { return st }, identity, t.Logf)
			if !ok || got == nil {
				t.Errorf("caller %d got no profile", idx)
				return
			}
			results[idx] = *got
		}()
	}
	launch(0)
	<-st.entered
	for i := 1; i < n; i++ {
		launch(i)
	}
	close(st.gate)
	wg.Wait()
	for i, got := range results {
		if got != "shared" {
			t.Fatalf("caller %d got %q, want shared", i, got)
		}
	}
	if got := st.reads.Load(); got != 1 {
		t.Fatalf("concurrent loads issued %d store reads, want 1", got)
	}
}

// roleStore blocks the first background read and returns the value that read started
// with; later reads (including the conflict retry) observe the value stored now, so a
// stale result cannot be republished while newer reads see the current row.
type roleStore struct {
	*platformtest.MemStore
	mu        sync.Mutex
	roles     []db.PoolRole
	bgCalls   atomic.Int32
	bgEntered chan struct{}
	bgGate    chan struct{}
	bgOld     string
	raw       string
}

func (s *roleStore) Setting(ctx context.Context, key string, dst any) (bool, error) {
	if key == settings.ProfileKey {
		role := db.PoolRoleFromContext(ctx)
		s.mu.Lock()
		s.roles = append(s.roles, role)
		s.mu.Unlock()
		if role == db.PoolBackground && s.bgCalls.Add(1) == 1 {
			select {
			case <-s.bgEntered:
			default:
				close(s.bgEntered)
			}
			select {
			case <-s.bgGate:
			case <-ctx.Done():
				return false, ctx.Err()
			}
			s.mu.Lock()
			old := s.bgOld
			s.mu.Unlock()
			if old != "" {
				return true, json.Unmarshal([]byte(old), dst)
			}
		}
		s.mu.Lock()
		raw := s.raw
		s.mu.Unlock()
		if raw != "" {
			return true, json.Unmarshal([]byte(raw), dst)
		}
	}
	return s.MemStore.Setting(ctx, key, dst)
}

func (s *roleStore) roleCounts() map[db.PoolRole]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[db.PoolRole]int{}
	for _, r := range s.roles {
		out[r]++
	}
	return out
}

func expiredProfileCache(v string) *settings.ProfileCache[string] {
	cache := new(settings.ProfileCache[string])
	old := v
	cache.Replace(&old, time.Now().Add(-10*time.Second)) // past profileFresh
	return cache
}

// timedProfileStore answers reads after a virtual-time delay, per pool role.
// Its clock is the synctest bubble's clock, so slow background reads are deterministic.
type timedProfileStore struct {
	*platformtest.MemStore
	bgCalls atomic.Int32
	delay   map[db.PoolRole]time.Duration
	value   map[db.PoolRole]string
}

func (s *timedProfileStore) Setting(ctx context.Context, key string, dst any) (bool, error) {
	if key == settings.ProfileKey {
		role := db.PoolRoleFromContext(ctx)
		if role == db.PoolPrimary {
			role = db.PoolForeground
		}
		if role == db.PoolBackground {
			s.bgCalls.Add(1)
		}
		if d := s.delay[role]; d > 0 {
			select {
			case <-time.After(d):
			case <-ctx.Done():
				return false, ctx.Err()
			}
		}
		if v := s.value[role]; v != "" {
			return true, json.Unmarshal([]byte(v), dst)
		}
	}
	return s.MemStore.Setting(ctx, key, dst)
}

func TestProfileCachePoolIsolation(t *testing.T) {
	identity := func(v string, _ *int) string { return v }
	loadWith := func(cache *settings.ProfileCache[string], st platform.Store, ctx context.Context) (*string, bool) {
		return cache.Load(ctx, func() platform.Store { return st }, identity, t.Logf)
	}

	t.Run("foreground_reads_independently_of_background", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			st := &roleStore{
				MemStore:  new(platformtest.MemStore),
				bgEntered: make(chan struct{}),
				bgGate:    make(chan struct{}),
				bgOld:     `"v1"`,
				raw:       `"v1"`,
			}
			cache := expiredProfileCache("v1")
			load := func(ctx context.Context) (*string, bool) {
				return cache.Load(ctx, func() platform.Store { return st }, identity, t.Logf)
			}

			bgDone := make(chan struct{})
			var bgVal *string
			var bgOK bool
			go func() {
				bgVal, bgOK = load(db.Background(t.Context()))
				close(bgDone)
			}()
			<-st.bgEntered

			// Same role keeps coalescing onto the one in-flight background read.
			sameRoleDone := make(chan struct{})
			go func() {
				_, _ = load(db.Background(t.Context()))
				close(sameRoleDone)
			}()
			synctest.Wait()
			if counts := st.roleCounts(); counts[db.PoolBackground] != 1 {
				t.Fatalf("same-role reads issued %d queries, want coalesced 1", counts[db.PoolBackground])
			}

			// Foreground must complete on its own pool while the background read is blocked.
			fgDone := make(chan struct{})
			var fgVal *string
			var fgOK bool
			go func() {
				fgVal, fgOK = load(db.WithRole(t.Context(), db.PoolForeground))
				close(fgDone)
			}()
			synctest.Wait()
			select {
			case <-fgDone:
			default:
				close(st.bgGate)
				<-bgDone
				<-sameRoleDone
				t.Fatal("foreground read waited behind the blocked background read")
			}
			if !fgOK || fgVal == nil || *fgVal != "v1" {
				t.Fatalf("foreground read = (%v, %v), want v1", fgVal, fgOK)
			}
			if counts := st.roleCounts(); counts[db.PoolBackground] != 1 || counts[db.PoolForeground] != 1 {
				t.Fatalf("read roles = %v, want one background and one foreground query", counts)
			}

			close(st.bgGate)
			<-bgDone
			<-sameRoleDone
			if !bgOK || bgVal == nil || *bgVal != "v1" {
				t.Fatalf("background read = (%v, %v), want v1", bgVal, bgOK)
			}
		})
	})

	t.Run("stale_background_read_does_not_overwrite_newer_foreground", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			st := &roleStore{
				MemStore:  new(platformtest.MemStore),
				bgEntered: make(chan struct{}),
				bgGate:    make(chan struct{}),
				bgOld:     `"v1"`,
				raw:       `"v2"`,
			}
			cache := expiredProfileCache("v1")
			load := func(ctx context.Context) (*string, bool) {
				return cache.Load(ctx, func() platform.Store { return st }, identity, t.Logf)
			}

			bgDone := make(chan struct{})
			go func() { _, _ = load(db.Background(t.Context())); close(bgDone) }()
			<-st.bgEntered

			// Foreground publishes the newer value while the background read still holds the old one.
			fgDone := make(chan struct{})
			var fgVal *string
			var fgOK bool
			go func() {
				fgVal, fgOK = load(db.WithRole(t.Context(), db.PoolForeground))
				close(fgDone)
			}()
			synctest.Wait()
			select {
			case <-fgDone:
			default:
				close(st.bgGate)
				<-bgDone
				t.Fatal("foreground read waited behind the blocked background read")
			}
			if !fgOK || fgVal == nil || *fgVal != "v2" {
				t.Fatalf("foreground read = (%v, %v), want v2", fgVal, fgOK)
			}

			close(st.bgGate)
			<-bgDone
			if got, _, _ := cache.Snapshot(); got == nil || *got != "v2" {
				t.Fatalf("cache after stale background read = %v, want v2", got)
			}
		})
	})

	t.Run("invalidated_generation_rejects_the_inflight_read", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			st := &roleStore{
				MemStore:  new(platformtest.MemStore),
				bgEntered: make(chan struct{}),
				bgGate:    make(chan struct{}),
				bgOld:     `"v1"`,
				raw:       `"v2"`,
			}
			cache := expiredProfileCache("v1")
			load := func(ctx context.Context) (*string, bool) {
				return cache.Load(ctx, func() platform.Store { return st }, identity, t.Logf)
			}

			bgDone := make(chan struct{})
			go func() { _, _ = load(db.Background(t.Context())); close(bgDone) }()
			<-st.bgEntered

			// A write conflict invalidates the generation while the read is in flight.
			cache.Invalidate(nil)
			fgDone := make(chan struct{})
			var fgVal *string
			var fgOK bool
			go func() {
				fgVal, fgOK = load(db.WithRole(t.Context(), db.PoolForeground))
				close(fgDone)
			}()
			synctest.Wait()
			select {
			case <-fgDone:
			default:
				close(st.bgGate)
				<-bgDone
				t.Fatal("foreground read waited behind the blocked background read")
			}
			if !fgOK || fgVal == nil || *fgVal != "v2" {
				t.Fatalf("foreground read = (%v, %v), want v2 after invalidation", fgVal, fgOK)
			}

			close(st.bgGate)
			<-bgDone
			if got, _, _ := cache.Snapshot(); got == nil || *got != "v2" {
				t.Fatalf("cache after invalidated background read = %q, want v2", *got)
			}
		})
	})

	t.Run("stale_slow_background_read_accepts_newer_foreground_value", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			st := &timedProfileStore{
				MemStore: new(platformtest.MemStore),
				delay:    map[db.PoolRole]time.Duration{db.PoolBackground: 6 * time.Second},
				value: map[db.PoolRole]string{
					db.PoolBackground: `"bg"`,
					db.PoolForeground: `"fg"`,
				},
			}
			cache := expiredProfileCache("old")
			bgCtx, cancelBg := context.WithCancel(db.Background(t.Context()))
			t.Cleanup(cancelBg)

			bgDone := make(chan struct{})
			bgFinishedAt := make(chan time.Duration, 1)
			go func() {
				start := time.Now()
				got, ok := loadWith(cache, st, bgCtx)
				bgFinishedAt <- time.Since(start)
				if !ok || got == nil || *got != "fg" {
					t.Errorf("background read = %v ok=%v, want foreground value fg", got, ok)
				}
				close(bgDone)
			}()
			// The foreground read publishes at t=2, newer than the background read
			// that finishes at t=6.
			publishForeground := func() {
				done := make(chan struct{})
				go func() { _, _ = loadWith(cache, st, db.WithRole(t.Context(), db.PoolForeground)); close(done) }()
				<-done
			}
			time.Sleep(2 * time.Second) // sleep-ok: virtual time in a synctest bubble
			publishForeground()

			// Wait deterministically for the background read; its 6s timer and the
			// test clock wake in the same synctest instant, so do not race them with a select.
			select {
			case elapsed := <-bgFinishedAt:
				if elapsed < 6*time.Second || elapsed >= 7*time.Second {
					t.Fatalf("background read elapsed = %v, want ~6s", elapsed)
				}
			case <-time.After(10 * time.Second): // sleep-ok: virtual time in a synctest bubble
				cancelBg()
				<-bgDone
				t.Fatal("background read did not finish despite a newer published value")
			}
			<-bgDone
			if got := st.bgCalls.Load(); got != 1 {
				t.Fatalf("background queries = %d, want 1 (no conflict retry loop)", got)
			}
			if got, _, _ := cache.Snapshot(); got == nil || *got != "fg" {
				t.Fatalf("cache = %v, want fg", got)
			}
		})
	})

	t.Run("foreground_started_first_still_wins_and_background_rereads", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			st := &timedProfileStore{
				MemStore: new(platformtest.MemStore),
				delay: map[db.PoolRole]time.Duration{
					db.PoolForeground: 2 * time.Second,
					db.PoolBackground: 2 * time.Second,
				},
				value: map[db.PoolRole]string{
					db.PoolForeground: `"fg"`,
					db.PoolBackground: `"bg"`,
				},
			}
			cache := expiredProfileCache("old")

			fgDone := make(chan struct{})
			var fgVal *string
			go func() {
				fgVal, _ = loadWith(cache, st, db.WithRole(t.Context(), db.PoolForeground))
				close(fgDone)
			}()
			// Foreground starts at t=0, background joins the same cache at t=1.
			time.Sleep(time.Second) // sleep-ok: virtual time in a synctest bubble
			bgDone := make(chan struct{})
			var bgVal *string
			go func() {
				bgVal, _ = loadWith(cache, st, db.Background(t.Context()))
				close(bgDone)
			}()
			time.Sleep(time.Second) // sleep-ok: virtual time in a synctest bubble; t=2 foreground publishes fg

			<-fgDone
			if fgVal == nil || *fgVal != "fg" {
				t.Fatalf("foreground = %v, want fg", fgVal)
			}
			<-bgDone // t=3: background read finishes; winner started earlier, so it rereads once.
			if bgVal == nil || *bgVal != "bg" {
				t.Fatalf("background = %v, want its own value after the reread", bgVal)
			}
			if got := st.bgCalls.Load(); got != 2 {
				t.Fatalf("background queries = %d, want 2 (initial + conflict reread)", got)
			}
		})
	})

	t.Run("expiry_during_background_read_forces_reread", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			st := &timedProfileStore{
				MemStore: new(platformtest.MemStore),
				delay:    map[db.PoolRole]time.Duration{db.PoolBackground: 3 * time.Second},
				value:    map[db.PoolRole]string{db.PoolBackground: `"bg"`},
			}
			cache := expiredProfileCache("old")

			bgDone := make(chan struct{})
			go func() {
				got, ok := loadWith(cache, st, db.Background(t.Context()))
				if !ok || got == nil || *got != "bg" {
					t.Errorf("background = %v ok=%v, want bg after expiry reread", got, ok)
				}
				close(bgDone)
			}()
			time.Sleep(time.Second) // sleep-ok: virtual time in a synctest bubble
			cache.Expire()
			<-bgDone
			if got := st.bgCalls.Load(); got != 2 {
				t.Fatalf("background queries = %d, want 2 after Expire", got)
			}
		})
	})
}

func TestReviewReloadReadsPastAFreshProfile(t *testing.T) {
	cache := new(settings.ProfileCache[string])
	old := "before"
	cache.Replace(&old, time.Now())
	mem := new(platformtest.MemStore)
	if err := mem.PutSetting(t.Context(), settings.ProfileKey, "after"); err != nil {
		t.Fatal(err)
	}
	identity := func(v string, _ *int) string { return v }
	got, ok := cache.Reload(t.Context(), func() platform.Store { return mem }, identity, t.Logf)
	if !ok || got == nil || *got != "after" {
		t.Fatal("review used an earlier profile")
	}
	retained, ok := cache.Reload(t.Context(), func() platform.Store { return nil }, identity, t.Logf)
	if !ok || retained != got {
		t.Fatal("storeless reload lost the authoritative profile")
	}
}

func TestProfileSourceRefreshKeepsThePairAndSeesPhoneEdits(t *testing.T) {
	st := &platformtest.MemStore{}
	const paris = "Europe/Paris"
	st.SetRaw(settings.ProfileKey, []byte(`"Europe/Paris"`))
	cache := new(settings.ProfileCache[string])
	_, _, _, publish := cache.PairedRead(false)
	first := paris
	if _, ok := publish(&first); !ok {
		t.Fatal("could not seed the joint read")
	}
	read := func() settings.SourceChanges {
		return cache.RefreshSources(t.Context(), settings.DomainInputs{}, settings.DomainInputs{},
			func() platform.Store { return st }, func(zone string, _ *int) string { return zone }, t.Logf,
			func(zone string) settings.SavedDefaults { return settings.SavedDefaults{}.WithMain("", "", zone) })
	}
	if c := read(); c.View() || c.Profile() || c.Context() {
		t.Fatal("unchanged row invalidated a consumer")
	}
	if pair, fresh, _, _ := cache.PairedRead(false); pair != &first || !fresh {
		t.Fatal("a source check broke the joint read")
	}
	st.SetRaw(settings.ProfileKey, []byte(`"Asia/Tokyo"`))
	if c := read(); !c.Profile() || !c.Context() || !c.View() || c.Inventory() || c.Language() || c.Extensions() || len(c.Launchers()) != 0 {
		t.Fatalf("phone edit reached the wrong consumers: %+v", c)
	}
	st.FailSettings(context.DeadlineExceeded)
	if c := read(); c.View() || c.Profile() || c.Context() {
		t.Fatal("a read failure looked like an empty saved zone")
	}
}

func TestSnapshotProfileResolution(t *testing.T) {
	st := &countingStore{MemStore: new(platformtest.MemStore)}
	var b settings.ProfileCache[string]
	identity := func(v string, _ *int) string { return v }
	preload := func() settings.ProfileSnapshotLoad[string] {
		return b.Preload(t.Context(), func() platform.Store { return st }, identity, t.Logf)
	}
	check := func(pre settings.ProfileSnapshotLoad[string], want string, ok bool) {
		t.Helper()
		before := st.reads.Load()
		saved, valid, last, has := b.ResolveForSnapshot(pre)
		if valid != ok || (saved != nil) != ok || ok && saved != last ||
			has != (want != "") || (last != nil) != has || has && *last != want || st.reads.Load() != before {
			t.Fatalf("want %q valid=%v, got saved=%v valid=%v last=%v has=%v reads=%d", want, ok, saved, valid, last, has, st.reads.Load()-before)
		}
	}
	st.FailSettings(context.DeadlineExceeded)
	cold := preload()
	check(cold, "", false)
	st.FailSettings(nil)
	st.SetRaw(settings.ProfileKey, []byte(`"first"`))
	pre := preload()
	// A failed cold preload must honor a newer confirmed read in the same generation.
	check(cold, "first", true)
	b.Expire() // Waiting for the build lock outlived the read's lease.
	check(pre, "first", true)
	check(cold, "first", true)
	st.SetRaw(settings.ProfileKey, []byte(`"first-refreshed"`))
	preload() // Same generation, fresher read landed after expiry: older pre must not roll it back.
	check(pre, "first-refreshed", true)
	st.FailSettings(context.DeadlineExceeded)
	b.Expire()
	failed := preload()
	// Expiry alone without a newer confirmed read keeps a failed preload partial.
	b.Expire()
	check(failed, "first-refreshed", false)
	// A newer concurrent paired read in the same generation confirms the cache even if expired before resolve.
	_, _, _, publishPaired := b.PairedRead(true)
	if p, ok := publishPaired(new("first-paired")); !ok || p == nil || *p != "first-paired" {
		t.Fatalf("PairedRead publish failed: p=%v ok=%v", p, ok)
	}
	b.Expire()
	check(failed, "first-paired", true)
	b.Replace(new("second"), time.Now())
	check(pre, "second", true)
	check(failed, "second", true)
	b.InstallGroup(new("third"), nil, nil, nil, identity)
	check(pre, "third", true)
	b.Invalidate(nil)
	check(pre, "third", false)
	st.FailSettings(nil)
	st.SetRaw(settings.ProfileKey, []byte(`"fourth"`))
	preload()
	b.Expire() // Expiry after post-invalidation confirmed read does not unconfirm the new generation.
	check(pre, "fourth", true)
	b.Invalidate(new(int64(4)))
	check(pre, "fourth", false)
}

func TestSnapshotProfileInterleavings(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		st := &countingStore{MemStore: new(platformtest.MemStore)}
		var b settings.ProfileCache[int]
		identity := func(v int, _ *int) int { return v }
		type recordedLoad struct {
			load          settings.ProfileSnapshotLoad[int]
			gen           uint64
			confirmedAtOp uint64
			succeeded     bool
		}
		var loads []recordedLoad
		var revision int
		var curGen, curConfirmed, curConfirmedGen uint64
		var hasCached bool
		var cachedVal int
		for step := range rapid.IntRange(1, 80).Draw(t, "steps") {
			op := rapid.SampledFrom([]string{"read", "paired_read", "fail", "replace", "group", "invalidate", "expire", "resolve"}).Draw(t, "op")
			switch op {
			case "read", "fail":
				beforeConfirmed := curConfirmed
				readsBefore := st.reads.Load()
				if op == "fail" {
					b.Expire()
					st.FailSettings(context.DeadlineExceeded)
				}
				load := b.Preload(context.Background(), func() platform.Store { return st }, identity, t.Logf)
				st.FailSettings(nil)
				succeeded := op == "read"
				if succeeded && st.reads.Load() > readsBefore {
					curConfirmed++
					curConfirmedGen = curGen
					hasCached, cachedVal = true, revision
				}
				loads = append(loads, recordedLoad{load: load, gen: curGen, confirmedAtOp: beforeConfirmed, succeeded: succeeded})
			case "paired_read":
				_, _, _, publish := b.PairedRead(true)
				if _, ok := publish(new(revision)); ok {
					curConfirmed++
					curConfirmedGen = curGen
					hasCached, cachedVal = true, revision
				}
			case "replace", "group":
				revision++
				if err := st.PutSetting(context.Background(), settings.ProfileKey, revision); err != nil {
					t.Fatal(err)
				}
				if op == "group" {
					b.InstallGroup(new(revision), nil, nil, nil, identity)
				} else {
					b.Replace(new(revision), time.Now())
				}
				curGen++
				curConfirmed++
				curConfirmedGen = curGen
				hasCached, cachedVal = true, revision
			case "invalidate":
				b.Invalidate(nil)
				curGen++
			case "expire":
				b.Expire()
			case "resolve":
				if len(loads) == 0 {
					continue
				}
				entry := rapid.SampledFrom(loads).Draw(t, "publisher")
				before := st.reads.Load()
				saved, ok, last, has := b.ResolveForSnapshot(entry.load)
				if st.reads.Load() != before || ok != (saved != nil) || has != (last != nil) ||
					ok && saved != last || hasCached && (!has || *last != cachedVal) {
					t.Fatalf("step %d lost confirmed value %d (has=%v last=%v) or read store", step, cachedVal, has, last)
				}
				wantOK := false
				if entry.gen != curGen {
					wantOK = hasCached && curConfirmed > 0 && curConfirmedGen == curGen
				} else if entry.succeeded {
					wantOK = true
				} else {
					wantOK = hasCached && curConfirmed > entry.confirmedAtOp
				}
				if ok != wantOK {
					t.Fatalf("step %d savedOK=%v want=%v (entryGen=%d curGen=%d succeeded=%v entryConf=%d curConf=%d curConfGen=%d hasCached=%v)",
						step, ok, wantOK, entry.gen, curGen, entry.succeeded, entry.confirmedAtOp, curConfirmed, curConfirmedGen, hasCached)
				}
			}
		}
	})
}
