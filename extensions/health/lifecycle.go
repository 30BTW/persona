package main

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/devices"
)

var (
	errUnknownDrain = ext.UnknownMethod(wire.MethodDrain)
	errInvalidDrain = &ext.Error{Code: "invalid_params", Message: "unknown drain action"}
)

// loopGeneration is one set of running background workers. stop asks the
// workers to finish the operation they already started and then exit; it never
// cancels a durable write. done is closed after all workers have returned.
type loopGeneration struct {
	stop     chan struct{}
	wakeTell chan struct{}
	done     chan struct{}
	stopOnce sync.Once
	workers  sync.WaitGroup
}

func newLoopGeneration() *loopGeneration {
	return &loopGeneration{
		stop:     make(chan struct{}),
		wakeTell: make(chan struct{}, 1),
		done:     make(chan struct{}),
	}
}

func (g *loopGeneration) requestStop() {
	if g != nil {
		g.stopOnce.Do(func() { close(g.stop) })
	}
}

func (g *loopGeneration) stopped() bool {
	if g == nil {
		return true
	}
	select {
	case <-g.done:
		return true
	default:
		return false
	}
}

func (g *loopGeneration) wait(ctx context.Context) bool {
	if g == nil {
		return true
	}
	select {
	case <-g.done:
		return true
	case <-ctx.Done():
		return false
	}
}

func (g *loopGeneration) waitBoth(ctx, runCtx context.Context) error {
	if g == nil {
		return nil
	}
	select {
	case <-g.done:
		return nil
	default:
	}
	var ctxDone, runDone <-chan struct{}
	if ctx != nil {
		ctxDone = ctx.Done()
	}
	if runCtx != nil {
		runDone = runCtx.Done()
	}
	select {
	case <-g.done:
		return nil
	case <-ctxDone:
		return ctx.Err()
	case <-runDone:
		return runCtx.Err()
	}
}

func stopRequested(stop <-chan struct{}) bool {
	if stop == nil {
		return false
	}
	select {
	case <-stop:
		return true
	default:
		return false
	}
}

// haltLoops asks the current generation to stop and returns it for waiting.
// A second call is idempotent.
func (svc *service) haltLoops() *loopGeneration {
	svc.runtimeMu.Lock()
	generation := svc.loops
	svc.runtimeMu.Unlock()
	generation.requestStop()
	return generation
}

// stopLoopsAndWait is used before replacing feature instances or restarting a
// paused generation. Waiting prevents an old Run/Due/Tell sender from working
// beside its replacement.
func (svc *service) stopLoopsAndWait(ctx context.Context) bool {
	generation := svc.haltLoops()
	return generation.wait(ctx)
}

func (svc *service) startLoops(ctx context.Context) {
	svc.runtimeMu.Lock()
	defer svc.runtimeMu.Unlock()
	if svc.loops != nil && !svc.loops.stopped() {
		return
	}
	if svc.loopsPaused || !svc.runtimeQualified || ctx == nil || ctx.Err() != nil {
		return
	}
	generation := newLoopGeneration()
	in := svc.intake
	dev := svc.devices
	cache := svc.offlineCache
	reminderWorker := svc.reminderWorker
	tellWorker := svc.tellWorker
	if reminderWorker == nil && in.HasNotifier() {
		reminderWorker = func(ctx context.Context, stop <-chan struct{}) { in.RunUntil(ctx, stop) }
	}
	if tellWorker == nil && dev != nil {
		if tell := dev.TellInbox(); tell != nil {
			tellWorker = func(ctx context.Context, stop <-chan struct{}) { svc.runTellLoop(ctx, generation, tell) }
		}
	}
	if reminderWorker == nil && tellWorker == nil && cache == nil {
		return
	}

	svc.loops = generation
	if reminderWorker != nil {
		generation.workers.Add(1)
		go func() {
			defer generation.workers.Done()
			reminderWorker(ctx, generation.stop)
		}()
	}
	if tellWorker != nil {
		generation.workers.Add(1)
		go func() {
			defer generation.workers.Done()
			tellWorker(ctx, generation.stop)
		}()
	}
	if cache != nil {
		generation.workers.Add(1)
		go func() {
			defer generation.workers.Done()
			svc.runOfflineCachePrune(ctx, generation.stop, cache)
		}()
	}
	go func() {
		generation.workers.Wait()
		close(generation.done)
	}()
}

