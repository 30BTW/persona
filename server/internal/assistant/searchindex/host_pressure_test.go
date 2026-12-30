package searchindex

import (
	"context"
	"fmt"
	"math"
	"math/big"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type recordingLogHost struct {
	*testHost
	logMu sync.Mutex
	logs  []string
	onLog func(string)
}

func (h *recordingLogHost) Logf(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	h.logMu.Lock()
	h.logs = append(h.logs, line)
	cb := h.onLog
	h.logMu.Unlock()
	if cb != nil {
		cb(line)
	}
}

func (h *recordingLogHost) snapshotLogs() []string {
	h.logMu.Lock()
	defer h.logMu.Unlock()
	return slices.Clone(h.logs)
}

func newHostPressureTestRig(t *testing.T, convs ...string) (*Component, *recordingLogHost, *testFeed, *memIndexStore, *time.Time) {
	t.Helper()
	list := make([]proto.Session, 0, len(convs))
	for i, id := range convs {
		list = append(list, proto.Session{
			SessionID: id,
			Title:     id,
			Assistant: true,
			Rev:       1,
			UpdatedAt: time.Date(2026, 12, 27, 10, 0, i, 0, time.UTC),
		})
	}
	h := &recordingLogHost{testHost: newTestHost(t, list...)}
	feed := newTestFeed()
	st := newMemIndexStore()
	c := New(h)
	c.UseIndexFakes(feed.fetch, st)
	fastPacing(c)
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	c.search.mu.Lock()
	c.search.now = func() time.Time { return now }
	c.search.mu.Unlock()
	return c, h, feed, st, &now
}

func staticProcReader(files map[string]string) func(string) ([]byte, error) {
	return func(path string) ([]byte, error) {
		content, ok := files[path]
		if !ok {
			return nil, os.ErrNotExist
		}
		return []byte(content), nil
	}
}

func TestParseHostPressureAndThresholds(t *testing.T) {
	t.Run("psi and meminfo parsing with malformed resilience", func(t *testing.T) {
		some, full := parseHostPSI([]byte("some avg10=16.25 avg60=4.00 total=10\nfull avg10=5.50 avg60=1.00 total=2\n"))
		if some != 16.25 || full != 5.50 {
			t.Fatalf("parseHostPSI = (%v, %v), want (16.25, 5.50)", some, full)
		}
		some, full = parseHostPSI([]byte("some avg10=NaN\nfull avg10=-4.0\nsome avg10=Inf\n"))
		if some != 0 || full != 0 {
			t.Fatalf("malformed PSI parsed as (%v, %v), want (0, 0)", some, full)
		}
		total, avail, ok := parseHostMeminfo([]byte("MemTotal:       16777216 kB\nMemFree:         1000000 kB\nMemAvailable:    2097152 kB\n"))
		if !ok || total != 16777216*1024 || avail != 2097152*1024 {
			t.Fatalf("parseHostMeminfo = (%d, %d, %v)", total, avail, ok)
		}
		if _, _, ok := parseHostMeminfo([]byte("MemTotal: 8192 kB\n")); ok {
			t.Fatalf("missing MemAvailable should report availOK=false")
		}
	})

	cases := []struct {
		name       string
		files      map[string]string
		wantHigh   bool
		wantReason string
	}{
		{
			name:     "missing files degrade safely to non-blocking",
			files:    map[string]string{},
			wantHigh: false,
		},
		{
			name: "normal healthy host passes through",
			files: map[string]string{
				"/proc/pressure/io":     "some avg10=2.10 avg60=1.00\nfull avg10=0.50 avg60=0.10\n",
				"/proc/pressure/memory": "some avg10=1.00 avg60=0.50\nfull avg10=0.00 avg60=0.00\n",
				"/proc/meminfo":         "MemTotal:       16777216 kB\nMemAvailable:    8388608 kB\n",
			},
			wantHigh: false,
		},
		{
			name: "high IO PSI some avg10 triggers backoff",
			files: map[string]string{
				"/proc/pressure/io":     "some avg10=15.00 avg60=5.00\nfull avg10=1.00 avg60=0.50\n",
				"/proc/pressure/memory": "some avg10=0.00\nfull avg10=0.00\n",
				"/proc/meminfo":         "MemTotal:       16777216 kB\nMemAvailable:    8388608 kB\n",
			},
			wantHigh:   true,
			wantReason: "io_psi",
		},
		{
			name:       "IO full alone reaches the threshold",
			files:      map[string]string{"/proc/pressure/io": "some avg10=6.00\nfull\tavg10=5.00\n"},
			wantHigh:   true,
			wantReason: "io_psi",
		},
		{
			name:       "memory full alone reaches the threshold",
			files:      map[string]string{"/proc/pressure/memory": "some avg10=8.00\nfull\tavg10=5.00\n"},
			wantHigh:   true,
			wantReason: "memory_psi",
		},
		{
			name: "high memory PSI some avg10 triggers backoff",
			files: map[string]string{
				"/proc/pressure/io":     "some avg10=1.00\nfull avg10=0.00\n",
				"/proc/pressure/memory": "some avg10=18.50\nfull avg10=0.50\n",
				"/proc/meminfo":         "MemTotal:       16777216 kB\nMemAvailable:    8388608 kB\n",
			},
			wantHigh:   true,
			wantReason: "memory_psi",
		},
		{
			name: "low available memory triggers backoff",
			files: map[string]string{
				"/proc/pressure/io":     "some avg10=0.00\nfull avg10=0.00\n",
				"/proc/pressure/memory": "some avg10=0.00\nfull avg10=0.00\n",
				"/proc/meminfo":         "MemTotal:       16777216 kB\nMemAvailable:     262144 kB\n",
			},
			wantHigh:   true,
			wantReason: "low_mem_available",
		},
		{
			name: "available memory below 10 percent triggers backoff",
			files: map[string]string{
				"/proc/pressure/io":     "some avg10=0.00\nfull avg10=0.00\n",
				"/proc/pressure/memory": "some avg10=0.00\nfull avg10=0.00\n",
				"/proc/meminfo":         "MemTotal:       16777216 kB\nMemAvailable:    1048576 kB\n",
			},
			wantHigh:   true,
			wantReason: "low_mem_available",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sample := readHostPressureSample(staticProcReader(tc.files))
			high, reason := sample.highReason()
			if high != tc.wantHigh || reason != tc.wantReason {
				t.Fatalf("highReason() = (%v, %q), want (%v, %q)", high, reason, tc.wantHigh, tc.wantReason)
			}
		})
	}
}

