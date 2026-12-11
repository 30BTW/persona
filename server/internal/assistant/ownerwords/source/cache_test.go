package source

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
)

func finishTestScan(r *Reader, n int, bytes int, limited bool) *ownerScan {
	key := ownerScanKey{from: ownerT0.Add(time.Duration(n) * time.Hour)}
	sc := &ownerScan{done: make(chan struct{}), cancel: func() {}, limited: limited,
		unread: []ownerGap{{text: strings.Repeat("x", bytes)}}}
	r.mu.Lock()
	r.scans[key] = sc
	r.mu.Unlock()
	r.finishScan(key, sc)
	return sc
}

func TestOwnerCacheRejectsOversizedAndLimitedScans(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := New(nil)
		defer r.Close()
		finishTestScan(r, 0, ownerRetainBytes+1, false)
		finishTestScan(r, 1, 32, true)
		if len(r.scans) != 0 || r.timer != nil {
			t.Fatalf("oversized/limited results retained: %d", len(r.scans))
		}
	})
}

func TestOwnerCacheExpiresWithoutAnotherRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := New(nil)
		defer r.Close()
		if sc := finishTestScan(r, 0, 32, false); sc.cancel != nil {
			t.Fatal("finished scan retained its context")
		}
		time.Sleep(ownerCacheTTL / 2) // sleep-ok: advances only the synctest clock, never wall time
		finishTestScan(r, 1, 32, false)
		time.Sleep(ownerCacheTTL / 2) // sleep-ok: advances only the synctest clock, never wall time
		synctest.Wait()
		r.mu.Lock()
		if len(r.scans) != 1 || r.timer == nil {
			t.Errorf("first deadline: %d scans", len(r.scans))
		}
		r.mu.Unlock()
		time.Sleep(ownerCacheTTL / 2) // sleep-ok: advances only the synctest clock, never wall time
		synctest.Wait()
		r.mu.Lock()
		defer r.mu.Unlock()
		if len(r.scans) != 0 || r.timer != nil {
			t.Fatalf("idle results/timer remain: %d", len(r.scans))
		}
	})
}

func TestOwnerCacheEvictsByTotalBytes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := New(nil)
		defer r.Close()
		for i := 0; i < 3; i++ {
			finishTestScan(r, i, ownerCacheBytes/2-1024, false)
			time.Sleep(time.Second) // sleep-ok: advances only the synctest clock, never wall time
		}
		if len(r.scans) != 2 || r.cacheBytes() > ownerCacheBytes {
			t.Fatalf("bytes=%d entries=%d", r.cacheBytes(), len(r.scans))
		}
		if _, ok := r.scans[ownerScanKey{from: ownerT0}]; ok {
			t.Fatal("oldest scan survived byte eviction")
		}
	})
}

func TestOwnerCacheCountAndInflightBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := New(nil)
		defer r.Close()
		for i := 0; i < ownerCacheMax; i++ {
			r.scans[ownerScanKey{from: ownerT0.Add(time.Duration(i) * time.Hour)}] = &ownerScan{done: make(chan struct{})}
		}
		if _, err := r.scanCached(context.Background(), ownerScanKey{}, func() []ownerTarget { return nil }); err != errStillReading {
			t.Fatalf("in-flight cache should refuse another read: %v", err)
		}
		if len(r.scans) != ownerCacheMax {
			t.Fatalf("entries=%d", len(r.scans))
		}
		clear(r.scans)
		for i := 0; i < ownerCacheMax; i++ {
			finishTestScan(r, i, 10, false)
			time.Sleep(time.Second) // sleep-ok: advances only the synctest clock, never wall time
		}
		r.mu.Lock()
		if !r.dropOldest() {
			t.Fatal("no completed scan evicted")
		}
		r.mu.Unlock()
		finishTestScan(r, ownerCacheMax, 10, false)
		if len(r.scans) != ownerCacheMax {
			t.Fatalf("entries=%d", len(r.scans))
		}
	})
}

func TestOwnerCacheStopsAndCancelsReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := New(nil)
		finishTestScan(r, 0, 32, false)
		ctx, cancel := context.WithCancel(context.Background())
		sc := &ownerScan{done: make(chan struct{}), cancel: cancel}
		key := ownerScanKey{}
		r.scans[key] = sc
		r.reads.Add(1)
		go func() {
			defer r.reads.Done()
			<-ctx.Done()
			r.finishScan(key, sc)
		}()
		r.Close()
		synctest.Wait()
		if !r.closed || len(r.scans) != 0 || r.timer != nil || ctx.Err() == nil {
			t.Fatal("service shutdown did not release the reader")
		}
		r.Close()
		if _, err := r.scanCached(context.Background(), key, func() []ownerTarget { t.Fatal("listed targets after shutdown"); return nil }); err == nil {
			t.Fatal("stopped reader accepted another scan")
		}
	})
}

func TestOwnerModuleUsesSynchronousStopHook(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := (&fakeHost{owners: true}).start(t)
		ports := struct {
			seam.RouteTable
			seam.Access
			seam.BodyErrors
			seam.Defects
		}{}
		reg := seam.NewRegistry(ports, ports, ports, ports)
		reg.Register(NewModule(h))
		reg.Seal()
		reg.Stopped()
		_, ok, err := reg.RunTool(context.Background(), ToolName, []byte(`{"since":"2026-11-10","until":"2026-11-11"}`))
		if !ok || err == nil || !strings.Contains(err.Error(), "reader stopped") {
			t.Fatalf("stop hook did not close reader: %v, %v", ok, err)
		}
	})
}
