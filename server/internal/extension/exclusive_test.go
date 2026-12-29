package extension

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func voicePackage(t *testing.T, id string) string {
	dir := t.TempDir()
	writePackage(t, dir, func(m map[string]any) {
		m["id"] = id
		m["runtime"].(map[string]any)["http"] = true
		m["contributes"] = map[string]any{"voice": []any{map[string]any{"id": id, "name": id}}}
	})
	return dir
}

func callManifest(id string) *Manifest {
	return &Manifest{ID: id, Name: id, Version: "1.0.0", Runtime: &Runtime{Command: Command{Path: "personad"}, HTTP: true}, Contributes: map[string]json.RawMessage{"voice": json.RawMessage(`[{"id":"` + id + `"}]`)}}
}

func requireCallConflict(t *testing.T, err error, ids string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), ids) {
		t.Fatalf("expected conflicting IDs %q, got %v", ids, err)
	}
}

func TestExclusiveVoiceInstallation(t *testing.T) {
	ctx := t.Context()
	r, store, _ := newTestRegistry(t)
	a, b := voicePackage(t, "alpha"), voicePackage(t, "beta")
	preview := func(dir string) *Preview {
		p, err := r.Preview(ctx, dir, "")
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	install := func(p *Preview) error {
		_, err := r.Install(ctx, p.ID, p.Digest, "test")
		return err
	}
	first, stale := preview(a), preview(b)
	if err := install(first); err != nil {
		t.Fatal(err)
	}
	_, err := r.Preview(ctx, b, "")
	requireCallConflict(t, err, "alpha, beta")
	if err := install(stale); err == nil || r.Get("beta") != nil {
		t.Fatal("a stale preview installed a second voice provider")
	}
	if _, err := r.AddDev(b, nil, nil); err == nil {
		t.Fatal("development package bypassed exclusivity")
	}
	toggle := func(on bool) error { return r.SetContribution(ctx, "alpha", "voice", "alpha", on, "test") }
	if err := toggle(false); err != nil {
		t.Fatal(err)
	}
	if err := install(preview(b)); err != nil {
		t.Fatal(err)
	}
	if err := toggle(true); err == nil {
		t.Fatal("re-enabled a conflicting contribution")
	}
	if err := r.SetEnabled(ctx, "beta", false, "test"); err != nil {
		t.Fatal(err)
	}
	if err := toggle(true); err != nil {
		t.Fatal(err)
	}
	if err := r.SetEnabled(ctx, "beta", true, "test"); err == nil {
		t.Fatal("re-enabled a conflicting extension")
	}
	if err := r.Uninstall(ctx, "beta", false, "test"); err != nil {
		t.Fatal(err)
	}
	if err := r.SetEnabled(ctx, "alpha", false, "test"); err != nil {
		t.Fatal(err)
	}
	if err := install(preview(b)); err != nil {
		t.Fatal(err)
	}
	old := store.rows["alpha"]
	old.Enabled = true
	store.rows["alpha"] = old
	r = NewRegistry(r.dir, store, rot13{}, 202611100000)
	if err := r.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if r.Get("alpha").Problem != "" || !strings.Contains(r.Get("beta").Problem, "alpha, beta") || !store.rows["beta"].Enabled {
		t.Fatal("retain the previous first receiver among packages and keep both settings")
	}
}

// A hub configuration taken over by the compiled program received calls even
// when the package sorted first. A restart must never change that choice.
func TestExclusiveVoiceExistingReceiver(t *testing.T) {
	ctx := t.Context()
	for _, id := range []string{"alpha-talk", "zeta-talk"} {
		t.Run(id, func(t *testing.T) {
			r, store, _ := newTestRegistry(t)
			pv, err := r.Preview(ctx, voicePackage(t, "market"), "")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.Install(ctx, pv.ID, pv.Digest, "owner"); err != nil {
				t.Fatal(err)
			}
			// A previous handoff must not outrank the current configuration.
			if id == "zeta-talk" {
				row := store.rows["market"]
				row.Origin, row.MarketKey = MarketOrigin("catalog", row.ID), Official.SigningKey
				row.BuiltinPredecessor = true
				store.rows[row.ID] = row
			}
			restart := func() {
				t.Helper()
				r = NewRegistry(r.dir, store, rot13{}, 202611100000)
				if err := r.AddBuiltin(callManifest(id), "", true); err != nil {
					t.Fatal(err)
				}
				if err := r.Load(ctx); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				restart()
				owner, other := r.Get(id), r.Get("market")
				if !owner.Record.Enabled || owner.Problem != "" || !strings.Contains(other.Problem, id) || !strings.Contains(other.Problem, "market") || !store.rows["market"].Enabled {
					t.Fatalf("lost the incumbent or changed consent: owner=%q, other=%q", owner.Problem, other.Problem)
				}
			}
			if err := r.SetEnabled(ctx, id, false, "owner"); err != nil {
				t.Fatal(err)
			}
			restart()
			if p := r.Get("market"); r.Get(id).Record.Enabled || !p.Record.Enabled || p.Problem != "" {
				t.Fatal("previously enabled package did not recover")
			}
			requireCallConflict(t, r.SetEnabled(ctx, id, true, "owner"), strings.Join(sortedKeys(r.extensions), ", "))
		})
	}
}

type voiceWriteStore struct {
	*memStore
	fail bool
}

func (s *voiceWriteStore) PutExtension(ctx context.Context, r Record) error {
	if s.fail {
		return errors.New("write interrupted")
	}
	return s.memStore.PutExtension(ctx, r)
}

func TestExclusiveVoiceLifecycle(t *testing.T) {
	ctx := t.Context()
	rapid.Check(t, func(rt *rapid.T) {
		store := &voiceWriteStore{memStore: newMemStore()}
		ids := []string{"alpha", "beta", "gamma"}
		restart := func(reverse bool) *Registry {
			r := NewRegistry(t.TempDir(), store, rot13{}, 202611100000)
			for i := range ids {
				if reverse {
					i = len(ids) - 1 - i
				}
				id := ids[i]
				m := callManifest(id)
				if err := r.AddBuiltin(m, "", false); err != nil {
					rt.Fatal(err)
				}
			}
			if err := r.Load(ctx); err != nil {
				rt.Fatal(err)
			}
			return r
		}
		r := restart(false)
		type state struct{ on, disabled bool }
		model := map[string]state{}
		for _, step := range rapid.SliceOfN(rapid.IntRange(0, 20), 4, 22).Draw(rt, "changes") {
			id, op := ids[step%3], step/3
			old := model[id]
			next := old
			store.fail = op == 5
			switch op {
			case 0, 1, 5:
				next.on = op != 0
			case 2, 3:
				next.disabled = op == 2
			case 4:
				r = restart(rapid.Bool().Draw(rt, "reverse"))
			case 6:
				delete(store.rows, id)
				next = state{}
				r = restart(true)
			}
			if old != next && op != 6 {
				conflict := false
				for other, x := range model {
					if other != id && x.on && !x.disabled && next.on && !next.disabled {
						conflict = true
					}
				}
				var err error
				if old.on != next.on {
					err = r.SetEnabled(ctx, id, next.on, "test")
				} else {
					err = r.SetContribution(ctx, id, "voice", id, !next.disabled, "test")
				}
				if (err != nil) != (conflict || store.fail) {
					rt.Fatalf("step %d, conflict %v, write failure %v: %v", step, conflict, store.fail, err)
				}
				if err != nil {
					next = old
				}
			}
			model[id] = next
			count := 0
			for _, p := range r.Snapshots() {
				x := model[p.Record.ID]
				if p.Record.Enabled != x.on || (len(p.Manifest.Items("voice")) == 0) != x.disabled || p.Problem != "" {
					rt.Fatalf("lost switch for %s after %d: %v", p.Record.ID, step, p.Problem)
				}
				if p.Record.Enabled && len(p.Manifest.Items("voice")) > 0 {
					count++
				}
			}
			if count > 1 {
				rt.Fatal("multiple active providers")
			}
		}
	})
}

func TestExclusiveVoiceBatch(t *testing.T) {
	ctx := t.Context()
	r, _, _ := newTestRegistry(t)
	for _, id := range []string{"first", "second"} {
		if err := r.AddStandardBuiltin(callManifest(id), false, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Load(ctx); err != nil {
		t.Fatal(err)
	}
	rows, _, epochs := r.CatalogSnapshots()
	var approved BuiltinSwitches
	for _, p := range rows {
		approved.Capture(p.Record, epochs[p.Record.ID])
	}
	err := r.ReplaceBuiltinSwitches(ctx, approved, map[string]bool{"first": true, "second": true}, "owner", func(Store, []Record, []Record) error {
		t.Fatal("conflicting batch reached the store")
		return nil
	})
	requireCallConflict(t, err, "first, second")
}

func TestExclusiveVoiceRollback(t *testing.T) {
	ctx := t.Context()
	r, _, _ := newTestRegistry(t)
	pv, err := r.Preview(ctx, voicePackage(t, "alpha"), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.Install(ctx, pv.ID, pv.Digest, "owner"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writePackage(t, dir, func(m map[string]any) { m["id"] = "alpha"; m["version"] = "2.0.0" })
	next, err := r.Preview(ctx, dir, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.Upgrade(ctx, "alpha", next.ID, next.Digest, "owner"); err != nil {
		t.Fatal(err)
	}
	if err = r.AddBuiltin(callManifest("beta"), "", true); err != nil {
		t.Fatal(err)
	}
	_, err = r.Rollback(ctx, "alpha", "owner")
	requireCallConflict(t, err, "alpha, beta")
	if r.Get("alpha").Record.Version != "2.0.0" {
		t.Fatal("rollback changed the installation")
	}
}

func TestExclusiveVoiceUninstall(t *testing.T) {
	ctx := t.Context()
	r, _, _ := newTestRegistry(t)
	if err := r.AddBuiltin(callManifest("example-notes"), "", true); err != nil {
		t.Fatal(err)
	}
	r.Yields("example-notes")
	dir := t.TempDir()
	writePackage(t, dir, nil)
	pv, err := r.Preview(ctx, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.Install(ctx, pv.ID, pv.Digest, "owner"); err != nil {
		t.Fatal(err)
	}
	if err = r.AddBuiltin(callManifest("beta"), "", true); err != nil {
		t.Fatal(err)
	}
	requireCallConflict(t, r.Uninstall(ctx, "example-notes", true, "owner"), "beta, example-notes")
	if r.Get("example-notes").Record.Source != SourceInstalled {
		t.Fatal("removed the package before checking its replacement")
	}
}

func TestExclusiveVoiceBuiltinRollback(t *testing.T) {
	ctx := t.Context()
	r, _, before, preview := builtinHandoffFixture(t, true)
	before.Contributes["voice"] = callManifest(before.ID).Contributes["voice"]
	pv, err := preview()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.UpgradePlan(ctx, before.ID, pv.ID, pv.Digest, nil, "owner"); err != nil {
		t.Fatal(err)
	}
	if err = r.AddBuiltin(callManifest("beta"), "", true); err != nil {
		t.Fatal(err)
	}
	_, err = r.Rollback(ctx, before.ID, "owner")
	requireCallConflict(t, err, "beta, old-example")
}

func TestExclusiveVoiceBuiltinApproval(t *testing.T) {
	ctx := t.Context()
	old, store, _ := newTestRegistry(t)
	first := callManifest("alpha")
	delete(first.Contributes, "voice")
	if err := old.AddBuiltin(first, "", false); err != nil {
		t.Fatal(err)
	}
	if err := old.SetEnabled(ctx, first.ID, true, "owner"); err != nil {
		t.Fatal(err)
	}
	r := NewRegistry(old.dir, store, rot13{}, 202611100000)
	upgrade := callManifest("alpha")
	upgrade.Version = "2.0.0"
	upgrade.Permissions.Network = []string{"service.example.com"}
	if err := r.AddStandardBuiltin(upgrade, false, nil); err != nil {
		t.Fatal(err)
	}
	if err := r.AddBuiltin(callManifest("beta"), "", true); err != nil {
		t.Fatal(err)
	}
	if err := r.Load(ctx); err != nil {
		t.Fatal(err)
	}
	requireCallConflict(t, r.ApproveBuiltinUpgrade(ctx, first.ID, Digest(upgrade), "owner"), "alpha, beta")
	if r.Get(first.ID).PendingBuiltin == nil {
		t.Fatal("applied a conflicting upgrade")
	}
}