func TestHostPressureNormalPassThrough(t *testing.T) {
	c, h, feed, st, _ := newHostPressureTestRig(t, "normal")
	feed.page = 25
	feed.history["normal"] = "h1"
	feed.items["normal"] = longConversation(60, "healthyword")

	c.search.mu.Lock()
	c.search.hostPressure.readFile = staticProcReader(map[string]string{
		"/proc/pressure/io":     "some avg10=1.20\nfull avg10=0.10\n",
		"/proc/pressure/memory": "some avg10=0.50\nfull avg10=0.00\n",
		"/proc/meminfo":         "MemTotal:       16777216 kB\nMemAvailable:   10485760 kB\n",
	})
	c.search.mu.Unlock()

	runSweeps(t, c, func() bool {
		cur, ok := st.cursor(true, "normal")
		return ok && cur.AfterSeq == 60
	})
	if c.hostPressureActive() {
		t.Fatal("hostPressureActive should remain false on healthy host")
	}
	if logs := h.snapshotLogs(); len(logs) != 0 {
		t.Fatalf("unexpected pressure logs on healthy host: %v", logs)
	}
	if got := answerWords(t, c, "healthyword seq-60"); len(got) != 1 {
		t.Fatalf("indexed message not searchable: %v", got)
	}
}

func TestHostPressureBackoffRecoveryAndForegroundSearch(t *testing.T) {
	c, h, feed, st, now := newHostPressureTestRig(t, "busy")
	feed.page = 15
	feed.history["busy"] = "h1"
	feed.items["busy"] = longConversation(90, "pressureword")

	var mu sync.Mutex
	procFiles := map[string]string{
		"/proc/pressure/io":     "some avg10=0.50\nfull avg10=0.00\n",
		"/proc/pressure/memory": "some avg10=0.00\nfull avg10=0.00\n",
		"/proc/meminfo":         "MemTotal:       16777216 kB\nMemAvailable:   10485760 kB\n",
	}
	c.search.mu.Lock()
	c.search.hostPressure.readFile = func(path string) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		v, ok := procFiles[path]
		if !ok {
			return nil, os.ErrNotExist
		}
		return []byte(v), nil
	}
	c.search.mu.Unlock()

	// Raise IO PSI right after the first batch writes, forcing mid-sweep yield between batches.
	st.mu.Lock()
	st.onPut = func(bool, string, string, int, []db.SearchItemRow) {
		mu.Lock()
		procFiles["/proc/pressure/io"] = "some avg10=24.00\nfull avg10=6.00\n"
		mu.Unlock()
		*now = now.Add(hostPressureSampleEvery + time.Second)
	}
	st.mu.Unlock()

	next := c.searchSweep(context.Background())
	if next != hostPressureBackoffMin {
		t.Fatalf("first backoff delay = %v, want %v", next, hostPressureBackoffMin)
	}
	cur, ok := st.cursor(true, "busy")
	if !ok || cur.AfterSeq == 0 || cur.AfterSeq >= 90 {
		t.Fatalf("partial cursor not preserved on host pressure yield: %+v", cur)
	}

	// Foreground user search continues working while background indexing is backed off.
	wantQuery := fmt.Sprintf("pressureword seq-%d", cur.AfterSeq)
	if got := answerWords(t, c, wantQuery); len(got) == 0 || !strings.Contains(got[0], wantQuery) {
		t.Fatalf("foreground search affected during host pressure backoff: %v", got)
	}

	st.mu.Lock()
	st.onPut = nil
	putsBefore := len(st.puts)
	st.mu.Unlock()

	// Sustained high memory PSI escalates backoff exponentially up to hostPressureBackoffMax,
	// while structured logging remains rate-limited.
	mu.Lock()
	procFiles["/proc/pressure/io"] = "some avg10=1.00\nfull avg10=0.00\n"
	procFiles["/proc/pressure/memory"] = "some avg10=22.50\nfull avg10=7.00\n"
	mu.Unlock()

	wantDelays := []time.Duration{4 * time.Second, 8 * time.Second, 16 * time.Second, hostPressureBackoffMax, hostPressureBackoffMax}
	for _, want := range wantDelays {
		*now = now.Add(hostPressureSampleEvery + time.Second)
		got := c.searchSweep(context.Background())
		if got != want {
			t.Fatalf("escalated backoff = %v, want %v", got, want)
		}
	}
	st.mu.Lock()
	putsDuringBackoff := len(st.puts)
	st.mu.Unlock()
	if putsDuringBackoff != putsBefore {
		t.Fatalf("background writes ran during host pressure backoff: %d -> %d", putsBefore, putsDuringBackoff)
	}
	logs := h.snapshotLogs()
	if len(logs) != 1 || !strings.Contains(logs[0], "host pressure backoff active") {
		t.Fatalf("expected exactly 1 rate-limited backoff log within 30s, got %d: %v", len(logs), logs)
	}

	// Advancing past hostPressureLogEvery emits a second rate-limited log line.
	*now = now.Add(hostPressureLogEvery + time.Second)
	if got := c.searchSweep(context.Background()); got != hostPressureBackoffMax {
		t.Fatalf("sustained max backoff = %v, want %v", got, hostPressureBackoffMax)
	}
	logs = h.snapshotLogs()
	if len(logs) != 2 {
		t.Fatalf("expected second rate-limited backoff log after %s, got %d: %v", hostPressureLogEvery, len(logs), logs)
	}

	// Pressure clears: backoff resets, resume is logged once, and indexing completes from the persisted cursor.
	mu.Lock()
	procFiles["/proc/pressure/memory"] = "some avg10=0.20\nfull avg10=0.00\n"
	mu.Unlock()
	feed.mu.Lock()
	feed.reads = nil
	feed.mu.Unlock()

	*now = now.Add(hostPressureSampleEvery + time.Second)
	runSweeps(t, c, func() bool {
		cur, _ := st.cursor(true, "busy")
		return cur.AfterSeq == 90
	})
	if c.hostPressureActive() {
		t.Fatal("hostPressureActive should be false after recovery")
	}
	feed.mu.Lock()
	reads := slices.Clone(feed.reads)
	feed.mu.Unlock()
	for _, r := range reads {
		if r == "busy 0" {
			t.Fatalf("recovery refetched conversation from 0 instead of persisted cursor: %v", reads)
		}
	}
	rows := st.rows(true, "busy")
	if len(rows) != 90 {
		t.Fatalf("rows after recovery = %d, want 90", len(rows))
	}
	seen := map[int]bool{}
	for _, r := range rows {
		if seen[r.Seq] {
			t.Fatalf("duplicate row for seq %d after recovery", r.Seq)
		}
		seen[r.Seq] = true
	}
	if got := answerWords(t, c, "pressureword seq-90"); len(got) != 1 {
		t.Fatalf("final message not searchable after recovery: %v", got)
	}
	logs = h.snapshotLogs()
	if len(logs) != 3 || !strings.Contains(logs[2], "host pressure cleared; resuming incremental indexing") {
		t.Fatalf("expected one resume log after recovery, got %v", logs)
	}
}

