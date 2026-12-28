package local

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

type trackedFakeBrowser struct {
	b          *previewBrowser
	stopCalls  atomic.Int32
	cdpOnce    sync.Once
	exitedOnce sync.Once
}

func newTrackedFakeBrowser(name string) *trackedFakeBrowser {
	cdpDone := make(chan struct{})
	exited := make(chan struct{})
	tb := &trackedFakeBrowser{}
	tb.b = &previewBrowser{
		name:   name,
		cdp:    &cdpConn{done: cdpDone},
		exited: exited,
		stop: func() {
			tb.stopCalls.Add(1)
			tb.closeCDP()
			tb.closeExited()
		},
	}
	return tb
}

func (tb *trackedFakeBrowser) closeCDP() {
	tb.cdpOnce.Do(func() {
		tb.b.cdp.err = errors.New("cdp: pipe closed")
		close(tb.b.cdp.done)
	})
}

func (tb *trackedFakeBrowser) closeExited() {
	tb.exitedOnce.Do(func() { close(tb.b.exited) })
}

func noopPreviewLog(string, ...any) {}

// Regression test: if the headless browser's CDP pipe closes (for example after
// hitting cdpMessageMax) while the process has not exited yet, Host.acquire must
// not keep handing out the broken browser; it must detach and stop the stale
// process before attempting to start a replacement.
func TestHostAcquireStopsAndReplacesBrowserWithClosedCDP(t *testing.T) {
	stale := newTrackedFakeBrowser("stale-chrome")
	stale.closeCDP()

	// Point browser lookup at a missing executable so the replacement launch
	// fails fast and deterministically without starting a real browser.
	t.Setenv(previewBrowserEnv, filepath.Join(t.TempDir(), "missing-chrome"))

	h := &Host{b: stale.b}
	got, err := h.acquire(t.Context(), t.Logf)
	if got != nil || err == nil {
		t.Fatalf("acquire returned (%v, %v), want nil browser and replacement startup error", got, err)
	}
	if stale.stopCalls.Load() != 1 {
		t.Fatalf("stale browser stop calls = %d, want 1", stale.stopCalls.Load())
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.b != nil || h.tabs != 0 {
		t.Fatalf("host state after replacing dead-CDP browser: b=%v tabs=%d, want nil/0", h.b, h.tabs)
	}
}

// Regression test: when a running preview browser's CDP output pipe breaks
// while the process remains alive, startPreviewBrowser's watcher must stop the
// browser process so it does not leak or keep holding the Chrome profile lock.
func TestStartPreviewBrowserStopsProcessWhenCDPPipeBreaks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("previews are not available on Windows")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "fake-chromium-cdp-break")
	// Answer the 4 startup CDP calls on fd 4, then close fd 4 while staying alive
	// (ignoring fd 3 EOF) until terminated by b.stop().
	script := `#!/bin/sh
printf '{"id":1,"result":{"product":"Chrome/131.0"}}\0' >&4
printf '{"id":2,"result":{}}\0' >&4
printf '{"id":3,"result":{}}\0' >&4
printf '{"id":4,"result":{"targetInfos":[]}}\0' >&4
exec 4>&-
exec tail -f /dev/null
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(previewBrowserEnv, bin)
	oldProfile := previewProfileDir
	previewProfileDir = func() (string, error) { return filepath.Join(dir, "profile"), nil }
	t.Cleanup(func() { previewProfileDir = oldProfile })

	b, err := startPreviewBrowser(context.Background())
	if err != nil {
		t.Fatalf("startPreviewBrowser: %v", err)
	}
	t.Cleanup(b.stop)

	select {
	case <-b.cdp.done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for CDP pipe to close")
	}

	// Watcher should call b.stop(), which escalates to SIGTERM after the 2s EOF
	// grace and reaps the process group.
	select {
	case <-b.exited:
	case <-time.After(4 * time.Second):
		t.Fatal("browser process was not stopped after its CDP pipe closed")
	}
}

// Race-safe boundary tests for concurrent browser-generation teardown and replacement
// across acquire, release, Close, and multiple waiters.
func TestHostAcquireConcurrentReplacementWaitersAndClose(t *testing.T) {
	t.Run("multiple waiters share one replacement without stopping new generation", func(t *testing.T) {
		stale := newTrackedFakeBrowser("gen-1")
		stale.closeCDP()
		nextGen := newTrackedFakeBrowser("gen-2")

		startEntered := make(chan struct{})
		releaseStart := make(chan struct{})
		var starts atomic.Int32
		var enterOnce sync.Once

		oldStart := startPreviewBrowserFn
		startPreviewBrowserFn = func(ctx context.Context) (*previewBrowser, error) {
			starts.Add(1)
			enterOnce.Do(func() { close(startEntered) })
			select {
			case <-releaseStart:
				return nextGen.b, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		t.Cleanup(func() { startPreviewBrowserFn = oldStart })

		h := &Host{b: stale.b}
		const waiters = 5
		results := make([]*previewBrowser, waiters)
		errs := make([]error, waiters)

		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[0], errs[0] = h.acquire(t.Context(), noopPreviewLog)
		}()
		<-startEntered

		for i := 1; i < waiters; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				results[idx], errs[idx] = h.acquire(t.Context(), noopPreviewLog)
			}(i)
		}
		// Ensure all waiters are blocked or racing against the single in-flight start.
		close(releaseStart)
		wg.Wait()

		if starts.Load() != 1 {
			t.Fatalf("replacement start calls = %d, want 1", starts.Load())
		}
		if stale.stopCalls.Load() != 1 {
			t.Fatalf("stale browser stop calls = %d, want 1", stale.stopCalls.Load())
		}
		if nextGen.stopCalls.Load() != 0 {
			t.Fatalf("new generation stop calls = %d, want 0", nextGen.stopCalls.Load())
		}
		for i := 0; i < waiters; i++ {
			if errs[i] != nil || results[i] != nextGen.b {
				t.Fatalf("waiter %d got (%v, %v), want (%v, nil)", i, results[i], errs[i], nextGen.b)
			}
		}
		h.mu.Lock()
		gotTabs, gotB := h.tabs, h.b
		h.mu.Unlock()
		if gotTabs != waiters || gotB != nextGen.b {
			t.Fatalf("host state = (tabs=%d, b=%v), want (%d, %v)", gotTabs, gotB, waiters, nextGen.b)
		}

		var relWG sync.WaitGroup
		for i := 0; i < waiters; i++ {
			relWG.Add(1)
			go func() {
				defer relWG.Done()
				h.release(noopPreviewLog)
			}()
		}
		relWG.Wait()

		h.mu.Lock()
		gotTabs = h.tabs
		h.mu.Unlock()
		if gotTabs != 0 || nextGen.stopCalls.Load() != 0 {
			t.Fatalf("after releasing all tabs: tabs=%d newStops=%d, want 0/0", gotTabs, nextGen.stopCalls.Load())
		}
		h.Close()
		if nextGen.stopCalls.Load() != 1 {
			t.Fatalf("after Host.Close: new generation stop calls = %d, want 1", nextGen.stopCalls.Load())
		}
	})

	t.Run("Close during replacement stops new generation and cancels all waiters", func(t *testing.T) {
		stale := newTrackedFakeBrowser("gen-1")
		stale.closeCDP()
		nextGen := newTrackedFakeBrowser("gen-2")

		startEntered := make(chan struct{})
		releaseStart := make(chan struct{})
		var starts atomic.Int32
		var enterOnce sync.Once

		oldStart := startPreviewBrowserFn
		startPreviewBrowserFn = func(ctx context.Context) (*previewBrowser, error) {
			starts.Add(1)
			enterOnce.Do(func() { close(startEntered) })
			<-releaseStart
			return nextGen.b, nil
		}
		t.Cleanup(func() { startPreviewBrowserFn = oldStart })

		h := &Host{b: stale.b}
		const waiters = 3
		errs := make([]error, waiters)
		browsers := make([]*previewBrowser, waiters)

		var wg sync.WaitGroup
		for i := 0; i < waiters; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				browsers[idx], errs[idx] = h.acquire(t.Context(), noopPreviewLog)
			}(i)
		}
		<-startEntered
		h.Close()
		close(releaseStart)
		wg.Wait()

		if starts.Load() != 1 {
			t.Fatalf("replacement start calls = %d, want 1", starts.Load())
		}
		if stale.stopCalls.Load() != 1 {
			t.Fatalf("stale browser stop calls = %d, want 1", stale.stopCalls.Load())
		}
		if nextGen.stopCalls.Load() != 1 {
			t.Fatalf("replacement started during Close was not stopped: stop calls = %d, want 1", nextGen.stopCalls.Load())
		}
		for i := 0; i < waiters; i++ {
			if !errors.Is(errs[i], context.Canceled) || browsers[i] != nil {
				t.Fatalf("waiter %d got (%v, %v), want (nil, context.Canceled)", i, browsers[i], errs[i])
			}
		}
		h.mu.Lock()
		gotTabs, gotB, gotClosed := h.tabs, h.b, h.closed
		h.mu.Unlock()
		if gotTabs != 0 || gotB != nil || !gotClosed {
			t.Fatalf("closed host state = (tabs=%d, b=%v, closed=%v), want (0, nil, true)", gotTabs, gotB, gotClosed)
		}
	})

	t.Run("Close during stale stop aborts without launching replacement", func(t *testing.T) {
		stopEntered := make(chan struct{})
		releaseStop := make(chan struct{})
		stale := newTrackedFakeBrowser("gen-1")
		stale.closeCDP()
		origStop := stale.b.stop
		stale.b.stop = func() {
			close(stopEntered)
			<-releaseStop
			origStop()
		}

		var starts atomic.Int32
		oldStart := startPreviewBrowserFn
		startPreviewBrowserFn = func(ctx context.Context) (*previewBrowser, error) {
			starts.Add(1)
			return newTrackedFakeBrowser("unexpected").b, nil
		}
		t.Cleanup(func() { startPreviewBrowserFn = oldStart })

		h := &Host{b: stale.b}
		done := make(chan error, 1)
		go func() {
			_, err := h.acquire(t.Context(), noopPreviewLog)
			done <- err
		}()
		<-stopEntered
		h.Close()
		close(releaseStop)

		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("acquire during stale stop + Close = %v, want context.Canceled", err)
		}
		if starts.Load() != 0 {
			t.Fatalf("replacement started after Close during stale.stop: starts=%d, want 0", starts.Load())
		}
		if stale.stopCalls.Load() != 1 {
			t.Fatalf("stale stop calls = %d, want 1", stale.stopCalls.Load())
		}
	})

	t.Run("canceled waiter does not disrupt replacement or tab accounting", func(t *testing.T) {
		stale := newTrackedFakeBrowser("gen-1")
		stale.closeCDP()
		nextGen := newTrackedFakeBrowser("gen-2")

		startEntered := make(chan struct{})
		releaseStart := make(chan struct{})
		var starts atomic.Int32
		var enterOnce sync.Once

		oldStart := startPreviewBrowserFn
		startPreviewBrowserFn = func(ctx context.Context) (*previewBrowser, error) {
			starts.Add(1)
			enterOnce.Do(func() { close(startEntered) })
			<-releaseStart
			return nextGen.b, nil
		}
		t.Cleanup(func() { startPreviewBrowserFn = oldStart })

		h := &Host{b: stale.b}
		var leaderB, survivorB *previewBrowser
		var leaderErr, survivorErr error
		var wg sync.WaitGroup

		wg.Add(1)
		go func() {
			defer wg.Done()
			leaderB, leaderErr = h.acquire(t.Context(), noopPreviewLog)
		}()
		<-startEntered

		cancelCtx, cancel := context.WithCancel(t.Context())
		canceledDone := make(chan error, 1)
		go func() {
			_, err := h.acquire(cancelCtx, noopPreviewLog)
			canceledDone <- err
		}()
		cancel()
		if err := <-canceledDone; !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled waiter = %v, want context.Canceled", err)
		}

		wg.Add(1)
		go func() {
			defer wg.Done()
			survivorB, survivorErr = h.acquire(t.Context(), noopPreviewLog)
		}()
		close(releaseStart)
		wg.Wait()

		if leaderErr != nil || leaderB != nextGen.b || survivorErr != nil || survivorB != nextGen.b {
			t.Fatalf("results = leader(%v,%v) survivor(%v,%v), want both %v/nil",
				leaderB, leaderErr, survivorB, survivorErr, nextGen.b)
		}
		if starts.Load() != 1 || nextGen.stopCalls.Load() != 0 {
			t.Fatalf("starts=%d newStops=%d, want 1/0", starts.Load(), nextGen.stopCalls.Load())
		}
		h.mu.Lock()
		gotTabs := h.tabs
		h.mu.Unlock()
		if gotTabs != 2 {
			t.Fatalf("tabs = %d, want 2", gotTabs)
		}
		h.release(noopPreviewLog)
		h.release(noopPreviewLog)
		h.Close()
		if nextGen.stopCalls.Load() != 1 {
			t.Fatalf("after Close newStops=%d, want 1", nextGen.stopCalls.Load())
		}
	})
}

// Bounded rapid property test verifying single-replacement, active-generation preservation,
// tab accounting, and post-Close cleanup across arbitrary concurrent sequences of acquire,
// CDP/process death, release, and Close.
func TestRapidHostBrowserGenerationLifecycle(t *testing.T) {
	oldStart := startPreviewBrowserFn
	t.Cleanup(func() { startPreviewBrowserFn = oldStart })

	rapid.Check(t, func(rt *rapid.T) {
		var mu sync.Mutex
		var gens []*trackedFakeBrowser
		var failNext atomic.Bool
		var startCalls atomic.Int32

		startPreviewBrowserFn = func(ctx context.Context) (*previewBrowser, error) {
			n := startCalls.Add(1)
			if failNext.Swap(false) {
				return nil, errors.New("simulated browser launch failure")
			}
			tb := newTrackedFakeBrowser(fmt.Sprintf("gen-%d", n))
			mu.Lock()
			gens = append(gens, tb)
			mu.Unlock()
			return tb.b, nil
		}

		h := &Host{}
		defer h.Close()

		heldTabs := 0
		closed := false

		checkInvariants := func(step string) {
			h.mu.Lock()
			curB := h.b
			curTabs := h.tabs
			curClosed := h.closed
			h.mu.Unlock()

			if curTabs != heldTabs {
				rt.Fatalf("%s: h.tabs=%d, want heldTabs=%d", step, curTabs, heldTabs)
			}
			if curTabs < 0 || curTabs > previewTabsMax {
				rt.Fatalf("%s: h.tabs=%d out of [0, %d]", step, curTabs, previewTabsMax)
			}
			if curClosed != closed {
				rt.Fatalf("%s: h.closed=%v, want %v", step, curClosed, closed)
			}
			mu.Lock()
			snapshot := append([]*trackedFakeBrowser(nil), gens...)
			mu.Unlock()
			for _, g := range snapshot {
				if closed {
					if g.stopCalls.Load() < 1 {
						rt.Fatalf("%s: generation %s not stopped after Close", step, g.b.name)
					}
					continue
				}
				if g.b == curB && g.b.alive() && g.stopCalls.Load() != 0 {
					rt.Fatalf("%s: active live generation %s was stopped (%d times)", step, g.b.name, g.stopCalls.Load())
				}
				if g.b != curB && g.stopCalls.Load() < 1 {
					rt.Fatalf("%s: replaced generation %s was not stopped", step, g.b.name)
				}
			}
		}

		steps := rapid.IntRange(1, 20).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			op := rapid.SampledFrom([]string{
				"acquire_batch", "acquire_racing_close", "kill_cdp", "exit_browser", "release_some", "fail_acquire", "close",
			}).Draw(rt, fmt.Sprintf("op_%d", step))

			switch op {
			case "acquire_batch", "acquire_racing_close", "fail_acquire":
				batchSize := rapid.IntRange(1, previewTabsMax+2).Draw(rt, fmt.Sprintf("batch_%d", step))
				if op == "fail_acquire" {
					batchSize = 1
					failNext.Store(true)
				}

				h.mu.Lock()
				hadLive := h.b != nil && h.b.alive()
				h.mu.Unlock()
				startsBefore := startCalls.Load()

				var wg sync.WaitGroup
				var succeeded atomic.Int32
				gotBrowsers := make([]*previewBrowser, batchSize)
				gotErrs := make([]error, batchSize)
				for i := 0; i < batchSize; i++ {
					wg.Add(1)
					go func(idx int) {
						defer wg.Done()
						b, err := h.acquire(t.Context(), noopPreviewLog)
						gotBrowsers[idx], gotErrs[idx] = b, err
						if err == nil {
							succeeded.Add(1)
						}
					}(i)
				}
				if op == "acquire_racing_close" {
					wg.Add(1)
					go func() {
						defer wg.Done()
						h.Close()
					}()
				}
				wg.Wait()
				failNext.Store(false)

				startsDelta := startCalls.Load() - startsBefore
				gotOK := int(succeeded.Load())
				heldTabs += gotOK
				if op == "acquire_racing_close" {
					closed = true
				}

				if op == "acquire_racing_close" {
					if startsDelta > 1 {
						rt.Fatalf("step %d (%s): concurrent batch started %d replacements, want <= 1", step, op, startsDelta)
					}
				} else if closed {
					if gotOK != 0 || startsDelta != 0 {
						rt.Fatalf("step %d (%s): after Close got ok=%d startsDelta=%d, want 0/0", step, op, gotOK, startsDelta)
					}
				} else if hadLive {
					if startsDelta != 0 {
						rt.Fatalf("step %d (%s): started replacement while current generation was live (startsDelta=%d)", step, op, startsDelta)
					}
				} else if op == "acquire_batch" && gotOK > 0 {
					if startsDelta != 1 {
						rt.Fatalf("step %d (%s): concurrent batch started %d replacements, want 1", step, op, startsDelta)
					}
					var first *previewBrowser
					for i := 0; i < batchSize; i++ {
						if gotErrs[i] == nil {
							if first == nil {
								first = gotBrowsers[i]
							} else if gotBrowsers[i] != first {
								rt.Fatalf("step %d (%s): concurrent batch observed multiple generations %v vs %v", step, op, first, gotBrowsers[i])
							}
						}
					}
				}

			case "kill_cdp":
				h.mu.Lock()
				cur := h.b
				h.mu.Unlock()
				if cur != nil {
					mu.Lock()
					for _, g := range gens {
						if g.b == cur {
							g.closeCDP()
						}
					}
					mu.Unlock()
				}

			case "exit_browser":
				h.mu.Lock()
				cur := h.b
				h.mu.Unlock()
				if cur != nil {
					mu.Lock()
					for _, g := range gens {
						if g.b == cur {
							g.closeExited()
						}
					}
					mu.Unlock()
				}

			case "release_some":
				if heldTabs == 0 {
					continue
				}
				n := rapid.IntRange(1, heldTabs).Draw(rt, fmt.Sprintf("rel_%d", step))
				var wg sync.WaitGroup
				for i := 0; i < n; i++ {
					wg.Add(1)
					go func() {
						defer wg.Done()
						h.release(noopPreviewLog)
					}()
				}
				wg.Wait()
				heldTabs -= n

			case "close":
				h.Close()
				closed = true
			}

			checkInvariants(fmt.Sprintf("step %d (%s)", step, op))
		}

		// Clean teardown: release remaining held tabs and close host.
		for heldTabs > 0 {
			h.release(noopPreviewLog)
			heldTabs--
		}
		h.Close()
		closed = true
		checkInvariants("final")
	})
}
