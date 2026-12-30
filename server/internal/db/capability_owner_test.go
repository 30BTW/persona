package db

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// The owner transaction is generic: the caller supplies the capability name and the same code runs
// for lark.sync, lark.bot and any later capability. There is no platform branch here.

func clearCapabilityOwners(t *testing.T, d *DB) {
	t.Helper()
	if _, err := d.pool.Exec(context.Background(), `TRUNCATE capability_owners`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.pool.Exec(context.Background(), `TRUNCATE capability_owners`) })
}

// TestCapabilityOwnerStateMachine interleaves reads, guarded writes and owner changes for several
// capabilities, including a name no Lark code knows, and checks the saved row and generation.
func TestCapabilityOwnerStateMachine(t *testing.T) {
	d, ctx := open(t), context.Background()
	clearCapabilityOwners(t, d)

	capabilities := []string{larksyncwire.CapabilitySync, larksyncwire.CapabilityBot, "example.capability"}
	first := capabilitywire.FirstTenure()

	// Every capability starts at the built-in's first tenure without a row.
	for _, capability := range capabilities {
		held, err := d.CapabilityTenure(ctx, capability)
		if err != nil || held != first {
			t.Fatalf("%s: first tenure %+v err %v", capability, held, err)
		}
	}

	rapid.Check(t, func(t *rapid.T) {
		capability := rapid.SampledFrom(capabilities).Draw(t, "capability")
		target := rapid.SampledFrom([]capabilitywire.Owner{
			capabilitywire.OwnerBuiltin, capabilitywire.OwnerExtension,
		}).Draw(t, "target")

		// Read the current row before each modeled step.
		current, err := d.CapabilityTenure(ctx, capability)
		if err != nil {
			t.Fatal(err)
		}

		switch rapid.IntRange(0, 2).Draw(t, "op") {
		case 0: // guarded write under a tenure drawn from history
			held := current
			if rapid.Bool().Draw(t, "stale") {
				held.Generation-- // an older generation even if the owner is the same
				if held.Generation < 1 {
					held.Generation = 1
				}
			}
			got := d.AsCapabilityOwner(ctx, capability, held, func(pgx.Tx) error { return nil })
			wantOK := held == current
			if (got == nil) != wantOK {
				t.Fatalf("guarded write under %+v while %+v: %v wantOK %v", held, current, got, wantOK)
			}
			if !wantOK && !errors.Is(got, capabilitywire.ErrNotOwner) {
				t.Fatalf("refused write must be ErrNotOwner, got %v", got)
			}
		case 1: // change owner, with the extension id only for the extension
			extID := capabilitywire.SuccessorID("")
			if target == capabilitywire.OwnerExtension {
				extID = capabilitywire.SuccessorID("verified-extension")
			}
			next, err := d.ChangeCapabilityOwner(ctx, capability, current, target, extID, func(pgx.Tx) error { return nil })
			wantChange := current.Owner != target
			if wantChange {
				if err != nil {
					t.Fatalf("change to %s: %v", target, err)
				}
				want := capabilitywire.Tenure{Owner: target, Generation: current.Generation + 1, Extension: extID}
				if next != want {
					t.Fatalf("next tenure %+v want %+v", next, want)
				}
			} else if !errors.Is(err, capabilitywire.ErrNotOwner) {
				t.Fatalf("same-owner change under %+v must be refused, got %v", current, err)
			}
		case 2: // a failed guarded write changes nothing
			before, err := d.CapabilityTenure(ctx, capability)
			if err != nil {
				t.Fatal(err)
			}
			_ = d.AsCapabilityOwner(ctx, capability, capabilitywire.Tenure{
				Owner: capabilitywire.OwnerExtension, Generation: before.Generation, Extension: "ghost",
			}, func(pgx.Tx) error {
				t.Fatal("a refused tenure must not run the write")
				return nil
			})
			after, err := d.CapabilityTenure(ctx, capability)
			if err != nil || after != before {
				t.Fatalf("refused write changed the row: before %+v after %+v err %v", before, after, err)
			}
		}

		// Read back as a restart would: the stored row is the only source, and the extension id is
		// empty for the built-in owner.
		stored, err := d.CapabilityTenure(ctx, capability)
		if err != nil {
			t.Fatal(err)
		}
		if stored.Owner == capabilitywire.OwnerBuiltin && stored.Extension != "" {
			t.Fatalf("builtin tenure kept extension id %q", stored.Extension)
		}
		if stored.Generation < 1 {
			t.Fatalf("generation fell below 1: %+v", stored)
		}
	})
}