func TestHostPressureKillSwitchPassThrough(t *testing.T) {
	for _, val := range []string{"0", "false", "OFF", "disabled"} {
		t.Run("env="+val, func(t *testing.T) {
			t.Setenv(EnvSearchIndexPressureBackoff, val)
			c, h, feed, st, _ := newHostPressureTestRig(t, "kill")
			feed.page = 25
			feed.history["kill"] = "h1"
			feed.items["kill"] = longConversation(50, "bypassword")
			c.search.mu.Lock()
			c.search.hostPressure.readFile = staticProcReader(map[string]string{
				"/proc/pressure/io":     "some avg10=80.00\nfull avg10=40.00\n",
				"/proc/pressure/memory": "some avg10=70.00\nfull avg10=35.00\n",
				"/proc/meminfo":         "MemTotal:       16777216 kB\nMemAvailable:      65536 kB\n",
			})
			c.search.mu.Unlock()

			runSweeps(t, c, func() bool {
				cur, ok := st.cursor(true, "kill")
				return ok && cur.AfterSeq == 50
			})
			if c.hostPressureActive() {
				t.Fatal("backoff must stay inactive when kill switch disables it")
			}
			if logs := h.snapshotLogs(); len(logs) != 0 {
				t.Fatalf("unexpected logs when kill switch disables backoff: %v", logs)
			}
			if got := answerWords(t, c, "bypassword seq-50"); len(got) != 1 {
				t.Fatalf("message not indexed under kill switch: %v", got)
			}
		})
	}
}

