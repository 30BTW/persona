package main

import (
	"context"
	"errors"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// TestResumeBackgroundHonorsCallerContextAndPreservesCancelError verifies that
// drain(action="resume") stops waiting as soon as the caller's RPC context
// cancels or expires, rather than ignoring it in favor of svc.runContext, and
// reports the actual context error instead of hardcoding DeadlineExceeded.
func TestResumeBackgroundHonorsCallerContextAndPreservesCancelError(t *testing.T) {
	t.Run("caller_canceled", func(t *testing.T) {
		runCtx, cancelRun := context.WithCancel(context.Background())
		defer cancelRun()

		probe := newLoopProbe()
		svc := newService(Options{})
		svc.drainSupported = true
		svc.business.Enable(true)
		svc.runContext = runCtx
		svc.runtimeQualified = true
		svc.reminderWorker = probe.worker("reminder")

		svc.startLoops(runCtx)
		generation := svc.loops
		waitLoopStart(t, probe)

		draining := svc.pauseBackground()
		if draining.SafeToCutover {
			t.Fatalf("expected worker still running during drain: %+v", draining)
		}

		callCtx, cancelCall := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			_, err := svc.handleDrain(callCtx, wire.DrainParams{Action: wire.DrainActionResume})
			done <- err
		}()
		cancelCall()

		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("resume error = %v, want context.Canceled", err)
			}
		case <-time.After(2 * time.Second):
			close(probe.release)
			t.Fatal("resumeBackground ignored caller context cancellation and blocked on runContext")
		}

		// Once the blocked worker finishes, a subsequent resume succeeds cleanly.
		close(probe.release)
		waitGeneration(t, generation)
		resumed, err := svc.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionResume})
		if err != nil {
			t.Fatalf("subsequent resume failed: %v", err)
		}
		if !resumed.Resumed {
			t.Fatalf("subsequent resume result = %+v, want Resumed=true", resumed)
		}
		waitLoopStart(t, probe)
		svc.haltLoops()
		waitGeneration(t, svc.loops)
	})

	t.Run("run_context_canceled_reports_canceled", func(t *testing.T) {
		runCtx, cancelRun := context.WithCancel(context.Background())
		defer cancelRun()

		started := make(chan struct{})
		release := make(chan struct{})
		svc := newService(Options{})
		svc.drainSupported = true
		svc.business.Enable(true)
		svc.runContext = runCtx
		svc.runtimeQualified = true
		svc.reminderWorker = func(_ context.Context, _ <-chan struct{}) {
			close(started)
			<-release
		}

		svc.startLoops(runCtx)
		generation := svc.loops
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("worker did not start")
		}
		svc.pauseBackground()

		done := make(chan error, 1)
		go func() {
			_, err := svc.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionResume})
			done <- err
		}()
		cancelRun()

		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("resume error on runCtx cancel = %v, want context.Canceled", err)
			}
		case <-time.After(2 * time.Second):
			close(release)
			t.Fatal("resumeBackground did not exit on runCtx cancel")
		}
		close(release)
		waitGeneration(t, generation)
	})
}

// TestResumeBackgroundIdempotentWhileLoopsRunning verifies that calling
// drain(action="resume") when background loops are already running (not paused)
// returns immediately instead of deadlocking forever on the live generation.
func TestResumeBackgroundIdempotentWhileLoopsRunning(t *testing.T) {
	runCtx, cancelRun := context.WithCancel(context.Background())
	defer cancelRun()

	probe := newLoopProbe()
	svc := newService(Options{})
	svc.drainSupported = true
	svc.business.Enable(true)
	svc.runContext = runCtx
	svc.runtimeQualified = true
	svc.reminderWorker = probe.worker("reminder")

	svc.startLoops(runCtx)
	waitLoopStart(t, probe)

	type outcome struct {
		res wire.DrainResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := svc.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionResume})
		done <- outcome{res: res, err: err}
	}()

	select {
	case got := <-done:
		if got.err != nil || !got.res.Resumed {
			t.Fatalf("idempotent resume = (%+v, %v), want Resumed=true nil err", got.res, got.err)
		}
	case <-time.After(2 * time.Second):
		close(probe.release)
		cancelRun()
		t.Fatal("resumeBackground deadlocked on an already-running unpaused generation")
	}

	if active := probe.max.Load(); active != 1 {
		t.Fatalf("max overlapping workers = %d, want 1", active)
	}
	close(probe.release)
	svc.haltLoops()
	waitGeneration(t, svc.loops)
}

// TestResumeBackgroundStateTransitionsProperty exercises randomized sequences
// of live resume, drain, canceled/timed-out resume, and completed resume across
// bounded seeds, asserting bounded termination, accurate error classification,
// and single-generation worker mutual exclusion.
func TestResumeBackgroundStateTransitionsProperty(t *testing.T) {
	const seeds = 24
	for seed := uint64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b9))
		runCtx, cancelRun := context.WithCancel(context.Background())

		probe := newLoopProbe()
		svc := newService(Options{})
		svc.drainSupported = true
		svc.business.Enable(true)
		svc.runContext = runCtx
		svc.runtimeQualified = true
		svc.reminderWorker = probe.worker("reminder")

		svc.startLoops(runCtx)
		waitLoopStart(t, probe)

		// Action 0: idempotent resume while active must never block or spawn overlap.
		if rng.IntN(2) == 0 {
			res, err := svc.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionResume})
			if err != nil || !res.Resumed {
				cancelRun()
				close(probe.release)
				t.Fatalf("seed %d: active resume = (%+v, %v)", seed, res, err)
			}
		}

		// Pause background while worker is still blocked.
		gen := svc.loops
		svc.pauseBackground()

		// Attempt one or more aborted resumes while worker is blocked.
		aborts := 1 + rng.IntN(3)
		for i := 0; i < aborts; i++ {
			if rng.IntN(2) == 0 {
				cctx, cancel := context.WithCancel(context.Background())
				cancel()
				_, err := svc.handleDrain(cctx, wire.DrainParams{Action: wire.DrainActionResume})
				if !errors.Is(err, context.Canceled) {
					cancelRun()
					close(probe.release)
					t.Fatalf("seed %d: canceled resume err = %v, want Canceled", seed, err)
				}
			} else {
				dctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
				_, err := svc.handleDrain(dctx, wire.DrainParams{Action: wire.DrainActionResume})
				cancel()
				if !errors.Is(err, context.DeadlineExceeded) {
					cancelRun()
					close(probe.release)
					t.Fatalf("seed %d: expired resume err = %v, want DeadlineExceeded", seed, err)
				}
			}
		}

		// Release worker, join generation, and confirm clean resume with max active == 1.
		close(probe.release)
		waitGeneration(t, gen)
		res, err := svc.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionResume})
		if err != nil || !res.Resumed {
			cancelRun()
			t.Fatalf("seed %d: post-drain resume = (%+v, %v)", seed, res, err)
		}
		waitLoopStart(t, probe)
		if got := probe.max.Load(); got != 1 {
			cancelRun()
			t.Fatalf("seed %d: overlapping workers detected: max=%d", seed, got)
		}
		svc.haltLoops()
		waitGeneration(t, svc.loops)
		cancelRun()
	}
}
