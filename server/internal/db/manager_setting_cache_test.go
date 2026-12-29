package db

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"
)

func TestManagerSettingCacheHitAndCrossWriterRefresh(t *testing.T) {
	var cache managerSettingCache
	var fullFetches atomic.Int32
	var probes atomic.Int32

	var mu sync.Mutex
	curRev := int64(1)
	curXmin := "100"
	curRaw := []byte(`{"k":"v1"}`)
	exists := true

	load := func(_ context.Context, _ string, knownRev int64, knownXmin string) ([]byte, int64, string, bool, error) {
		mu.Lock()
		defer mu.Unlock()
		if !exists {
			return nil, 0, "", false, nil
		}
		if knownRev > 0 && knownRev == curRev && knownXmin == curXmin {
			probes.Add(1)
			return nil, curRev, curXmin, true, nil
		}
		fullFetches.Add(1)
		return append([]byte(nil), curRaw...), curRev, curXmin, true, nil
	}

	// 1. Cold read fetches full value and populates cache.
	raw, rev, found, err := cache.read(t.Context(), "assistant.acceptance", load)
	if err != nil || !found || rev != 1 || string(raw) != `{"k":"v1"}` {
		t.Fatalf("cold read = (%q, %d, %v, %v)", raw, rev, found, err)
	}
	if fullFetches.Load() != 1 || probes.Load() != 0 {
		t.Fatalf("after cold read: full=%d probes=%d", fullFetches.Load(), probes.Load())
	}

	// 2. Unchanged reads hit cache (only lightweight revision probe, zero full fetches).
	for range 3 {
		raw, rev, found, err := cache.read(t.Context(), "assistant.acceptance", load)
		if err != nil || !found || rev != 1 || string(raw) != `{"k":"v1"}` {
			t.Fatalf("cached read = (%q, %d, %v, %v)", raw, rev, found, err)
		}
		raw[0] = 'X' // caller mutation must not corrupt cached bytes
	}
	if fullFetches.Load() != 1 || probes.Load() != 3 || cache.hits.Load() != 3 {
		t.Fatalf("after hits: full=%d probes=%d hits=%d", fullFetches.Load(), probes.Load(), cache.hits.Load())
	}

	// 3. Cross-writer update (without local invalidate) is immediately seen in 1 RTT.
	mu.Lock()
	curRev = 2
	curXmin = "101"
	curRaw = []byte(`{"k":"v2"}`)
	mu.Unlock()

	raw, rev, found, err = cache.read(t.Context(), "assistant.acceptance", load)
	if err != nil || !found || rev != 2 || string(raw) != `{"k":"v2"}` {
		t.Fatalf("cross-writer read = (%q, %d, %v, %v)", raw, rev, found, err)
	}
	if fullFetches.Load() != 2 {
		t.Fatalf("full fetches = %d, want 2", fullFetches.Load())
	}

	// 4. Local invalidation forces a fresh full fetch even if revision stayed at 2.
	cache.invalidate("assistant.acceptance")
	raw, rev, found, err = cache.read(t.Context(), "assistant.acceptance", load)
	if err != nil || !found || rev != 2 || string(raw) != `{"k":"v2"}` {
		t.Fatalf("after invalidate read = (%q, %d, %v, %v)", raw, rev, found, err)
	}
	if fullFetches.Load() != 3 {
		t.Fatalf("full fetches after invalidate = %d, want 3", fullFetches.Load())
	}

	// 5. External delete + re-insert at revision 1 with a new xmin refreshes cleanly.
	mu.Lock()
	exists = false
	mu.Unlock()
	if _, _, found, err := cache.read(t.Context(), "assistant.acceptance", load); err != nil || found {
		t.Fatalf("deleted read = found:%v err:%v", found, err)
	}
	mu.Lock()
	exists = true
	curRev = 1
	curXmin = "205"
	curRaw = []byte(`{"k":"recreated"}`)
	mu.Unlock()
	raw, rev, found, err = cache.read(t.Context(), "assistant.acceptance", load)
	if err != nil || !found || rev != 1 || string(raw) != `{"k":"recreated"}` {
		t.Fatalf("recreated read = (%q, %d, %v, %v)", raw, rev, found, err)
	}
}