func TestHostPressureContextCancelExitsImmediately(t *testing.T) {
	synctest.Test(t, testHostPressureContextCancel)
}

func testHostPressureContextCancel(t *testing.T) {
	c, h, feed, _, _ := newHostPressureTestRig(t, "cancel")
	feed.page = 10
	feed.history["cancel"] = "h1"
	feed.items["cancel"] = longConversation(20, "cancelword")
	c.search.mu.Lock()
	c.search.hostPressure.readFile = staticProcReader(map[string]string{
		"/proc/pressure/io":     "some avg10=50.00\nfull avg10=20.00\n",
		"/proc/pressure/memory": "some avg10=40.00\nfull avg10=15.00\n",
		"/proc/meminfo":         "MemTotal:       16777216 kB\nMemAvailable:     131072 kB\n",
	})
	c.search.mu.Unlock()

	canceledCtx, cancelImmediate := context.WithCancel(context.Background())
	cancelImmediate()
	if c.hostPressurePaused(canceledCtx) {
		t.Fatal("hostPressurePaused should return false immediately on canceled context")
	}

	backedOff := make(chan struct{}, 1)
	h.logMu.Lock()
	h.onLog = func(line string) {
		if strings.Contains(line, "host pressure backoff active") {
			select {
			case backedOff <- struct{}{}:
			default:
			}
		}
	}
	h.logMu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		c.Loop(ctx)
		close(done)
	}()

	defer func() {
		cancel()
		<-done
	}()
	select {
	case <-backedOff:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("Loop did not enter host pressure backoff")
	}
	synctest.Wait()
	c.Wake()
	synctest.Wait()
	if len(c.search.wake) != 1 {
		t.Fatal("Loop consumed Wake during host pressure backoff")
	}
	cancelStart := time.Now()
	cancel()
	select {
	case <-done:
		if elapsed := time.Since(cancelStart); elapsed > 500*time.Millisecond {
			t.Fatalf("Loop took %v to exit after context cancellation", elapsed)
		}
	case <-time.After(time.Second):
		t.Fatal("Loop blocked on host pressure backoff after context cancellation")
	}
}