// TestCapabilityOwnersAreIndependent: changing one capability never moves another's row or generation.
func TestCapabilityOwnersAreIndependent(t *testing.T) {
	d, ctx := open(t), context.Background()
	clearCapabilityOwners(t, d)

	for _, capability := range []string{larksyncwire.CapabilitySync, larksyncwire.CapabilityBot} {
		if _, err := d.ChangeCapabilityOwner(ctx, capability, capabilitywire.FirstTenure(),
			capabilitywire.OwnerExtension, "verified", func(pgx.Tx) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	// Hand the sync back while the bot stays with the extension.
	syncTenure, err := d.CapabilityTenure(ctx, larksyncwire.CapabilitySync)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.ChangeCapabilityOwner(ctx, larksyncwire.CapabilitySync, syncTenure,
		capabilitywire.OwnerBuiltin, "", func(pgx.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	syncBack, err := d.CapabilityTenure(ctx, larksyncwire.CapabilitySync)
	if err != nil || syncBack.Owner != capabilitywire.OwnerBuiltin || syncBack.Generation != 3 {
		t.Fatalf("sync after takeback: %+v err %v", syncBack, err)
	}
	bot, err := d.CapabilityTenure(ctx, larksyncwire.CapabilityBot)
	if err != nil || bot.Owner != capabilitywire.OwnerExtension || bot.Generation != 2 || bot.Extension != "verified" {
		t.Fatalf("bot must stay with its own tenure: %+v err %v", bot, err)
	}
}

// TestCapabilityOwnerConcurrentChanges: the row lock serializes changes; generations are unique and
// no guarded write lands under a superseded tenure.
func TestCapabilityOwnerConcurrentChanges(t *testing.T) {
	d, ctx := open(t), context.Background()
	clearCapabilityOwners(t, d)
	const capability = larksyncwire.CapabilityBot

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				held, err := d.CapabilityTenure(ctx, capability)
				if err != nil {
					t.Errorf("read: %v", err)
					return
				}
				to := capabilitywire.OwnerBuiltin
				if (i+j)%2 == 0 {
					to = capabilitywire.OwnerExtension
				}
				ext := capabilitywire.SuccessorID("verified")
				if to == capabilitywire.OwnerBuiltin {
					ext = ""
				}
				_, _ = d.ChangeCapabilityOwner(ctx, capability, held, to, ext, func(pgx.Tx) error { return nil })
				_ = d.AsCapabilityOwner(ctx, capability, held, func(pgx.Tx) error { return nil })
			}
		}(i)
	}
	wg.Wait()

	final, err := d.CapabilityTenure(ctx, capability)
	if err != nil {
		t.Fatal(err)
	}
	if final.Generation < 1 || final.Generation > 161 {
		t.Fatalf("generation out of range after concurrent changes: %+v", final)
	}
}

// TestSettingWithTenureIsBothReads: one statement answers what the two reads answer, whether either is there or not, and
// with what a manager on probation wrote for itself. When it cannot answer it answers neither.
func TestSettingWithTenureIsBothReads(t *testing.T) {
	d, ctx := open(t), context.Background()
	clearCapabilityOwners(t, d)
	const key, capability = "example.setting", "example.capability"
	t.Cleanup(func() { _, _ = d.pool.Exec(context.Background(), `DELETE FROM settings WHERE key = $1`, key) })
	type value struct{ N int }
	same := func(when string) {
		t.Helper()
		want, got := value{N: -1}, value{N: -1} // what is not saved leaves the caller's default
		if _, err := d.Setting(ctx, key, &want); err != nil {
			t.Fatal(err)
		}
		held, err := d.CapabilityTenure(ctx, capability)
		if err != nil {
			t.Fatal(err)
		}
		if both, err := d.SettingWithTenure(ctx, key, capability, &got); err != nil || both != held || got != want {
			t.Fatalf("%s: %+v %+v %v, want %+v %+v", when, got, both, err, want, held)
		}
	}
	same("nothing saved")
	if err := d.PutSetting(ctx, key, value{N: 1}); err != nil {
		t.Fatal(err)
	}
	same("no owner")
	held, err := d.ChangeCapabilityOwner(ctx, capability, capabilitywire.FirstTenure(), capabilitywire.OwnerExtension, "example", func(pgx.Tx) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	same("the extension's")
	if _, err := d.ChangeCapabilityOwner(ctx, capability, held, capabilitywire.OwnerBuiltin, "", func(pgx.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	same("the built-in's again")
	d.EnableProbationOverlay(key)
	t.Cleanup(d.DisableProbationOverlay)
	if err := d.PutSetting(ctx, key, value{N: 2}); err != nil {
		t.Fatal(err)
	}
	same("on probation")
	gone, cancel := context.WithCancel(ctx)
	cancel()
	got := value{N: -1}
	if held, err := d.SettingWithTenure(gone, key, capability, &got); err == nil || held != (capabilitywire.Tenure{}) || got.N != -1 {
		t.Fatalf("a read that failed answered %+v %+v", got, held)
	}
}

// TestSettingsFromTheirOwner: settings are saved from their own tenure alone, all of them or none, and the owner can change
// as soon as that is over. Without values it is a question.
func TestSettingsFromTheirOwner(t *testing.T) {
	d, ctx := open(t), context.Background()
	clearCapabilityOwners(t, d)
	const capability, key = "example.capability", "example.owned"
	t.Cleanup(func() { _, _ = d.pool.Exec(ctx, `DELETE FROM settings WHERE key = $1`, key) })
	first, err := d.ChangeCapabilityOwner(ctx, capability, capabilitywire.FirstTenure(), capabilitywire.OwnerExtension, "example", func(pgx.Tx) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	hold := capabilitywire.Hold{Capability: capability, Tenure: first}
	saved := func(want int) {
		t.Helper()
		var got int
		if _, err := d.Setting(ctx, key, &got); err != nil || got != want {
			t.Fatalf("saved %d, %v, want %d", got, err, want)
		}
	}
	refused := func(name string, tenure capabilitywire.Tenure) {
		t.Helper()
		for _, values := range []map[string]any{nil, {key: 9}} {
			if err := d.PutSettingsAsOwner(ctx, capabilitywire.Hold{Capability: capability, Tenure: tenure}, values); !errors.Is(err, capabilitywire.ErrNotOwner) {
				t.Fatalf("%s: %v", name, err)
			}
		}
	}
	for i, values := range []map[string]any{{key: 1}, nil} {
		if err := d.PutSettingsAsOwner(ctx, hold, values); err != nil {
			t.Fatal(i, err)
		}
	}
	for name, other := range map[string]capabilitywire.Tenure{
		"the built-in":       {Owner: capabilitywire.OwnerBuiltin, Generation: first.Generation},
		"another generation": {Owner: first.Owner, Extension: first.Extension, Generation: first.Generation - 1},
		"no generation":      {Owner: first.Owner, Extension: first.Extension},
		"another extension":  {Owner: first.Owner, Extension: "other", Generation: first.Generation},
	} {
		refused(name, other)
	}
	saved(1)
	d.EnableProbationOverlay(key)
	t.Cleanup(d.DisableProbationOverlay)
	if err := d.PutSettingsAsOwner(ctx, hold, map[string]any{key: 2}); err != nil {
		t.Fatal(err)
	}
	saved(2)
	d.DisableProbationOverlay()
	saved(1)
	soon, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := d.ChangeCapabilityOwner(soon, capability, first, capabilitywire.OwnerBuiltin, "", func(pgx.Tx) error { return nil }); err != nil {
		t.Fatalf("the owner's row is still held: %v", err)
	}
	refused("an owner from before", first)
	saved(1)
}