func TestManagerSettingCachePoolIsolation(t *testing.T) {
	const key = "assistant.pool-isolation"
	raw := func(v string) []byte { return []byte(`{"k":"` + v + `"}`) }

	// load blocks each role's first cold read on its own gate and records calls by role.
	type blocker struct {
		calls     atomic.Int32
		mu        sync.Mutex
		roles     []PoolRole
		bgEntered chan struct{}
		fgEntered chan struct{}
		bgGate    chan struct{}
		fgGate    chan struct{}
		bgErr     error
		fgErr     error
		fgFailed  atomic.Bool
		fgRev     int64
		fgXmin    string
		bgRev     int64
		bgXmin    string
	}
	newBlocker := func() *blocker {
		return &blocker{
			bgEntered: make(chan struct{}), fgEntered: make(chan struct{}),
			bgGate: make(chan struct{}), fgGate: make(chan struct{}),
			fgRev: 1, fgXmin: "50", bgRev: 1, bgXmin: "50",
		}
	}
	load := func(b *blocker, fgRaw, bgRaw []byte) managerSettingLoadFunc {
		return func(ctx context.Context, _ string, knownRev int64, knownXmin string) ([]byte, int64, string, bool, error) {
			if knownRev > 0 {
				return nil, knownRev, knownXmin, true, nil
			}
			role := PoolRoleFromContext(ctx)
			b.calls.Add(1)
			b.mu.Lock()
			b.roles = append(b.roles, role)
			b.mu.Unlock()
			switch role {
			case PoolBackground:
				closeOnce(b.bgEntered)
				select {
				case <-b.bgGate:
				case <-ctx.Done():
					return nil, 0, "", false, ctx.Err()
				}
				if b.bgErr != nil {
					return nil, 0, "", false, b.bgErr
				}
				return append([]byte(nil), bgRaw...), b.bgRev, b.bgXmin, true, nil
			default: // PoolPrimary is the foreground pool for the manager DB
				closeOnce(b.fgEntered)
				select {
				case <-b.fgGate:
				case <-ctx.Done():
					return nil, 0, "", false, ctx.Err()
				}
				if b.fgErr != nil && !b.fgFailed.Swap(true) {
					return nil, 0, "", false, b.fgErr
				}
				return append([]byte(nil), fgRaw...), b.fgRev, b.fgXmin, true, nil
			}
		}
	}

	t.Run("same_role_coalesces_different_roles_load_separately", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var cache managerSettingCache
			b := newBlocker()
			l := load(b, raw("fg"), raw("bg"))

			bgDone := make(chan struct{})
			go func() { _, _, _, _ = cache.read(Background(t.Context()), key, l); close(bgDone) }()
			<-b.bgEntered
			for range 4 {
				go func() { _, _, _, _ = cache.read(Background(t.Context()), key, l) }()
			}
			synctest.Wait()

			fgDone := make(chan struct{})
			var fgRaw []byte
			var fgOK bool
			go func() {
				var err error
				fgRaw, _, fgOK, err = cache.read(t.Context(), key, l)
				if err != nil {
					t.Errorf("foreground read: %v", err)
				}
				close(fgDone)
			}()
			synctest.Wait()
			select {
			case <-b.fgEntered:
				close(b.fgGate)
				synctest.Wait()
			default:
				close(b.bgGate)
				<-bgDone
				close(b.fgGate)
				synctest.Wait()
				<-fgDone
				t.Fatal("foreground cold read waited behind the blocked background read")
			}
			select {
			case <-fgDone:
			default:
				t.Fatal("foreground read did not finish after its own pool was released")
			}
			if !fgOK || string(fgRaw) != `{"k":"fg"}` {
				t.Fatalf("foreground read = %q ok=%v", fgRaw, fgOK)
			}

			close(b.bgGate)
			<-bgDone
			if got := b.calls.Load(); got != 2 {
				t.Fatalf("cold loads = %d, want one per pool role (background followers coalesced)", got)
			}
		})
	})

	t.Run("late_background_error_keeps_foreground_cache", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var cache managerSettingCache
			b := newBlocker()
			b.bgErr = errors.New("background pool query failed")
			l := load(b, raw("fg"), raw("bg"))

			bgDone := make(chan error, 1)
			go func() {
				_, _, _, err := cache.read(Background(t.Context()), key, l)
				bgDone <- err
			}()
			<-b.bgEntered

			fgDone := make(chan struct{})
			go func() {
				got, _, ok, _ := cache.read(t.Context(), key, l)
				if !ok || string(got) != `{"k":"fg"}` {
					t.Errorf("foreground read = %q ok=%v", got, ok)
				}
				close(fgDone)
			}()
			synctest.Wait()
			select {
			case <-b.fgEntered:
				close(b.fgGate)
				synctest.Wait()
			default:
				close(b.bgGate)
				<-bgDone
				close(b.fgGate)
				synctest.Wait()
				<-fgDone
				t.Fatal("foreground read waited behind the blocked background read")
			}
			select {
			case <-fgDone:
			default:
				t.Fatal("foreground read did not finish after its own pool was released")
			}
			if p := cache.peek(key); !p.ok || string(p.raw) != `{"k":"fg"}` {
				t.Fatalf("foreground cache missing after its read: %+v", p)
			}

			close(b.bgGate)
			if err := <-bgDone; err == nil {
				t.Fatal("background read expected its stored error")
			}
			if p := cache.peek(key); !p.ok || string(p.raw) != `{"k":"fg"}` {
				t.Fatalf("late background error removed the valid foreground cache: %+v", p)
			}
			if cache.totalBytes != len(raw("fg")) {
				t.Fatalf("totalBytes = %d, want %d", cache.totalBytes, len(raw("fg")))
			}
		})
	})

	t.Run("later_role_success_keeps_first_published_value", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var cache managerSettingCache
			b := newBlocker()
			// The foreground read publishes revision 1; the background read, which
			// started first but finishes later, would return a different value/revision.
			b.fgRev, b.fgXmin = 1, "50"
			b.bgRev, b.bgXmin = 2, "51"
			l := load(b, raw("fg-v1"), raw("bg-v2"))

			bgDone := make(chan struct{})
			go func() {
				got, _, ok, _ := cache.read(Background(t.Context()), key, l)
				if !ok || string(got) != `{"k":"bg-v2"}` {
					t.Errorf("background caller = %q ok=%v, want its own result", got, ok)
				}
				close(bgDone)
			}()
			<-b.bgEntered

			fgDone := make(chan struct{})
			go func() {
				got, _, ok, _ := cache.read(t.Context(), key, l)
				if !ok || string(got) != `{"k":"fg-v1"}` {
					t.Errorf("foreground caller = %q ok=%v", got, ok)
				}
				close(fgDone)
			}()
			<-b.fgEntered
			close(b.fgGate)
			<-fgDone

			close(b.bgGate)
			<-bgDone

			// The published value stays the first one; the later result must neither
			// overwrite it nor add its bytes a second time.
			if p := cache.peek(key); !p.ok || string(p.raw) != `{"k":"fg-v1"}` {
				t.Fatalf("cache = %+v, want the foreground value", p)
			}
			if cache.totalBytes != len(raw("fg-v1")) {
				t.Fatalf("totalBytes = %d, want %d", cache.totalBytes, len(raw("fg-v1")))
			}
			if got := b.calls.Load(); got != 2 {
				t.Fatalf("cold loads = %d, want 2", got)
			}
		})
	})

	t.Run("foreground_error_then_background_success_recovers", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var cache managerSettingCache
			b := newBlocker()
			b.fgErr = errors.New("foreground pool query failed")
			l := load(b, raw("fg"), raw("bg"))

			fgDone := make(chan error, 1)
			go func() {
				_, _, _, err := cache.read(t.Context(), key, l)
				fgDone <- err
			}()
			<-b.fgEntered

			// The background read starts while the foreground error is still being
			// finalized, on its own role flight.
			bgDone := make(chan struct{})
			var bgGot []byte
			var bgOK bool
			go func() {
				bgGot, _, bgOK, _ = cache.read(Background(t.Context()), key, l)
				close(bgDone)
			}()
			<-b.bgEntered

			close(b.fgGate)
			if err := <-fgDone; err == nil {
				t.Fatal("foreground read expected its stored error")
			}
			// The failed foreground flight removes the never-published entry once;
			// the background flight must still deliver its own result.
			close(b.bgGate)
			<-bgDone
			if !bgOK || string(bgGot) != `{"k":"bg"}` {
				t.Fatalf("background caller = %q ok=%v, want bg", bgGot, bgOK)
			}

			// The later successful read reloads and caches the value; no invalid entry
			// is left behind.
			got, _, ok, err := cache.read(t.Context(), key, l)
			if err != nil || !ok || string(got) != `{"k":"fg"}` {
				t.Fatalf("read after recovery = %q ok=%v err=%v", got, ok, err)
			}
			if p := cache.peek(key); !p.ok || string(p.raw) != `{"k":"fg"}` {
				t.Fatalf("cache after recovery = %+v", p)
			}
			if cache.totalBytes != len(raw("fg")) {
				t.Fatalf("totalBytes = %d, want %d", cache.totalBytes, len(raw("fg")))
			}
		})
	})

	t.Run("invalidation_during_flight_blocks_republish", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var cache managerSettingCache
			b := newBlocker()
			l := load(b, raw("fg"), raw("bg"))

			bgDone := make(chan struct{})
			go func() { _, _, _, _ = cache.read(Background(t.Context()), key, l); close(bgDone) }()
			<-b.bgEntered

			cache.invalidate(key)
			close(b.bgGate)
			<-bgDone

			if p := cache.peek(key); p.ok {
				t.Fatalf("stale flight republished after invalidation: %+v", p)
			}
		})
	})
}