func (svc *service) runTellLoop(ctx context.Context, generation *loopGeneration, tell *devices.HealthTell) {
	interval := svc.tellPollInterval
	if interval <= 0 {
		interval = 30 * time.Second
	}
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-generation.stop:
			return
		case <-timer.C:
		case <-generation.wakeTell:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		}

		if stopRequested(generation.stop) || ctx.Err() != nil {
			return
		}
		if !svc.tellDeliveryAllowed(ctx) {
			// Health disabled or the host state lookup failed: do not send and do
			// not record attempts. Re-check on a short interval so re-enablement
			// resumes the oldest received tell without a restart.
			timer.Reset(min(interval, 10*time.Second))
			continue
		}
		// One attempt per round keeps stop responsive and preserves oldest-first
		// ordering: DeliverPending skips completed entries, goes on past one that
		// ends as failed and stops on the first unresolved delivery. A failure backs off without a second scheduler.
		_, err := tell.DeliverPending(ctx, 1)
		delay := interval
		if err != nil {
			delay = min(interval, 5*time.Second)
			if delay <= 0 {
				delay = time.Second
			}
		}
		timer.Reset(delay)
	}
}

func (svc *service) wakeTellLoop() {
	svc.runtimeMu.Lock()
	generation := svc.loops
	svc.runtimeMu.Unlock()
	if generation == nil {
		return
	}
	select {
	case generation.wakeTell <- struct{}{}:
	default:
	}
}

func (svc *service) drainEnabledNow() bool {
	svc.runtimeMu.RLock()
	defer svc.runtimeMu.RUnlock()
	return svc.drainSupported
}

func (svc *service) drainResult(resumed bool) wire.DrainResult {
	svc.runtimeMu.RLock()
	paused := svc.loopsPaused
	generation := svc.loops
	svc.runtimeMu.RUnlock()
	stopped := generation.stopped()
	return wire.DrainResult{
		Drained:       paused && stopped,
		SafeToCutover: stopped,
		Resumed:       resumed,
	}
}

func (svc *service) pauseBackground() wire.DrainResult {
	svc.runtimeMu.Lock()
	svc.drainEpoch++
	svc.loopsPaused = true
	generation := svc.loops
	svc.runtimeMu.Unlock()
	generation.requestStop()
	return svc.drainResult(false)
}

// resumeDrain waits for the old workers to exit before reopening business
// admission, gives Intake a fresh instance (its Run guard is one-shot), and
// fences against any concurrent Drain(drain) or re-initialization that arrived
// while waiting.
func (svc *service) resumeDrain(ctx context.Context, gate func(context.Context, wire.DrainParams) (wire.DrainResult, error), req wire.DrainParams) (wire.DrainResult, error) {
	svc.lifecycleMu.Lock()
	defer svc.lifecycleMu.Unlock()

	svc.drainMu.Lock()
	svc.runtimeMu.Lock()
	epoch := svc.drainEpoch
	runCtx := svc.runContext
	paused := svc.loopsPaused
	generation := svc.loops
	svc.runtimeMu.Unlock()
	if !paused && generation != nil && !generation.stopped() {
		business, err := gate(ctx, req)
		loop := svc.drainResult(true)
		svc.drainMu.Unlock()
		if err != nil {
			return wire.DrainResult{}, err
		}
		return combineDrain(loop, business), nil
	}
	svc.drainMu.Unlock()

	if hook := svc.beforeResumeWait; hook != nil {
		hook()
	}
	if err := generation.waitBoth(ctx, runCtx); err != nil {
		return wire.DrainResult{}, err
	}

	svc.drainMu.Lock()
	defer svc.drainMu.Unlock()

	svc.runtimeMu.Lock()
	superseded := svc.drainEpoch != epoch || svc.runContext != runCtx
	if superseded {
		svc.runtimeMu.Unlock()
		business, err := gate(ctx, wire.DrainParams{Action: wire.DrainActionStatus})
		if err != nil {
			return wire.DrainResult{}, err
		}
		return combineDrain(svc.drainResult(false), business), nil
	}
	if ctx != nil && ctx.Err() != nil {
		svc.runtimeMu.Unlock()
		return wire.DrainResult{}, ctx.Err()
	}
	svc.loopsPaused = false
	qualified := svc.runtimeQualified
	svc.runtimeMu.Unlock()

	business, err := gate(ctx, req)
	if err != nil {
		svc.runtimeMu.Lock()
		svc.loopsPaused = true
		svc.runtimeMu.Unlock()
		return wire.DrainResult{}, err
	}

	if qualified && runCtx != nil && runCtx.Err() == nil {
		if current := svc.currentIntake(); current != nil {
			fresh := current.FreshRunInstance()
			svc.setIntake(fresh)
			svc.registry.Replace(fresh.Feature())
		}
		svc.startLoops(runCtx)
	}
	return combineDrain(svc.drainResult(true), business), nil
}
