package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/intake"
)

type loopProbe struct {
	started chan string
	release chan struct{}
	active  atomic.Int32
	max     atomic.Int32
}

func newLoopProbe() *loopProbe {
	return &loopProbe{started: make(chan string, 8), release: make(chan struct{})}
}

func (p *loopProbe) worker(name string) func(context.Context, <-chan struct{}) {
	return func(ctx context.Context, stop <-chan struct{}) {
		current := p.active.Add(1)
		for {
			old := p.max.Load()
			if current <= old || p.max.CompareAndSwap(old, current) {
				break
			}
		}
		defer p.active.Add(-1)
		p.started <- name
		select {
		case <-p.release:
		case <-ctx.Done():
		case <-stop:
			// A real worker finishes its current durable operation before
			// returning; the probe release models that completion point.
			select {
			case <-p.release:
			case <-ctx.Done():
			}
		}
	}
}

func waitLoopStart(t *testing.T, probe *loopProbe) string {
	t.Helper()
	select {
	case name := <-probe.started:
		return name
	case <-time.After(5 * time.Second):
		t.Fatal("background worker did not start")
		return ""
	}
}

func waitGeneration(t *testing.T, generation *loopGeneration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !generation.wait(ctx) {
		t.Fatal("background generation did not stop")
	}
}

func TestStartLoopsSkipsReminderWithoutNotifier(t *testing.T) {
	in, err := intake.New(intake.Options{Locale: "en"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc := newService(Options{Intake: in})
	svc.runContext = ctx
	svc.runtimeQualified = true

	svc.startLoops(ctx)
	generation := svc.loops
	if generation == nil {
		return
	}
	svc.haltLoops()
	waitGeneration(t, generation)
	t.Fatal("reminder worker started without a notifier")
}

func TestDrainWaitsForInFlightWorkAndResumeStartsFreshGeneration(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	probe := newLoopProbe()
	svc := newService(Options{})
	svc.drainSupported = true
	svc.business.Enable(true)
	svc.runContext = ctx
	svc.runtimeQualified = true
	svc.reminderWorker = probe.worker("reminder")
	svc.tellWorker = probe.worker("tell")

	svc.startLoops(ctx)
	generation := svc.loops
	waitLoopStart(t, probe)
	waitLoopStart(t, probe)

	draining := svc.pauseBackground()
	if draining.Drained || draining.SafeToCutover {
		t.Fatalf("drain reported idle with blocked work: %+v", draining)
	}
	status := svc.drainResult(false)
	if status.Drained || status.SafeToCutover {
		t.Fatalf("status changed admission or reported stopped early: %+v", status)
	}

	close(probe.release)
	waitGeneration(t, generation)
	status = svc.drainResult(false)
	if !status.Drained || !status.SafeToCutover {
		t.Fatalf("drained generation not reported complete: %+v", status)
	}

	resumed, err := svc.handleDrain(ctx, wire.DrainParams{Action: wire.DrainActionResume})
	if err != nil {
		t.Fatal(err)
	}
	if !resumed.Resumed {
		t.Fatalf("resume result: %+v", resumed)
	}
	waitLoopStart(t, probe)
	waitLoopStart(t, probe)

	svc.haltLoops()
	waitGeneration(t, svc.loops)
}

func TestGenerationSwitchJoinsOldWorkersBeforeStartingNew(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	probe := newLoopProbe()
	svc := newService(Options{})
	svc.runContext = ctx
	svc.runtimeQualified = true
	svc.reminderWorker = probe.worker("reminder")

	svc.startLoops(ctx)
	waitLoopStart(t, probe)

	stopped := make(chan bool, 1)
	go func() { stopped <- svc.stopLoopsAndWait(ctx) }()
	select {
	case ok := <-stopped:
		t.Fatalf("stop returned while old work was blocked: %v", ok)
	case <-time.After(50 * time.Millisecond):
	}

	close(probe.release)
	select {
	case ok := <-stopped:
		if !ok {
			t.Fatal("stop did not join")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stop did not finish after release")
	}

	svc.startLoops(ctx)
	waitLoopStart(t, probe)
	if got := probe.max.Load(); got != 1 {
		t.Fatalf("overlapping loop workers observed: max active %d", got)
	}
	svc.haltLoops()
	waitGeneration(t, svc.loops)
}

func TestDrainProtocolStatusDrainResume(t *testing.T) {
	svc := newService(Options{})
	host := exttest.StartWith(t, manifest, exttest.Serve(t, svc.program()), func(params *wire.InitializeParams) {
		params.Hub.Locale = "en"
		params.Hub.Capabilities = []string{wire.HubCapabilityExtensionDrain}
	})

	var status wire.DrainResult
	if err := host.Call("drain", wire.DrainParams{Action: wire.DrainActionStatus}, &status); err != nil {
		t.Fatal(err)
	}
	if !status.SafeToCutover || status.Drained {
		t.Fatalf("initial status = %+v", status)
	}
	var drained wire.DrainResult
	if err := host.Call("drain", wire.DrainParams{Action: wire.DrainActionDrain}, &drained); err != nil {
		t.Fatal(err)
	}
	if !drained.Drained || !drained.SafeToCutover {
		t.Fatalf("drain = %+v", drained)
	}
	var resumed wire.DrainResult
	if err := host.Call("drain", wire.DrainParams{Action: wire.DrainActionResume}, &resumed); err != nil {
		t.Fatal(err)
	}
	if !resumed.Resumed {
		t.Fatalf("resume = %+v", resumed)
	}
}

func TestDrainWaitsForInFlightBusinessCommit(t *testing.T) {
	svc := newService(Options{})
	svc.drainSupported = true
	svc.business.Enable(true)
	finish, ok := svc.business.Begin()
	if !ok {
		t.Fatal("initial business admission denied")
	}

	result, err := svc.handleDrain(t.Context(), wire.DrainParams{Action: wire.DrainActionDrain})
	if err != nil {
		t.Fatal(err)
	}
	if result.Drained || result.SafeToCutover {
		t.Fatalf("drain reported safe during a business call: %+v", result)
	}
	finish()
	status, err := svc.handleDrain(t.Context(), wire.DrainParams{Action: wire.DrainActionStatus})
	if err != nil {
		t.Fatal(err)
	}
	if !status.Drained || !status.SafeToCutover {
		t.Fatalf("status after business completion: %+v", status)
	}
	if _, err := svc.handleDrain(t.Context(), wire.DrainParams{Action: wire.DrainActionResume}); err != nil {
		t.Fatal(err)
	}
}

func TestQualificationGenerationFencesStaleProbe(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	probe := newLoopProbe()
	svc := newService(Options{Qualify: func(context.Context) error { return nil }})
	svc.assembly = 2
	svc.reminderWorker = probe.worker("reminder")

	svc.qualifyAndStart(ctx, 2, nil)
	waitLoopStart(t, probe)

	// A late probe from assembly 1 must not start a second loop after assembly 2.
	svc.assembly = 3
	svc.qualifyAndStart(ctx, 1, nil)
	select {
	case name := <-probe.started:
		t.Fatalf("stale generation started %s", name)
	default:
	}

	close(probe.release)
	svc.haltLoops()
	waitGeneration(t, svc.loops)
}
