package ui

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
)

type gatedUpdateStorage struct {
	kernel.Storage
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (g *gatedUpdateStorage) Update(f func(*kernel.Base, time.Time) error) error {
	g.once.Do(func() {
		close(g.entered)
		<-g.release
	})
	return g.Storage.Update(f)
}

type countNotifier struct {
	calls atomic.Int64
}

func (n *countNotifier) Invalidate(string) error {
	n.calls.Add(1)
	return nil
}

func TestAppRejectsNilRequestWithoutPanic(t *testing.T) {
	app := newApp(store.Open(""))
	if _, err := app.Page(context.Background(), nil); err == nil {
		t.Fatal("Page(nil) unexpectedly succeeded")
	}
	if _, err := app.Card(context.Background(), nil); err == nil {
		t.Fatal("Card(nil) unexpectedly succeeded")
	}
	if _, err := app.Act(context.Background(), nil); err == nil {
		t.Fatal("Act(nil) unexpectedly succeeded")
	}
}

func TestAppCanceledContextBeforeAndDuringStorageLockSkipsMutation(t *testing.T) {
	t.Run("pre_canceled_requests_abort_without_mutation_or_invalidation", func(t *testing.T) {
		st := storeWith(t, true, "project")
		spID := firstSpace(t, st)
		snapshot := baseJSON(t, st)

		app := newApp(st)
		hub := &countNotifier{}
		app.SetHub(hub)

		canceled, cancel := context.WithCancel(context.Background())
		cancel()

		req := &ext.UIRequest{UIParams: wire.UIParams{
			UIVersion: 6,
			State:     ext.EncodeState(state{S: spID, F: "space"}),
			Action:    "drop",
		}}
		if _, err := app.Page(canceled, req); !errors.Is(err, context.Canceled) {
			t.Fatalf("Page(canceled) err = %v, want context.Canceled", err)
		}
		if _, err := app.Card(canceled, req); !errors.Is(err, context.Canceled) {
			t.Fatalf("Card(canceled) err = %v, want context.Canceled", err)
		}
		if _, err := app.Act(canceled, req); !errors.Is(err, context.Canceled) {
			t.Fatalf("Act(drop, canceled) err = %v, want context.Canceled", err)
		}
		itReq := &ext.UIRequest{UIParams: wire.UIParams{
			UIVersion: 6,
			State:     ext.EncodeState(state{S: spID}),
			Action:    "itinerary:open",
		}}
		if _, err := app.Act(canceled, itReq); !errors.Is(err, context.Canceled) {
			t.Fatalf("Act(itinerary:open, canceled) err = %v, want context.Canceled", err)
		}
		if got := baseJSON(t, st); got != snapshot {
			t.Fatal("pre-canceled requests mutated store")
		}
		if got := hub.calls.Load(); got != 0 {
			t.Fatalf("pre-canceled requests invalidated hub %d times", got)
		}
	})

	t.Run("canceled_while_waiting_for_update_lock_skips_mutation", func(t *testing.T) {
		baseStore := storeWith(t, true, "project")
		spID := firstSpace(t, baseStore)
		snapshot := baseJSON(t, baseStore)

		gated := &gatedUpdateStorage{
			Storage: baseStore,
			entered: make(chan struct{}),
			release: make(chan struct{}),
		}
		app := newApp(gated)
		hub := &countNotifier{}
		app.SetHub(hub)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		done := make(chan error, 1)
		go func() {
			_, err := app.Act(ctx, &ext.UIRequest{UIParams: wire.UIParams{
				UIVersion: 6,
				State:     ext.EncodeState(state{S: spID, F: "space"}),
				Action:    "drop",
			}})
			done <- err
		}()

		<-gated.entered
		cancel()
		close(gated.release)

		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("Act canceled during lock wait err = %v, want context.Canceled", err)
		}
		if got := baseJSON(t, baseStore); got != snapshot {
			t.Fatal("Act canceled during lock wait mutated store")
		}
		if got := hub.calls.Load(); got != 0 {
			t.Fatalf("Act canceled during lock wait invalidated hub %d times", got)
		}
	})
}

