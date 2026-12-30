package larksync

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/syncread"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// While an extension has the sync the built-in reads nothing, commits nothing, prunes nothing and leaves the binding as
// it was. Back with the built-in, the run that is due goes on.
func TestBuiltinSyncRestsWhileAnExtensionHasIt(t *testing.T) {
	w := newServiceWorld(t)
	ctx := context.Background()
	key, acc := w.adopt(t, larksyncwire.PrimaryBot, "ou_a", "acc", "ref", 24*365*time.Hour)
	reads := 0
	read := docRun(w, 1, nil)
	w.script(larksyncwire.PrimaryBot, acc, func(ctx context.Context, b syncread.Binding, token func(context.Context) (string, error),
		cursors map[string]string, idx syncread.Index) (syncread.Result, error) {
		reads++
		return read(ctx, b, token, cursors, idx)
	})
	if err := w.svc.runSync(ctx, key); err != nil {
		t.Fatal(err)
	}
	w.store.changeOwner(capabilitywire.OwnerExtension)
	w.advance(40 * 24 * time.Hour) // the run is due, and the outbox rows are old enough to prune
	before, logged := w.binding(t, key), len(w.host.logged())
	w.svc.tickOnce(ctx)
	if said := w.host.logged()[logged:]; len(said) != 0 { // it looks every minute
		t.Fatalf("the scheduler tried: %q", said)
	}
	if err := w.svc.runSync(ctx, key); !errors.Is(err, capabilitywire.ErrNotOwner) {
		t.Fatalf("a run asked for by hand: %v", err)
	}
	w.svc.forget(ctx, "another|binding")
	if reads != 1 || w.store.commits != 1 || len(w.store.outbox) != 2 || w.store.cursorsOf(key)["drive"] != "c" {
		t.Fatalf("the built-in went on: %d reads, %d commits, %d outbox rows, cursors %v", reads, w.store.commits, len(w.store.outbox), w.store.cursorsOf(key))
	}
	after := w.binding(t, key)
	if after.Health != before.Health || after.Failures != 0 || !after.LastRunAt.Equal(before.LastRunAt) || !after.NextRunAt.Equal(before.NextRunAt) {
		t.Fatalf("the binding changed: %+v, was %+v", after, before)
	}
	w.store.changeOwner(capabilitywire.OwnerBuiltin)
	w.svc.tickOnce(ctx)
	if reads != 2 || w.store.commits != 2 {
		t.Fatalf("after the sync came back: %d reads, %d commits", reads, w.store.commits)
	}
}

// A run that began before a change of owner commits nothing, also when the built-in has the sync again by then, and the
// binding does not count it as a failure.
func TestRunFromAnEarlierTenureIsRefused(t *testing.T) {
	for name, owners := range map[string][]capabilitywire.Owner{
		"with the extension": {capabilitywire.OwnerExtension},
		"back again":         {capabilitywire.OwnerExtension, capabilitywire.OwnerBuiltin},
	} {
		t.Run(name, func(t *testing.T) {
			w := newServiceWorld(t)
			ctx := context.Background()
			key, acc := w.adopt(t, larksyncwire.PrimaryBot, "ou_a", "acc", "ref", 2*time.Hour)
			before := w.binding(t, key)
			read := docRun(w, 1, nil)
			w.script(larksyncwire.PrimaryBot, acc, func(ctx context.Context, b syncread.Binding, token func(context.Context) (string, error),
				cursors map[string]string, idx syncread.Index) (syncread.Result, error) {
				for _, to := range owners {
					w.store.changeOwner(to)
				}
				return read(ctx, b, token, cursors, idx)
			})
			if err := w.svc.runSync(ctx, key); !errors.Is(err, capabilitywire.ErrNotOwner) {
				t.Fatalf("the late run: %v", err)
			}
			if w.store.commits != 0 || len(w.store.outbox) != 0 || len(w.store.index) != 0 || len(w.store.cursorsOf(key)) != 0 || len(w.kicks()) != 0 {
				t.Fatalf("the late run wrote: %v %v %v", w.store.outbox, w.store.index, w.store.cursorsOf(key))
			}
			if b := w.binding(t, key); b.Failures != 0 || b.Health != before.Health || !b.LastRunAt.Equal(before.LastRunAt) {
				t.Fatalf("binding: %+v, was %+v", b, before)
			}
		})
	}
}
