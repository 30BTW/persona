package main

import (
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
)

func servedStatusMiB(key string) float64 {
	raw, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == key+":" {
			kb, _ := strconv.ParseUint(fields[1], 10, 64)
			return float64(kb) / 1024
		}
	}
	return 0
}

func TestServedPublish25KMeasurements(t *testing.T) {
	if os.Getenv("ENKEEP_SERVED_25K") != "1" {
		t.Skip("set ENKEEP_SERVED_25K=1 to run the 25K memory/latency measurement")
	}
	const memoryLimitMiB = 320 // memguard default; not a measured online value
	previousLimit := debug.SetMemoryLimit(memoryLimitMiB << 20)
	defer debug.SetMemoryLimit(previousLimit)

	a, c, _ := newServedPublishApp(t, 25000)
	a.waitWarmPool()
	readStart := time.Now()
	first := readServedPage(t, a, memsrc.Params{Limit: 200})
	coldMS := time.Since(readStart).Milliseconds()
	if len(first.Entries) == 0 {
		t.Fatal("empty initial page")
	}
	scenes := servedScenes()
	for _, scene := range scenes {
		readServedPage(t, a, scene.p)
	}

	const reads = 12
	var readTotal time.Duration
	for i := 0; i < reads; i++ {
		start := time.Now()
		readServedPage(t, a, memsrc.Params{Limit: 200})
		readTotal += time.Since(start)
	}
	var inputTotal time.Duration
	for i := 0; i < 50; i++ {
		start := time.Now()
		s, err := a.loadServedForRead(nil, "")
		if err != nil {
			t.Fatal(err)
		}
		_ = a.servedParams(s, memsrc.Params{Limit: 200}, s.claims)
		inputTotal += time.Since(start)
	}

	runtime.GC()
	beforeRSS := servedStatusMiB("VmRSS")
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	var peak atomic.Uint64
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				var ms runtime.MemStats
				runtime.ReadMemStats(&ms)
				for {
					old := peak.Load()
					if ms.HeapAlloc <= old || peak.CompareAndSwap(old, ms.HeapAlloc) {
						break
					}
				}
			}
		}
	}()

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	a.onWarmBuildError = func() error {
		once.Do(func() {
			close(entered)
			<-release
		})
		return nil
	}
	rebuildStart := time.Now()
	c.St.Lock()
	c.St.Replace(servedPublishState(25000, "rebuild"))
	c.PublishBackground()
	c.Publish()
	c.St.Unlock()
	a.servedChanged(false, "measurement")
	select {
	case <-entered:
	case <-time.After(30 * time.Second):
		t.Fatal("rebuild did not start")
	}
	var viewWG sync.WaitGroup
	for _, scene := range scenes {
		viewWG.Add(1)
		go func(scene servedScene) {
			defer viewWG.Done()
			readServedPage(t, a, scene.p)
		}(scene)
	}
	viewWG.Wait()
	close(release)
	a.waitWarmPool()
	rebuildMS := time.Since(rebuildStart).Milliseconds()
	for _, scene := range scenes {
		readServedPage(t, a, scene.p)
	}
	close(stop)
	<-done
	debug.FreeOSMemory()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	afterRSS := servedStatusMiB("VmRSS")
	peakRSS := servedStatusMiB("VmHWM")
	withdrawn := servedPublishState(25000, "withdraw-first-read")
	delete(withdrawn.Entries, "synth-garden-01")
	publishServedState(a, c, withdrawn)
	a.servedChanged(true, "measurement_withdrawal")
	firstAfterStart := time.Now()
	firstAfter := readServedPage(t, a, memsrc.Params{Limit: 200})
	postInvalidationMS := time.Since(firstAfterStart).Milliseconds()
	if len(firstAfter.Entries) == 0 || resultIDs(firstAfter)["synth-garden-01"] {
		t.Fatal("first read after invalidation returned an empty or stale page")
	}

	beforeMiB := float64(before.HeapAlloc) / (1024 * 1024)
	peakMiB := float64(peak.Load()) / (1024 * 1024)
	afterMiB := float64(after.HeapAlloc) / (1024 * 1024)
	t.Logf("METRIC served_25k cold_ms=%d post_invalidation_first_ms=%d read_avg_ms=%.3f input_avg_us=%.3f heap_before_mib=%.1f heap_peak_mib=%.1f heap_after_mib=%.1f rss_before_mib=%.1f rss_after_mib=%.1f vmhwm_mib=%.1f mem_limit_mib=%d mem_limit_source=memguard_default views=%d rebuild_ms=%d",
		coldMS, postInvalidationMS, float64(readTotal.Microseconds())/reads/1000, float64(inputTotal.Microseconds())/50,
		beforeMiB, peakMiB, afterMiB, beforeRSS, afterRSS, peakRSS, memoryLimitMiB, len(scenes), rebuildMS)
	if after.HeapAlloc > before.HeapAlloc+20<<20 {
		t.Fatalf("steady heap grew by more than 20 MiB: before=%.1f after=%.1f", beforeMiB, afterMiB)
	}
	if beforeRSS > 0 && afterRSS > beforeRSS+20 {
		t.Fatalf("steady RSS grew by more than 20 MiB: before=%.1f after=%.1f", beforeRSS, afterRSS)
	}
}