func TestHostPressureParserProperties(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		raw := rapid.SliceOf(rapid.Byte()).Draw(t, "raw")
		for _, data := range [][]byte{raw, fmt.Appendf(nil, "some\tavg10=%s\nfull avg10=%s", raw, raw)} {
			some, full := parseHostPSI(data)
			if !(some >= 0 && some <= 100 && full >= 0 && full <= 100) {
				t.Fatalf("invalid PSI percentages %v, %v", some, full)
			}
		}
		total, avail, ok := parseHostMeminfo(raw)
		if total%1024 != 0 || avail%1024 != 0 || (!ok && avail != 0) {
			t.Fatalf("invalid memory sample %d, %d, %v", total, avail, ok)
		}

		kb := rapid.Uint64().Draw(t, "kb")
		total, avail, ok = parseHostMeminfo(fmt.Appendf(nil, "MemTotal: %d kB\nMemAvailable: %d kB", kb, kb))
		if kb > math.MaxUint64/1024 {
			if ok || total != 0 || avail != 0 {
				t.Fatalf("accepted overflowing kB value %d", kb)
			}
		} else if !ok || total != avail || avail/1024 != kb {
			t.Fatalf("lost precision converting %d kB", kb)
		}

		total = rapid.Uint64().Draw(t, "total")
		avail = rapid.Uint64().Draw(t, "available")
		s := hostPressureSample{memAvailOK: true, memTotalBytes: total, memAvailBytes: avail}
		scaled := new(big.Int).Mul(new(big.Int).SetUint64(avail), big.NewInt(10))
		want := avail < 512<<20 || scaled.Cmp(new(big.Int).SetUint64(total)) < 0
		if high, _ := s.highReason(); high != want {
			t.Fatalf("available=%d total=%d high=%v, want %v", avail, total, high, want)
		}
	})
}

func TestHostPressureBackoffProperties(t *testing.T) {
	t.Setenv(EnvSearchIndexPressureBackoff, "1")
	rapid.Check(t, func(rt *rapid.T) {
		c, h, _, _, now := newHostPressureTestRig(t)
		files := map[string]string{}
		c.search.hostPressure.readFile = staticProcReader(files)
		steps := []int{0, 2, 4, 8, 16, 30}
		level := 0
		var lastLog time.Time
		var wantLogs []string
		for _, high := range rapid.SliceOfN(rapid.Bool(), 1, 40).Draw(rt, "pressure") {
			*now = now.Add(time.Duration(rapid.IntRange(2, 35).Draw(rt, "seconds")) * time.Second)
			delete(files, "/proc/pressure/io")
			if high {
				files["/proc/pressure/io"] = "full avg10=5"
				if level == 0 || now.Sub(lastLog) >= 30*time.Second {
					wantLogs = append(wantLogs, "backoff active")
					lastLog = *now
				}
				level = min(level+1, len(steps)-1)
			} else if level > 0 {
				wantLogs = append(wantLogs, "pressure cleared")
				level = 0
			}
			for range 2 {
				if c.paused(context.Background()) != high || c.hostPressureActive() != high {
					rt.Fatalf("incorrect pause state for high=%v", high)
				}
				if got := c.hostPressureBackoffDelay(); got != time.Duration(steps[level])*time.Second {
					rt.Fatalf("delay=%s, want %ds", got, steps[level])
				}
			}
		}
		logs := h.snapshotLogs()
		if len(logs) != len(wantLogs) {
			rt.Fatalf("got %d logs, want %v", len(logs), wantLogs)
		}
		for i, want := range wantLogs {
			if !strings.Contains(logs[i], want) {
				rt.Fatalf("log %d = %s, want %s", i, logs[i], want)
			}
		}
	})
}

