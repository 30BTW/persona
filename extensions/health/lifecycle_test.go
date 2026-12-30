package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"

	"github.com/nwverse/persona-extensions/extensions/health/internal/devices"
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

func TestCompatHTTPAndMCPRejectWhileDrainingAndTrackInFlight(t *testing.T) {
	env := newCompatTestEnv(t)
	env.svc.drainSupported = true
	env.svc.business.Enable(true)
	env.svc.setHostInstallation("install-1")

	entered := make(chan struct{})
	release := make(chan struct{})
	in, err := intake.New(intake.Options{Store: &blockingIntakeStore{Store: env.store, entered: entered, release: release}})
	if err != nil {
		t.Fatal(err)
	}
	env.svc.setIntake(in)

	handler := env.svc.compatHTTP()
	httpDone := make(chan int, 1)
	go func() {
		req := httptest.NewRequest(http.MethodGet, compatItemsPath, nil)
		req.Header.Set(compatMarker, compatMarkerValue)
		req.Header.Set("Accept-Language", "en")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		httpDone <- rec.Code
	}()

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("compat HTTP request did not reach store")
	}

	draining, err := env.svc.handleDrain(t.Context(), wire.DrainParams{Action: wire.DrainActionDrain})
	if err != nil {
		t.Fatal(err)
	}
	if draining.Drained || draining.SafeToCutover {
		close(release)
		t.Fatalf("drain reported safe while compat HTTP was in flight: %+v", draining)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, compatItemsPath, nil)
	req.Header.Set(compatMarker, compatMarkerValue)
	req.Header.Set("Accept-Language", "en")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		close(release)
		t.Fatalf("compat HTTP during drain status = %d, want 503; body=%s", rec.Code, rec.Body.String())
	}

	mcpHandler := env.svc.mcpNamespace()
	for _, method := range []string{"call", "describe", "do"} {
		_, callErr := mcpHandler(t.Context(), method, json.RawMessage(`{"contribution":"health_tell_list","conversation_id":"conv-1"}`))
		var coded *ext.Error
		if !errors.As(callErr, &coded) || coded.Code != "unavailable" {
			close(release)
			t.Fatalf("mcp_tools.%s during drain err = %v, want unavailable", method, callErr)
		}
	}

	close(release)
	if code := <-httpDone; code != http.StatusOK {
		t.Fatalf("in-flight compat HTTP status = %d, want 200", code)
	}
	status, err := env.svc.handleDrain(t.Context(), wire.DrainParams{Action: wire.DrainActionStatus})
	if err != nil {
		t.Fatal(err)
	}
	if !status.Drained || !status.SafeToCutover {
		t.Fatalf("status after compat HTTP exit = %+v, want drained+safe", status)
	}

	if _, err := env.svc.handleDrain(t.Context(), wire.DrainParams{Action: wire.DrainActionResume}); err != nil {
		t.Fatal(err)
	}
	if _, err := mcpHandler(t.Context(), "call", json.RawMessage(`{"contribution":"health_tell_list","conversation_id":"conv-1"}`)); err != nil {
		t.Fatalf("mcp_tools.call after resume err = %v", err)
	}
}

type blockingIntakeStore struct {
	intake.Store
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func (s *blockingIntakeStore) LoadItems(ctx context.Context) (intake.ItemState, error) {
	s.once.Do(func() {
		close(s.entered)
		<-s.release
	})
	return s.Store.LoadItems(ctx)
}

func TestDrainResumeFailureKeepsBusinessPaused(t *testing.T) {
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
	gen := svc.loops
	waitLoopStart(t, probe)

	if _, err := svc.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionDrain}); err != nil {
		t.Fatal(err)
	}

	callCtx, cancelCall := context.WithCancel(context.Background())
	cancelCall()
	_, err := svc.handleDrain(callCtx, wire.DrainParams{Action: wire.DrainActionResume})
	if !errors.Is(err, context.Canceled) {
		close(probe.release)
		t.Fatalf("canceled resume err = %v, want context.Canceled", err)
	}

	if finish, admitted := svc.business.Begin(); admitted {
		finish()
		close(probe.release)
		t.Fatal("business gate unpaused even though Drain(resume) returned an error")
	}

	close(probe.release)
	waitGeneration(t, gen)
}