// TestAppCancellationStateMachineModel drives live and canceled UI requests
// (pre-canceled and lock-wait-canceled) across deterministic seeds against a
// reference model to verify canceled actions never commit or notify the hub.
func TestAppCancellationStateMachineModel(t *testing.T) {
	const (
		seeds = 20
		steps = 36
	)
	coverage := map[string]int{}

	for seed := uint64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
		baseStore := storeWith(t, false, "project")
		spID := firstSpace(t, baseStore)
		hub := &countNotifier{}
		app := newApp(baseStore)
		app.SetHub(hub)

		expectedTitles := map[string]string{}
		var expectedInvalidations int64
		seq := 0

		assertModel := func(step int, op string) {
			t.Helper()
			if got := hub.calls.Load(); got != expectedInvalidations {
				t.Fatalf("seed=%d step=%d op=%s: invalidations=%d want %d", seed, step, op, got, expectedInvalidations)
			}
			if err := baseStore.View(func(b *kernel.Base) error {
				sp, err := b.Space(spID)
				if err != nil {
					t.Fatalf("seed=%d step=%d op=%s: space missing: %v", seed, step, op, err)
				}
				if len(sp.Entities) != len(expectedTitles) {
					t.Fatalf("seed=%d step=%d op=%s: entities=%d want %d", seed, step, op, len(sp.Entities), len(expectedTitles))
				}
				for _, e := range sp.Entities {
					if expectedTitles[e.ID] != e.Title {
						t.Fatalf("seed=%d step=%d op=%s: entity %s title=%q want %q", seed, step, op, e.ID, e.Title, expectedTitles[e.ID])
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}

		for step := 0; step < steps; step++ {
			switch rng.IntN(5) {
			case 0:
				// Live add mutation commits and invalidates hub once.
				seq++
				title := fmt.Sprintf("Live-%d-%d", seed, seq)
				res, err := app.Act(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
					UIVersion: 6,
					State:     ext.EncodeState(state{S: spID, T: "task", F: "new"}),
					Action:    "add",
					Values:    map[string]string{"title": title},
				}})
				if err != nil || res.Toast != "已添加「"+title+"」" {
					t.Fatalf("seed=%d step=%d live add err=%v toast=%v", seed, step, err, res)
				}
				if err := baseStore.View(func(b *kernel.Base) error {
					sp, _ := b.Space(spID)
					last := sp.Entities[len(sp.Entities)-1]
					expectedTitles[last.ID] = title
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				expectedInvalidations++
				coverage["live_add"]++
				assertModel(step, "live_add")

			case 1:
				// Pre-canceled destructive drop must fail without touching store or hub.
				cctx, cancel := context.WithCancel(context.Background())
				cancel()
				if _, err := app.Act(cctx, &ext.UIRequest{UIParams: wire.UIParams{
					UIVersion: 6,
					State:     ext.EncodeState(state{S: spID, F: "space"}),
					Action:    "drop",
				}}); !errors.Is(err, context.Canceled) {
					t.Fatalf("seed=%d step=%d pre-canceled drop err=%v", seed, step, err)
				}
				coverage["pre_canceled_drop"]++
				assertModel(step, "pre_canceled_drop")

			case 2:
				// Lock-wait-canceled add must fail without touching store or hub.
				gated := &gatedUpdateStorage{
					Storage: baseStore,
					entered: make(chan struct{}),
					release: make(chan struct{}),
				}
				gatedApp := newApp(gated)
				gatedApp.SetHub(hub)
				cctx, cancel := context.WithCancel(context.Background())
				done := make(chan error, 1)
				go func() {
					_, err := gatedApp.Act(cctx, &ext.UIRequest{UIParams: wire.UIParams{
						UIVersion: 6,
						State:     ext.EncodeState(state{S: spID, T: "task", F: "new"}),
						Action:    "add",
						Values:    map[string]string{"title": "CanceledDuringLock"},
					}})
					done <- err
				}()
				<-gated.entered
				cancel()
				close(gated.release)
				if err := <-done; !errors.Is(err, context.Canceled) {
					t.Fatalf("seed=%d step=%d lock-canceled add err=%v", seed, step, err)
				}
				coverage["lock_canceled_add"]++
				assertModel(step, "lock_canceled_add")

			case 3:
				// Pre-canceled read (Page / Card) must return context.Canceled.
				cctx, cancel := context.WithCancel(context.Background())
				cancel()
				req := &ext.UIRequest{UIParams: wire.UIParams{UIVersion: 6, State: ext.EncodeState(state{S: spID})}}
				if rng.IntN(2) == 0 {
					if _, err := app.Page(cctx, req); !errors.Is(err, context.Canceled) {
						t.Fatalf("seed=%d step=%d canceled Page err=%v", seed, step, err)
					}
				} else {
					if _, err := app.Card(cctx, req); !errors.Is(err, context.Canceled) {
						t.Fatalf("seed=%d step=%d canceled Card err=%v", seed, step, err)
					}
				}
				coverage["pre_canceled_read"]++
				assertModel(step, "pre_canceled_read")

			default:
				// Live read action must not invalidate hub.
				res, err := app.Act(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
					UIVersion: 6,
					State:     ext.EncodeState(state{S: spID}),
					Action:    "tab:task",
				}})
				if err != nil || res.View == nil {
					t.Fatalf("seed=%d step=%d live tab err=%v", seed, step, err)
				}
				coverage["live_read_action"]++
				assertModel(step, "live_read_action")
			}
		}
	}

	for _, key := range []string{
		"live_add",
		"pre_canceled_drop",
		"lock_canceled_add",
		"pre_canceled_read",
		"live_read_action",
	} {
		if coverage[key] == 0 {
			t.Fatalf("vacuous UI cancellation model coverage for %q: %v", key, coverage)
		}
	}
	t.Logf("ui cancellation model seeds=%d steps=%d coverage=%v", seeds, steps, coverage)
}