func TestHostPressureOrdinaryPauseRemainsWakeable(t *testing.T) {
	for _, reason := range []string{"foreground", "pressure check", "pressure hold"} {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, _, _, _, now := newHostPressureTestRig(t)
				files := map[string]string{"/proc/pressure/io": "full avg10=5"}
				c.search.hostPressure.readFile = staticProcReader(files)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				for range 5 {
					c.searchSweep(ctx)
					*now = now.Add(hostPressureSampleEvery)
				}
				if c.hostPressureBackoffDelay() != hostPressureBackoffMax {
					t.Fatal("expected maximum backoff before ordinary pause")
				}
				delete(files, "/proc/pressure/io")
				switch reason {
				case "foreground":
					defer c.ForegroundRead()()
				case "pressure check":
					c.SetPressureCheck(func(context.Context) bool { return true })
				case "pressure hold":
					c.notePressure(db.ErrPoolSaturated)
				}
				if next, suppress := c.searchSweepWait(ctx); next != searchYieldAfter || suppress {
					t.Fatalf("ordinary pause delay=%s suppressWake=%v", next, suppress)
				}
				done := make(chan struct{})
				go func() {
					defer close(done)
					c.Loop(ctx)
				}()
				synctest.Wait()
				c.Wake()
				synctest.Wait()
				cancel()
				<-done
				if len(c.search.wake) != 0 {
					t.Fatal("ordinary pause ignored Wake")
				}
			})
		})
	}
}

func TestHostPressureDisableWhileActive(t *testing.T) {
	c, _, _, _, _ := newHostPressureTestRig(t)
	c.search.hostPressure.readFile = staticProcReader(map[string]string{"/proc/pressure/io": "full avg10=5"})
	if !c.paused(t.Context()) {
		t.Fatal("expected host pressure")
	}
	t.Setenv(EnvSearchIndexPressureBackoff, "0")
	if c.hostPressureActive() || c.hostPressureBackoffDelay() != 0 || c.paused(t.Context()) {
		t.Fatal("disabled switch retained a cached host pause")
	}
}

func TestHostPressureBeforeStagedSwap(t *testing.T) {
	c, _, feed, st, now := newHostPressureTestRig(t, "stage")
	feed.history["stage"] = "h1"
	feed.items["stage"] = longConversation(1, "staged")
	st.RequestResetAt(*now)
	files := map[string]string{}
	c.search.hostPressure.readFile = staticProcReader(files)
	// Raise pressure only after the final page has been marked complete.
	list, _ := c.Conversations(t.Context())
	c.SetPressureCheck(func(context.Context) bool {
		if _, complete := c.caughtUpKeys(list); complete {
			files["/proc/pressure/memory"] = "full avg10=5"
			*now = now.Add(hostPressureSampleEvery)
		}
		return false
	})
	next, suppress := c.searchSweepWait(t.Context())
	if next != 2*time.Second || !suppress || st.swaps != 0 || !c.staging() {
		t.Fatalf("staged pause delay=%s suppressWake=%v swaps=%d", next, suppress, st.swaps)
	}
	if delay, suppress := c.yieldNext(time.Millisecond, errHostPressureYielded); delay != next || !suppress {
		t.Fatal("short deadline bypassed staging backoff")
	}
	c.SetPressureCheck(nil)
	delete(files, "/proc/pressure/memory")
	*now = now.Add(next)
	c.searchSweep(t.Context())
	if st.swaps != 1 || c.staging() {
		t.Fatal("staged generation did not swap after recovery")
	}
}

func TestHostPressureConcurrentSampleAndClockRollback(t *testing.T) {
	c, h, _, _, now := newHostPressureTestRig(t)
	const readers = 8
	var arrived sync.WaitGroup
	arrived.Add(readers)
	c.search.hostPressure.readFile = func(path string) ([]byte, error) {
		if path != "/proc/pressure/io" {
			return nil, os.ErrPermission
		}
		arrived.Done()
		arrived.Wait()
		return []byte("full avg10=5"), nil
	}
	var wg sync.WaitGroup
	for range readers {
		wg.Go(func() {
			if !c.paused(t.Context()) {
				t.Error("concurrent reader missed pressure")
			}
		})
	}
	wg.Wait()
	if got := c.hostPressureBackoffDelay(); got != 2*time.Second || len(h.snapshotLogs()) != 1 {
		t.Fatalf("concurrent samples advanced more than one step: %v", got)
	}
	*now = now.Add(-time.Second)
	c.search.hostPressure.readFile = func(string) ([]byte, error) { return nil, os.ErrPermission }
	if c.paused(t.Context()) || c.hostPressureActive() || len(h.snapshotLogs()) != 2 {
		t.Fatal("clock rollback and permission errors must clear stale pressure")
	}
}