func TestDrainConcurrentPauseFencesWaitingResume(t *testing.T) {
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
	gen := svc.loops
	waitLoopStart(t, probe)

	if _, err := svc.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionDrain}); err != nil {
		t.Fatal(err)
	}

	waiting := make(chan struct{})
	svc.beforeResumeWait = func() { close(waiting) }

	type resumeOutcome struct {
		res wire.DrainResult
		err error
	}
	resumeDone := make(chan resumeOutcome, 1)
	go func() {
		res, err := svc.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionResume})
		resumeDone <- resumeOutcome{res: res, err: err}
	}()

	select {
	case <-waiting:
	case <-time.After(2 * time.Second):
		close(probe.release)
		t.Fatal("waiting resume did not reach waitBoth")
	}
	drainDone := make(chan wire.DrainResult, 1)
	go func() {
		res, err := svc.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionDrain})
		if err != nil {
			t.Errorf("concurrent drain err = %v", err)
		}
		drainDone <- res
	}()

	select {
	case <-drainDone:
	case <-time.After(2 * time.Second):
		close(probe.release)
		t.Fatal("concurrent Drain(drain) blocked behind waiting Drain(resume)")
	}

	close(probe.release)
	waitGeneration(t, gen)

	select {
	case got := <-resumeDone:
		if got.err != nil {
			t.Fatalf("superseded resume err = %v", got.err)
		}
		if got.res.Resumed {
			t.Fatalf("superseded resume reported Resumed=true after newer drain: %+v", got.res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiting resume did not finish after worker exited")
	}

	status, err := svc.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionStatus})
	if err != nil {
		t.Fatal(err)
	}
	if !status.Drained || !status.SafeToCutover {
		t.Fatalf("post-fence status = %+v, want Drained=true SafeToCutover=true", status)
	}
	if finish, admitted := svc.business.Begin(); admitted {
		finish()
		t.Fatal("business gate unpaused despite newer Drain(drain)")
	}
	select {
	case name := <-probe.started:
		t.Fatalf("superseded resume restarted background worker %q while drained", name)
	default:
	}
}

func TestDrainFenceRapidProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		runCtx, cancelRun := context.WithCancel(context.Background())
		defer cancelRun()

		store := devices.NewMemoryStore()
		dev, err := devices.New(devices.Options{Store: store, InstallationID: "install-1"})
		if err != nil {
			rt.Fatal(err)
		}
		svc := newService(Options{Devices: dev})
		svc.drainSupported = true
		svc.business.Enable(true)
		svc.setHostInstallation("install-1")
		svc.runContext = runCtx
		svc.runtimeQualified = true
		svc.tellWorker = func(_ context.Context, stop <-chan struct{}) { <-stop }
		defer func() {
			if gen := svc.haltLoops(); gen != nil {
				gen.wait(context.Background())
			}
		}()

		handler := svc.compatHTTP()
		mcp := svc.mcpNamespace()
		paused := false

		steps := rapid.IntRange(4, 24).Draw(rt, "steps")
		for i := 0; i < steps; i++ {
			op := rapid.IntRange(0, 4).Draw(rt, "op")
			switch op {
			case 0:
				_, err := svc.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionDrain})
				if err != nil {
					rt.Fatalf("drain err: %v", err)
				}
				paused = true
				if gen := svc.haltLoops(); gen != nil {
					gen.wait(context.Background())
				}
				status, err := svc.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionStatus})
				if err != nil {
					rt.Fatalf("status after drain err: %v", err)
				}
				if !status.Drained || !status.SafeToCutover {
					rt.Fatalf("idle drain status = %+v", status)
				}
			case 1:
				res, err := svc.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionResume})
				if err != nil {
					rt.Fatalf("resume err: %v", err)
				}
				paused = false
				if !res.Resumed {
					rt.Fatalf("resume = %+v", res)
				}
			case 2:
				res, err := svc.handleDrain(context.Background(), wire.DrainParams{Action: wire.DrainActionStatus})
				if err != nil {
					rt.Fatalf("status err: %v", err)
				}
				if res.Drained != paused {
					rt.Fatalf("status.Drained=%v, want %v", res.Drained, paused)
				}
			case 3:
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodGet, compatItemsPath, nil)
				req.Header.Set(compatMarker, compatMarkerValue)
				handler.ServeHTTP(rec, req)
				if paused && rec.Code != http.StatusServiceUnavailable {
					rt.Fatalf("compatHTTP while paused status=%d, want 503", rec.Code)
				}
			case 4:
				_, err := mcp(context.Background(), "call", json.RawMessage(`{"contribution":"health_tell_list","conversation_id":"conv-1"}`))
				if paused {
					var coded *ext.Error
					if !errors.As(err, &coded) || coded.Code != "unavailable" {
						rt.Fatalf("mcp while paused err=%v, want unavailable", err)
					}
				} else if err != nil {
					rt.Fatalf("mcp while active err=%v", err)
				}
			}
		}
	})
}
