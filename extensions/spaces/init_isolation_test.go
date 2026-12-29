package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/ui"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
)

func TestInitRejectsNilParamsAndCanceledContextWithoutClobberingLiveSession(t *testing.T) {
	seed := func(dir, name string) {
		t.Helper()
		if err := store.Open(dir).Update(func(b *kernel.Base, _ time.Time) error {
			_, err := b.PutSpace(kernel.SpaceInput{Name: &name})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	dirA, dirB := t.TempDir(), t.TempDir()
	seed(dirA, "Alpha")
	seed(dirB, "Bravo")

	p := program()
	if _, err := p.Init(t.Context(), nil, nil); err == nil {
		t.Fatal("expected Init with nil params to return an error")
	}

	liveCtx, liveCancel := context.WithCancel(t.Context())
	defer liveCancel()
	inA := &ext.Init{InitializeParams: wire.InitializeParams{Extension: &wire.ExtensionInfo{DataDir: dirA}}}
	if _, err := p.Init(liveCtx, inA, nil); err != nil {
		t.Fatalf("live Init: %v", err)
	}

	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	inB := &ext.Init{InitializeParams: wire.InitializeParams{Extension: &wire.ExtensionInfo{DataDir: dirB}}}
	if _, err := p.Init(canceledCtx, inB, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Init err = %v, want context.Canceled", err)
	}

	// Locator file and active app must remain pointed at dirA.
	locRaw, err := os.ReadFile(store.Locator())
	if err != nil {
		t.Fatalf("read locator: %v", err)
	}
	if got := strings.TrimSpace(string(locRaw)); got != dirA {
		t.Fatalf("locator overwritten by canceled Init: got %q, want %q", got, dirA)
	}
	r := &ext.UIRequest{}
	r.Contribution, r.Size, r.UIVersion = ui.PageUI, wire.SizeFull, 4
	v, err := p.UI[ui.PageUI].Render(t.Context(), r)
	if err != nil {
		t.Fatalf("Render after canceled Init: %v", err)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte("Alpha")) || bytes.Contains(raw, []byte("Bravo")) {
		t.Fatalf("canceled Init clobbered live app: %s", raw)
	}
}

func TestSessionNotifierFencesRetiredGenerationAndCanceledContext(t *testing.T) {
	var gen atomic.Uint64
	gen.Store(1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	hub := &fakeHub{got: make(chan string, 8)}
	n := sessionNotifier{hub: hub, ctx: ctx, gen: 1, current: &gen}

	if err := n.Invalidate(ui.CardUI); err != nil {
		t.Fatalf("active Invalidate: %v", err)
	}
	select {
	case got := <-hub.got:
		if got != ui.CardUI {
			t.Fatalf("got %q, want %q", got, ui.CardUI)
		}
	default:
		t.Fatal("active generation did not notify hub")
	}

	// Advancing generation fences off the retired notifier immediately, even
	// before its context is canceled.
	gen.Store(2)
	if err := n.Invalidate(""); err != nil {
		t.Fatalf("retired Invalidate: %v", err)
	}
	select {
	case got := <-hub.got:
		t.Fatalf("retired generation emitted stale invalidation %q", got)
	default:
	}

	// Canceling context also suppresses notifications for the current generation.
	gen.Store(1)
	cancel()
	if err := n.Invalidate(""); err != nil {
		t.Fatalf("canceled Invalidate: %v", err)
	}
	select {
	case got := <-hub.got:
		t.Fatalf("canceled context emitted stale invalidation %q", got)
	default:
	}
}

func TestConcurrentReconnectFencesRetiredWatchersAndApps(t *testing.T) {
	var gen atomic.Uint64
	gen.Store(1)
	oldHub := &fakeHub{got: make(chan string, 16)}
	oldCtx, oldCancel := context.WithCancel(t.Context())
	defer oldCancel()
	oldNotifier := sessionNotifier{hub: oldHub, ctx: oldCtx, gen: 1, current: &gen}

	// Simulate an in-flight UI mutation on the old app whose store update
	// finishes only after a reconnect bumps the generation.
	st := store.Open("")
	oldApp := ui.New(st)
	oldApp.SetHub(oldNotifier)

	entered := make(chan struct{})
	release := make(chan struct{})
	blocking := &gatedStorage{Storage: st, entered: entered, release: release}
	oldApp = ui.New(blocking)
	oldApp.SetHub(oldNotifier)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		req := &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: ui.PageUI,
			UIVersion:    4,
			Action:       "create:blank",
			Values:       map[string]string{"name": "OldStore"},
		}}
		if _, err := oldApp.Act(t.Context(), req); err != nil {
			t.Errorf("oldApp.Act: %v", err)
		}
	}()
	<-entered
	// Reconnect retires generation 1 while the old action is still in Update.
	gen.Store(2)
	oldCancel()
	close(release)
	wg.Wait()

	select {
	case got := <-oldHub.got:
		t.Fatalf("in-flight retired app invalidated replacement UI: %q", got)
	default:
	}
}

type gatedStorage struct {
	kernel.Storage
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (g *gatedStorage) Update(f func(*kernel.Base, time.Time) error) error {
	g.once.Do(func() {
		close(g.entered)
		<-g.release
	})
	return g.Storage.Update(f)
}

func TestWatchNonPositiveIntervalAndCanceledContext(t *testing.T) {
	hub := &fakeHub{got: make(chan string, 1)}
	st := &changedStorage{}
	st.changed.Store(true)

	// Must return promptly without panicking on non-positive interval.
	watch(t.Context(), st, hub, 0)
	watch(t.Context(), st, hub, -time.Millisecond)

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	watch(canceled, st, hub, time.Millisecond)

	select {
	case got := <-hub.got:
		t.Fatalf("unexpected invalidation %q", got)
	default:
	}
}

func TestRunMCPRefusesRepeatedOrEmptyDataFlag(t *testing.T) {
	ping := `{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n"
	t.Setenv("PERSONA_SPACES_DATA", t.TempDir())
	for _, args := range [][]string{
		{"--data", ""},
		{"--data="},
		{"--data", "   "},
		{"--data", t.TempDir(), "--data", t.TempDir()},
		{"--data=" + t.TempDir(), "--data=" + t.TempDir()},
		{"-data", t.TempDir(), "--data", t.TempDir()},
	} {
		var out bytes.Buffer
		if err := runMCP(args, strings.NewReader(ping), &out); err == nil || out.Len() != 0 {
			t.Errorf("runMCP(%v) unexpectedly succeeded: err=%v out=%q", args, err, out.String())
		}
	}
}

type recordingHub struct {
	mu    sync.Mutex
	calls []string
}

func (h *recordingHub) Invalidate(contribution string) error {
	h.mu.Lock()
	h.calls = append(h.calls, contribution)
	h.mu.Unlock()
	return nil
}

func (h *recordingHub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.calls)
}

// TestInitReconnectGenerationModel drives the production Init reconnect
// generation protocol across deterministic seeds and checks every transition
// against a reference model: only the current, uncanceled generation may
// deliver hub invalidations, while retired generations, canceled contexts,
// nil-hub reconnects, and invalid Init calls never leak invalidations or
// clobber active app/watchGen/locator state.
func TestInitReconnectGenerationModel(t *testing.T) {
	type fixture struct {
		dir   string
		title string
		spID  string
	}
	type trackedSession struct {
		gen      uint64
		fixture  fixture
		app      *ui.App
		notifier ui.Notifier
		hub      *recordingHub
		cancel   context.CancelFunc
		canceled bool
		expected int
	}

	const (
		seeds = 24
		steps = 48
	)
	coverage := map[string]int{}

	for seed := uint64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
		_ = os.Remove(store.Locator())

		names := []string{"Alpha", "Bravo", "Charlie"}
		fixtures := make([]fixture, len(names))
		for i, name := range names {
			dir := t.TempDir()
			var spID string
			if err := store.Open(dir).Update(func(b *kernel.Base, _ time.Time) error {
				sp, err := b.PutSpace(kernel.SpaceInput{Name: &name})
				if err == nil {
					spID = sp.ID
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			fixtures[i] = fixture{dir: dir, title: name, spID: spID}
		}

		var x extension
		var (
			initialized bool
			activeGen   uint64
			activeFix   fixture
			activeIdx   = -1
			locatorDir  string
			sessions    []*trackedSession
			mutSeq      int
		)

		cleanup := func() {
			for _, s := range sessions {
				s.cancel()
			}
			x.watchMu.Lock()
			if x.stopWatch != nil {
				x.stopWatch()
				x.stopWatch = nil
			}
			x.watchMu.Unlock()
		}

		assertModel := func(step int, op string) {
			t.Helper()
			if got := x.watchGen.Load(); got != activeGen {
				t.Fatalf("seed=%d step=%d op=%s: watchGen=%d, want %d", seed, step, op, got, activeGen)
			}
			if !initialized {
				if _, err := x.current(); !errors.Is(err, errNotInitialized) {
					t.Fatalf("seed=%d step=%d op=%s: current before init err=%v, want errNotInitialized", seed, step, op, err)
				}
				if _, err := os.Stat(store.Locator()); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("seed=%d step=%d op=%s: locator exists before init: err=%v", seed, step, op, err)
				}
			} else {
				a, err := x.current()
				if err != nil || a == nil {
					t.Fatalf("seed=%d step=%d op=%s: current=%v err=%v", seed, step, op, a, err)
				}
				req := &ext.UIRequest{UIParams: wire.UIParams{
					Contribution: ui.PageUI, Size: wire.SizeFull, UIVersion: 4,
				}}
				v, err := a.Page(t.Context(), req)
				if err != nil {
					t.Fatalf("seed=%d step=%d op=%s: Page err=%v", seed, step, op, err)
				}
				raw, err := json.Marshal(v)
				if err != nil {
					t.Fatal(err)
				}
				for _, f := range fixtures {
					has := bytes.Contains(raw, []byte(f.title))
					if has != (f.dir == activeFix.dir) {
						t.Fatalf("seed=%d step=%d op=%s: active store mismatch for %q (want %q): %s",
							seed, step, op, f.title, activeFix.title, raw)
					}
				}
				locRaw, err := os.ReadFile(store.Locator())
				if err != nil {
					t.Fatalf("seed=%d step=%d op=%s: read locator: %v", seed, step, op, err)
				}
				if got := strings.TrimSpace(string(locRaw)); got != locatorDir {
					t.Fatalf("seed=%d step=%d op=%s: locator=%q, want %q", seed, step, op, got, locatorDir)
				}
			}
			for i, s := range sessions {
				if got := s.hub.count(); got != s.expected {
					t.Fatalf("seed=%d step=%d op=%s: session[%d] gen=%d deliveries=%d, want %d",
						seed, step, op, i, s.gen, got, s.expected)
				}
			}
		}

		for step := 0; step < steps; step++ {
			pick := rng.IntN(100)
			switch {
			case pick < 26:
				// Valid Init with hub != nil.
				f := fixtures[rng.IntN(len(fixtures))]
				ctx, cancel := context.WithCancel(t.Context())
				hub := &recordingHub{}
				in := &ext.Init{InitializeParams: wire.InitializeParams{Extension: &wire.ExtensionInfo{DataDir: f.dir}}}
				notifier, err := x.initSession(ctx, in, hub, time.Hour)
				if err != nil || notifier == nil {
					cancel()
					t.Fatalf("seed=%d step=%d: live Init failed: notifier=%v err=%v", seed, step, notifier, err)
				}
				app, err := x.current()
				if err != nil {
					cancel()
					t.Fatalf("seed=%d step=%d: current after Init: %v", seed, step, err)
				}
				initialized = true
				activeGen++
				activeFix = f
				locatorDir = f.dir
				sessions = append(sessions, &trackedSession{
					gen: activeGen, fixture: f, app: app, notifier: notifier, hub: hub, cancel: cancel,
				})
				activeIdx = len(sessions) - 1
				coverage["init_live_hub"]++
				assertModel(step, "init_live_hub")

			case pick < 38:
				// Valid Init with hub == nil: retires previous generation and clears active notifier.
				f := fixtures[rng.IntN(len(fixtures))]
				in := &ext.Init{InitializeParams: wire.InitializeParams{Extension: &wire.ExtensionInfo{DataDir: f.dir}}}
				notifier, err := x.initSession(t.Context(), in, nil, time.Hour)
				if err != nil || notifier != nil {
					t.Fatalf("seed=%d step=%d: nil-hub Init: notifier=%v err=%v", seed, step, notifier, err)
				}
				initialized = true
				activeGen++
				activeFix = f
				locatorDir = f.dir
				activeIdx = -1
				coverage["init_nil_hub"]++
				assertModel(step, "init_nil_hub")

			case pick < 52:
				// Canceled-context Init must fail closed without touching active app/gen/locator or delivering.
				f := fixtures[rng.IntN(len(fixtures))]
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				hub := &recordingHub{}
				in := &ext.Init{InitializeParams: wire.InitializeParams{Extension: &wire.ExtensionInfo{DataDir: f.dir}}}
				notifier, err := x.initSession(ctx, in, hub, time.Hour)
				if !errors.Is(err, context.Canceled) || notifier != nil {
					t.Fatalf("seed=%d step=%d: canceled Init: notifier=%v err=%v", seed, step, notifier, err)
				}
				if hub.count() != 0 {
					t.Fatalf("seed=%d step=%d: canceled Init hub received %d deliveries", seed, step, hub.count())
				}
				coverage["init_canceled_ctx"]++
				assertModel(step, "init_canceled_ctx")

			case pick < 60:
				// Nil-params Init must fail closed without mutating state.
				hub := &recordingHub{}
				notifier, err := x.initSession(t.Context(), nil, hub, time.Hour)
				if err == nil || notifier != nil || hub.count() != 0 {
					t.Fatalf("seed=%d step=%d: nil-params Init: notifier=%v err=%v deliveries=%d",
						seed, step, notifier, err, hub.count())
				}
				coverage["init_nil_params"]++
				assertModel(step, "init_nil_params")

			case pick < 74:
				// Trigger Invalidate on the latest hub-backed session (active or already canceled).
				if activeIdx < 0 {
					continue
				}
				cur := sessions[activeIdx]
				contrib := ""
				if rng.IntN(2) == 1 {
					contrib = ui.CardUI
				}
				if err := cur.notifier.Invalidate(contrib); err != nil {
					t.Fatalf("seed=%d step=%d: current Invalidate err=%v", seed, step, err)
				}
				if !cur.canceled && cur.gen == activeGen {
					cur.expected++
					coverage["invalidate_active_allowed"]++
				} else {
					coverage["invalidate_active_canceled_blocked"]++
				}
				assertModel(step, "invalidate_current")

			case pick < 84:
				// Trigger Invalidate from a retired generation's watcher notifier.
				var retired []*trackedSession
				for _, s := range sessions {
					if s.gen < activeGen {
						retired = append(retired, s)
					}
				}
				if len(retired) == 0 {
					continue
				}
				old := retired[rng.IntN(len(retired))]
				if err := old.notifier.Invalidate(""); err != nil {
					t.Fatalf("seed=%d step=%d: retired watcher Invalidate err=%v", seed, step, err)
				}
				coverage["invalidate_retired_watcher_blocked"]++
				assertModel(step, "invalidate_retired_watcher")

			case pick < 93:
				// Execute a real mutating UI action on a retired generation's App.
				// Even though the old store updates, its sessionNotifier must suppress CardUI invalidation.
				var retired []*trackedSession
				for _, s := range sessions {
					if s.gen < activeGen {
						retired = append(retired, s)
					}
				}
				if len(retired) == 0 {
					continue
				}
				old := retired[rng.IntN(len(retired))]
				mutSeq++
				req := &ext.UIRequest{UIParams: wire.UIParams{
					Contribution: ui.PageUI,
					UIVersion:    4,
					State:        ext.EncodeState(map[string]string{"s": old.fixture.spID}),
					Action:       "save",
					Values:       map[string]string{"name": old.fixture.title, "about": fmt.Sprintf("rev-%d", mutSeq)},
				}}
				if _, err := old.app.Act(t.Context(), req); err != nil {
					t.Fatalf("seed=%d step=%d: retired app Act err=%v", seed, step, err)
				}
				coverage["invalidate_retired_app_blocked"]++
				assertModel(step, "invalidate_retired_app")

			default:
				// Actively cancel the current generation's context without running a new Init.
				if activeIdx < 0 || sessions[activeIdx].canceled {
					continue
				}
				sessions[activeIdx].cancel()
				sessions[activeIdx].canceled = true
				coverage["cancel_active_ctx"]++
				assertModel(step, "cancel_active_ctx")
			}
		}
		cleanup()
	}

	required := []string{
		"init_live_hub",
		"init_nil_hub",
		"init_canceled_ctx",
		"init_nil_params",
		"invalidate_active_allowed",
		"invalidate_active_canceled_blocked",
		"invalidate_retired_watcher_blocked",
		"invalidate_retired_app_blocked",
		"cancel_active_ctx",
	}
	for _, key := range required {
		if coverage[key] == 0 {
			t.Fatalf("vacuous model coverage for %q: %v", key, coverage)
		}
	}
	t.Logf("model seeds=%d steps=%d coverage=%v", seeds, steps, coverage)
}