func closeOnce(ch chan struct{}) {
	select {
	case <-ch:
	default:
		close(ch)
	}
}

func TestManagerSettingCacheSingleflightAndConcurrency(t *testing.T) {
	var cache managerSettingCache
	var calls atomic.Int32
	started := make(chan struct{}, 1)
	release := make(chan struct{})

	load := func(_ context.Context, _ string, knownRev int64, knownXmin string) ([]byte, int64, string, bool, error) {
		if knownRev == 1 && knownXmin == "50" {
			return nil, 1, "50", true, nil
		}
		if calls.Add(1) == 1 {
			started <- struct{}{}
			<-release
		}
		return []byte(`"shared"`), 1, "50", true, nil
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		raw, rev, found, err := cache.read(t.Context(), "hot.key", load)
		if err != nil || !found || rev != 1 || string(raw) != `"shared"` {
			t.Errorf("leader = (%q, %d, %v, %v)", raw, rev, found, err)
		}
	}()
	<-started

	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			raw, rev, found, err := cache.read(t.Context(), "hot.key", load)
			if err != nil || !found || rev != 1 || string(raw) != `"shared"` {
				t.Errorf("follower = (%q, %d, %v, %v)", raw, rev, found, err)
			}
		}()
	}
	close(release)
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("cold singleflight calls = %d, want 1", calls.Load())
	}

	// Concurrent hits and invalidations stay race-free.
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for step := range 25 {
				if (id+step)%7 == 0 {
					cache.invalidate("hot.key")
				}
				_, _, _, err := cache.read(t.Context(), "hot.key", load)
				if err != nil {
					t.Errorf("concurrent read: %v", err)
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestManagerSettingWireInvalidationAndHits(t *testing.T) {
	var mu sync.Mutex
	curRev := int64(1)
	curXmin := "10"
	curVal := `{"step":1}`
	var fullPayloadReturns atomic.Int32
	var nullPayloadHits atomic.Int32

	d := openWriteTestDB(t, false, func(b *pgproto3.Backend) {
		status := byte('I')
		for q := readWriteTestQuery(b); q != ""; q = readWriteTestQuery(b) {
			tag := "SELECT 1"
			switch {
			case q == "begin":
				status = 'T'
				tag = "BEGIN"
			case q == "commit":
				status = 'I'
				tag = "COMMIT"
			case strings.HasPrefix(q, "INSERT INTO settings"):
				mu.Lock()
				curRev++
				curXmin = strconv.FormatInt(10+curRev, 10)
				curVal = `{"step":` + strconv.FormatInt(curRev, 10) + `}`
				mu.Unlock()
				tag = "INSERT 0 1"
			case strings.HasPrefix(q, "SELECT revision, xmin::text"):
				mu.Lock()
				rev := curRev
				xmin := curXmin
				val := curVal
				mu.Unlock()
				// SimpleProtocol inlines knownRev and knownXmin into the CASE condition.
				normQ := strings.Join(strings.Fields(q), " ")
				hit := strings.Contains(normQ, "revision = '"+strconv.FormatInt(rev, 10)+"' AND xmin::text = '"+xmin+"'")
				b.Send(&pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{
					{Name: []byte("revision"), DataTypeOID: 20, DataTypeSize: 8},
					{Name: []byte("xmin"), DataTypeOID: 25, DataTypeSize: -1},
					{Name: []byte("value"), DataTypeOID: 3802, DataTypeSize: -1},
				}})
				if hit {
					nullPayloadHits.Add(1)
					b.Send(&pgproto3.DataRow{Values: [][]byte{[]byte(strconv.FormatInt(rev, 10)), []byte(xmin), nil}})
				} else {
					fullPayloadReturns.Add(1)
					b.Send(&pgproto3.DataRow{Values: [][]byte{[]byte(strconv.FormatInt(rev, 10)), []byte(xmin), []byte(val)}})
				}
			default:
				t.Errorf("unexpected query %q", q)
				return
			}
			b.Send(&pgproto3.CommandComplete{CommandTag: []byte(tag)})
			b.Send(&pgproto3.ReadyForQuery{TxStatus: status})
			if b.Flush() != nil {
				return
			}
		}
	})
	d.sets = ManagerSet
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Cold SettingWithRevision -> full fetch (1).
	var got map[string]int
	rev, ok, err := d.SettingWithRevision(ctx, "example.manager", &got)
	if err != nil || !ok || rev != 1 || got["step"] != 1 {
		t.Fatalf("cold SettingWithRevision = (%v, %d, %v, %v)", got, rev, ok, err)
	}
	// Repeat Setting + SettingWithRevision -> both hit cache with NULL payload.
	got = nil
	if ok, err := d.Setting(ctx, "example.manager", &got); err != nil || !ok || got["step"] != 1 {
		t.Fatalf("warm Setting = (%v, %v, %v)", got, ok, err)
	}
	got = nil
	if rev, ok, err := d.SettingWithRevision(ctx, "example.manager", &got); err != nil || !ok || rev != 1 || got["step"] != 1 {
		t.Fatalf("warm SettingWithRevision = (%v, %d, %v, %v)", got, rev, ok, err)
	}
	if fullPayloadReturns.Load() != 1 || nullPayloadHits.Load() != 2 || d.managerSettings.hits.Load() != 2 {
		t.Fatalf("before write: full=%d nullHits=%d cacheHits=%d", fullPayloadReturns.Load(), nullPayloadHits.Load(), d.managerSettings.hits.Load())
	}

	// PutSetting invalidates immediately; next read fetches fresh rev=2.
	if err := d.PutSetting(ctx, "example.manager", map[string]int{"step": 2}); err != nil {
		t.Fatal(err)
	}
	got = nil
	rev, ok, err = d.SettingWithRevision(ctx, "example.manager", &got)
	if err != nil || !ok || rev != 2 || got["step"] != 2 {
		t.Fatalf("after PutSetting = (%v, %d, %v, %v)", got, rev, ok, err)
	}
	if fullPayloadReturns.Load() != 2 {
		t.Fatalf("after PutSetting full=%d, want 2", fullPayloadReturns.Load())
	}

	// External update bumps rev=3 without invalidating d; next read refreshes automatically.
	mu.Lock()
	curRev = 3
	curXmin = "13"
	curVal = `{"step":3}`
	mu.Unlock()
	got = nil
	if ok, err := d.Setting(ctx, "example.manager", &got); err != nil || !ok || got["step"] != 3 {
		t.Fatalf("after external write = (%v, %v, %v)", got, ok, err)
	}
	if fullPayloadReturns.Load() != 3 {
		t.Fatalf("after external write full=%d, want 3", fullPayloadReturns.Load())
	}
}

func TestTodoStagesByIDCacheHitAndInvalidationWire(t *testing.T) {
	var mu sync.Mutex
	curRev := int64(4)
	curXmin := "44"
	curPayload := `{"t1":{"stage":"develop"}}`
	var fullReturns atomic.Int32
	var nullHits atomic.Int32

	d := openWriteTestDB(t, false, func(b *pgproto3.Backend) {
		status := byte('I')
		for q := readWriteTestQuery(b); q != ""; q = readWriteTestQuery(b) {
			tag := "SELECT 1"
			switch {
			case q == "begin":
				status = 'T'
				tag = "BEGIN"
			case q == "commit":
				status = 'I'
				tag = "COMMIT"
			case strings.HasPrefix(q, "SELECT revision, xmin::text"):
				mu.Lock()
				rev, xmin, payload := curRev, curXmin, curPayload
				mu.Unlock()
				normQ := strings.Join(strings.Fields(q), " ")
				hit := strings.Contains(normQ, "revision = '"+strconv.FormatInt(rev, 10)+"' AND xmin::text = '"+xmin+"'")
				b.Send(&pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{
					{Name: []byte("revision"), DataTypeOID: 20, DataTypeSize: 8},
					{Name: []byte("xmin"), DataTypeOID: 25, DataTypeSize: -1},
					{Name: []byte("value"), DataTypeOID: 3802, DataTypeSize: -1},
				}})
				if hit {
					nullHits.Add(1)
					b.Send(&pgproto3.DataRow{Values: [][]byte{[]byte(strconv.FormatInt(rev, 10)), []byte(xmin), nil}})
				} else {
					fullReturns.Add(1)
					b.Send(&pgproto3.DataRow{Values: [][]byte{[]byte(strconv.FormatInt(rev, 10)), []byte(xmin), []byte(payload)}})
				}
			default:
				t.Errorf("unexpected query %q", q)
				return
			}
			b.Send(&pgproto3.CommandComplete{CommandTag: []byte(tag)})
			b.Send(&pgproto3.ReadyForQuery{TxStatus: status})
			if b.Flush() != nil {
				return
			}
		}
	})
	d.sets = ManagerSet
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	var got map[string]map[string]string
	if err := d.TodoStagesByID(ctx, []string{"t1", "missing"}, &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["t1"]["stage"] != "develop" || fullReturns.Load() != 1 {
		t.Fatalf("cold TodoStagesByID = %v, full=%d", got, fullReturns.Load())
	}

	// Repeat with subset of cached IDs hits cache with NULL payload.
	got = map[string]map[string]string{"stale": {"stage": "old"}}
	if err := d.TodoStagesByID(ctx, []string{"t1", "missing"}, &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["t1"]["stage"] != "develop" || nullHits.Load() != 1 {
		t.Fatalf("warm TodoStagesByID = %v, nullHits=%d", got, nullHits.Load())
	}

	// Invalidate forces a full fetch on next read.
	d.managerSettings.invalidate(TodoStagesKey)
	mu.Lock()
	curRev = 5
	curXmin = "45"
	curPayload = `{"t1":{"stage":"merge"}}`
	mu.Unlock()
	if err := d.TodoStagesByID(ctx, []string{"t1"}, &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["t1"]["stage"] != "merge" || fullReturns.Load() != 2 {
		t.Fatalf("post-invalidate TodoStagesByID = %v, full=%d", got, fullReturns.Load())
	}
}

func TestManagerSettingCachePostgres(t *testing.T) {
	t.Setenv("PERSONA_SETTING_MAP_WRITES", "1")
	d := open(t)
	other := connectTestDB(t)
	ctx := t.Context()

	const splitKey = "assistant.acceptance"
	const plainKey = "example.cached.plain"

	if err := d.PutSettings(ctx, map[string]any{
		splitKey:      map[string]int{"a": 1, "b": 2},
		plainKey:      map[string]string{"mode": "v1"},
		TodoStagesKey: map[string]string{"t1": "develop", "t2": "review"},
	}); err != nil {
		t.Fatal(err)
	}

	// Cold reads populate the cache.
	var acc map[string]int
	rev1, ok, err := d.SettingWithRevision(ctx, splitKey, &acc)
	if err != nil || !ok || !maps.Equal(acc, map[string]int{"a": 1, "b": 2}) {
		t.Fatalf("cold split read: %v %d %v %v", acc, rev1, ok, err)
	}
	hitsBefore := d.managerSettings.hits.Load()
	acc = nil
	if ok, err := d.Setting(ctx, splitKey, &acc); err != nil || !ok || !maps.Equal(acc, map[string]int{"a": 1, "b": 2}) {
		t.Fatalf("warm split read: %v %v %v", acc, ok, err)
	}
	if d.managerSettings.hits.Load() <= hitsBefore {
		t.Fatalf("expected split Setting read to hit cache (hits=%d -> %d)", hitsBefore, d.managerSettings.hits.Load())
	}

	// Batch Settings and SettingsWithRevisions reuse cached values on unchanged rows.
	batchHitsBefore := d.managerSettings.hits.Load()
	batch, err := d.Settings(ctx, []string{splitKey, plainKey})
	if err != nil || len(batch) != 2 || !json.Valid(batch[splitKey]) {
		t.Fatalf("Settings batch: %v %v", batch, err)
	}
	var outAcc map[string]int
	var outPlain map[string]string
	revs, err := d.SettingsWithRevisions(ctx, map[string]any{splitKey: &outAcc, plainKey: &outPlain})
	if err != nil || revs[splitKey] != rev1 || !maps.Equal(outAcc, map[string]int{"a": 1, "b": 2}) || outPlain["mode"] != "v1" {
		t.Fatalf("SettingsWithRevisions: revs=%v acc=%v plain=%v err=%v", revs, outAcc, outPlain, err)
	}
	if d.managerSettings.hits.Load() <= batchHitsBefore {
		t.Fatalf("expected batch reads to hit cache (hits=%d -> %d)", batchHitsBefore, d.managerSettings.hits.Load())
	}

	// TodoStagesByID caches selected members and refreshes on cross-writer update.
	var stages map[string]string
	if err := d.TodoStagesByID(ctx, []string{"t1", "missing"}, &stages); err != nil || !maps.Equal(stages, map[string]string{"t1": "develop"}) {
		t.Fatalf("cold TodoStagesByID: %v %v", stages, err)
	}
	stageHitsBefore := d.managerSettings.hits.Load()
	if err := d.TodoStagesByID(ctx, []string{"t1", "missing"}, &stages); err != nil || !maps.Equal(stages, map[string]string{"t1": "develop"}) {
		t.Fatalf("warm TodoStagesByID: %v %v", stages, err)
	}
	if d.managerSettings.hits.Load() <= stageHitsBefore {
		t.Fatalf("expected TodoStagesByID to hit cache (hits=%d -> %d)", stageHitsBefore, d.managerSettings.hits.Load())
	}

	// Cross-writer update through another *DB is immediately visible.
	if err := other.PutSetting(ctx, splitKey, map[string]int{"a": 1, "c": 3}); err != nil {
		t.Fatal(err)
	}
	if err := other.PutTodoStage(ctx, "t1", "done", nil); err != nil {
		t.Fatal(err)
	}
	acc = nil
	rev2, ok, err := d.SettingWithRevision(ctx, splitKey, &acc)
	if err != nil || !ok || rev2 <= rev1 || !maps.Equal(acc, map[string]int{"a": 1, "c": 3}) {
		t.Fatalf("cross-writer split read: %v rev=%d->%d ok=%v err=%v", acc, rev1, rev2, ok, err)
	}
	if err := d.TodoStagesByID(ctx, []string{"t1"}, &stages); err != nil || !maps.Equal(stages, map[string]string{"t1": "done"}) {
		t.Fatalf("cross-writer TodoStagesByID: %v %v", stages, err)
	}
}
