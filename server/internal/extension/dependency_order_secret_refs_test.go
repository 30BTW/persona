package extension

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"pgregory.net/rapid"
)

func writeSecretExtPackage(dir, id string, deps []Dependency, schemes []string, secretNames []string) error {
	contributes := map[string]any{
		"providers": []any{map[string]any{"id": id + "-p", "name": id, "base_url": "https://provider.example.com"}},
	}
	m := map[string]any{
		"manifest_version": 1,
		"id":               id,
		"name":             id,
		"version":          "1.0.0",
		"contributes":      contributes,
	}
	if len(deps) > 0 {
		m["depends"] = deps
	}
	if len(schemes) > 0 {
		m["engines"] = map[string]any{"extension_protocol": 1}
		m["runtime"] = map[string]any{"command": "run.sh"}
		m["activation_events"] = []string{"on_startup"}
		contributes["secret_providers"] = []any{
			map[string]any{"id": id + "-vault", "name": id + " Vault", "schemes": schemes},
		}
		if err := os.WriteFile(filepath.Join(dir, "run.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
			return err
		}
	}
	if len(secretNames) > 0 {
		var specs []any
		for _, name := range secretNames {
			specs = append(specs, map[string]any{"name": name, "title": name})
		}
		m["secrets"] = specs
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, ManifestFile), raw, 0o644)
}

func installSecretExt(ctx context.Context, r *Registry, pkgBase, id string, deps []Dependency, schemes []string, secretNames []string) error {
	dir := filepath.Join(pkgBase, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := writeSecretExtPackage(dir, id, deps, schemes, secretNames); err != nil {
		return err
	}
	pv, err := r.Preview(ctx, "dir:"+dir, "")
	if err != nil {
		return err
	}
	_, err = r.Install(ctx, pv.ID, pv.Digest, "test")
	return err
}

func orderIDs(entries []*Extension) []string {
	out := make([]string, len(entries))
	for i, p := range entries {
		out[i] = p.Record.ID
	}
	return out
}

func indexOf(list []string, target string) int {
	for i, v := range list {
		if v == target {
			return i
		}
	}
	return -1
}

func TestDependencyOrderPlacesSecretProvidersBeforeReferenceHolders(t *testing.T) {
	ctx := t.Context()
	r, store, _ := newTestRegistry(t)
	pkgBase := t.TempDir()

	// Provider ID "z-vault" sorts AFTER consumer "alpha-app" and its dependent "beta-ui".
	if err := installSecretExt(ctx, r, pkgBase, "z-vault", nil, []string{"vlt"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := installSecretExt(ctx, r, pkgBase, "alpha-app", nil, nil, []string{"token"}); err != nil {
		t.Fatal(err)
	}
	if err := installSecretExt(ctx, r, pkgBase, "beta-ui", []Dependency{{ID: "alpha-app"}}, nil, nil); err != nil {
		t.Fatal(err)
	}

	if err := r.SetSecretReference(ctx, "alpha-app", "token", "vlt://team/app/token", "test"); err != nil {
		t.Fatal(err)
	}

	t.Run("immediately_after_set_secret_reference", func(t *testing.T) {
		if holders := r.ReferenceHolders([]string{"vlt"}); !slices.Equal(holders, []string{"alpha-app"}) {
			t.Fatalf("ReferenceHolders = %v, want [alpha-app]", holders)
		}
		all := orderIDs(r.DependencyOrder())
		if indexOf(all, "z-vault") < 0 || indexOf(all, "alpha-app") < 0 || indexOf(all, "beta-ui") < 0 {
			t.Fatalf("DependencyOrder() missing nodes: %v", all)
		}
		if indexOf(all, "z-vault") > indexOf(all, "alpha-app") {
			t.Fatalf("DependencyOrder() placed consumer before secret provider: %v", all)
		}
		if indexOf(all, "alpha-app") > indexOf(all, "beta-ui") {
			t.Fatalf("DependencyOrder() placed dependent before dependency: %v", all)
		}
		want := []string{"z-vault", "alpha-app", "beta-ui"}
		if got := orderIDs(r.DependencyOrder("z-vault")); !slices.Equal(got, want) {
			t.Fatalf("DependencyOrder(z-vault) = %v, want %v", got, want)
		}
	})

	t.Run("after_secrets_read_provider_still_precedes_holder", func(t *testing.T) {
		if _, err := r.Secrets(ctx, "alpha-app"); err != nil {
			t.Fatal(err)
		}
		all := orderIDs(r.DependencyOrder())
		if indexOf(all, "z-vault") > indexOf(all, "alpha-app") {
			t.Fatalf("DependencyOrder() after Secrets() placed consumer before secret provider: %v", all)
		}
		want := []string{"z-vault", "alpha-app", "beta-ui"}
		if got := orderIDs(r.DependencyOrder("z-vault")); !slices.Equal(got, want) {
			t.Fatalf("DependencyOrder(z-vault) after Secrets() = %v, want %v", got, want)
		}
	})

	t.Run("after_cold_start_load_before_any_secrets_read", func(t *testing.T) {
		r2 := NewRegistry(r.dir, store, rot13{}, 202611100000)
		if err := r2.Load(ctx); err != nil {
			t.Fatal(err)
		}
		if holders := r2.ReferenceHolders([]string{"vlt"}); !slices.Equal(holders, []string{"alpha-app"}) {
			t.Fatalf("cold-start ReferenceHolders = %v, want [alpha-app]", holders)
		}
		all := orderIDs(r2.DependencyOrder())
		if indexOf(all, "z-vault") > indexOf(all, "alpha-app") {
			t.Fatalf("cold-start DependencyOrder() placed consumer before secret provider: %v", all)
		}
		want := []string{"z-vault", "alpha-app", "beta-ui"}
		if got := orderIDs(r2.DependencyOrder("z-vault")); !slices.Equal(got, want) {
			t.Fatalf("cold-start DependencyOrder(z-vault) = %v, want %v", got, want)
		}
	})

	t.Run("plain_secret_and_delete_secret_clear_reference_index", func(t *testing.T) {
		if err := r.SetSecret(ctx, "alpha-app", "token", "plain-value", "test"); err != nil {
			t.Fatal(err)
		}
		if holders := r.ReferenceHolders([]string{"vlt"}); len(holders) != 0 {
			t.Fatalf("ReferenceHolders after replacing ref with plain value = %v, want empty", holders)
		}
		if err := r.SetSecretReference(ctx, "alpha-app", "token", "vlt://team/app/token", "test"); err != nil {
			t.Fatal(err)
		}
		if err := r.DeleteSecret(ctx, "alpha-app", "token", "test"); err != nil {
			t.Fatal(err)
		}
		if holders := r.ReferenceHolders([]string{"vlt"}); len(holders) != 0 {
			t.Fatalf("ReferenceHolders after DeleteSecret = %v, want empty", holders)
		}
	})

	t.Run("uninstall_clears_reference_index_and_does_not_leak_to_reinstall", func(t *testing.T) {
		if err := r.SetSecretReference(ctx, "alpha-app", "token", "vlt://team/app/token", "test"); err != nil {
			t.Fatal(err)
		}
		if err := r.Uninstall(ctx, "alpha-app", true, "test"); err != nil {
			t.Fatal(err)
		}
		if holders := r.ReferenceHolders([]string{"vlt"}); len(holders) != 0 {
			t.Fatalf("ReferenceHolders after Uninstall = %v, want empty", holders)
		}
		if err := installSecretExt(ctx, r, t.TempDir(), "alpha-app", nil, nil, []string{"token"}); err != nil {
			t.Fatal(err)
		}
		if holders := r.ReferenceHolders([]string{"vlt"}); len(holders) != 0 {
			t.Fatalf("ReferenceHolders after fresh reinstall = %v, want empty", holders)
		}
	})
}

func TestDependencyOrderChainedSecretProviders(t *testing.T) {
	ctx := t.Context()
	r, _, _ := newTestRegistry(t)
	pkgBase := t.TempDir()

	// Chain: a-app -> vlt:// (m-vault) -> rt:// (z-root), reverse alphabetical order.
	if err := installSecretExt(ctx, r, pkgBase, "z-root", nil, []string{"rt"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := installSecretExt(ctx, r, pkgBase, "m-vault", nil, []string{"vlt"}, []string{"root_key"}); err != nil {
		t.Fatal(err)
	}
	if err := installSecretExt(ctx, r, pkgBase, "a-app", nil, nil, []string{"app_key"}); err != nil {
		t.Fatal(err)
	}
	if err := r.SetSecretReference(ctx, "m-vault", "root_key", "rt://root/key", "test"); err != nil {
		t.Fatal(err)
	}
	if err := r.SetSecretReference(ctx, "a-app", "app_key", "vlt://app/key", "test"); err != nil {
		t.Fatal(err)
	}

	want := []string{"z-root", "m-vault", "a-app"}
	if got := orderIDs(r.DependencyOrder()); !slices.Equal(got, want) {
		t.Fatalf("DependencyOrder() = %v, want %v", got, want)
	}
	if got := orderIDs(r.DependencyOrder("z-root")); !slices.Equal(got, want) {
		t.Fatalf("DependencyOrder(z-root) = %v, want %v", got, want)
	}
}

func TestDependencyOrderSecretProviderTopologicalProperty(t *testing.T) {
	ctx := t.Context()
	parentTmp := t.TempDir()
	runIdx := 0

	rapid.Check(t, func(rt *rapid.T) {
		runIdx++
		n := rapid.IntRange(3, 6).Draw(rt, "nodes")
		// Assign IDs in reverse topological rank order so higher-rank consumers sort alphabetically before
		// lower-rank providers, exercising the bug directly.
		ids := make([]string, n)
		schemes := make([]string, n)
		for rank := 0; rank < n; rank++ {
			letter := byte('z' - rank)
			ids[rank] = fmt.Sprintf("%c-ext-%d", letter, rank)
			schemes[rank] = fmt.Sprintf("sc%d", rank)
		}

		// Each node i may depend on or hold secret references to lower-ranked nodes j < i (guaranteed DAG).
		type nodeSpec struct {
			id      string
			scheme  string
			deps    []Dependency
			refFrom []int // indices j < i whose scheme this node references
		}
		specs := make([]nodeSpec, n)
		for i := 0; i < n; i++ {
			sp := nodeSpec{id: ids[i]}
			if rapid.Bool().Draw(rt, fmt.Sprintf("provider_%d", i)) {
				sp.scheme = schemes[i]
			}
			for j := 0; j < i; j++ {
				edge := rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("edge_%d_%d", i, j))
				if edge == 1 {
					sp.deps = append(sp.deps, Dependency{ID: ids[j]})
				} else if edge == 2 && specs[j].scheme != "" {
					sp.refFrom = append(sp.refFrom, j)
				}
			}
			specs[i] = sp
		}

		runDir := filepath.Join(parentTmp, fmt.Sprintf("run-%d", runIdx))
		regDir := filepath.Join(runDir, "reg")
		pkgDir := filepath.Join(runDir, "pkg")
		store := newMemStore()
		r := NewRegistry(regDir, store, rot13{}, 202611100000)

		for _, sp := range specs {
			var provSchemes []string
			if sp.scheme != "" {
				provSchemes = []string{sp.scheme}
			}
			var secretNames []string
			for k := range sp.refFrom {
				secretNames = append(secretNames, fmt.Sprintf("sec_%d", k))
			}
			if err := installSecretExt(ctx, r, pkgDir, sp.id, sp.deps, provSchemes, secretNames); err != nil {
				rt.Fatal(err)
			}
		}
		for _, sp := range specs {
			for k, targetIdx := range sp.refFrom {
				ref := fmt.Sprintf("%s://vault/item/%d", specs[targetIdx].scheme, k)
				if err := r.SetSecretReference(ctx, sp.id, fmt.Sprintf("sec_%d", k), ref, "test"); err != nil {
					rt.Fatal(err)
				}
			}
		}

		// Reload into a fresh registry to verify cold-start Load indexing as well as ordering.
		rLoaded := NewRegistry(regDir, store, rot13{}, 202611100000)
		if err := rLoaded.Load(ctx); err != nil {
			rt.Fatal(err)
		}

		checkOrder := func(label string, list []*Extension) {
			pos := make(map[string]int, len(list))
			for i, p := range list {
				pos[p.Record.ID] = i
			}
			for _, sp := range specs {
				uPos, uOK := pos[sp.id]
				if !uOK {
					continue
				}
				for _, dep := range sp.deps {
					if vPos, vOK := pos[dep.ID]; vOK && vPos >= uPos {
						rt.Fatalf("%s: dependency %s (pos %d) must precede %s (pos %d); order=%v",
							label, dep.ID, vPos, sp.id, uPos, orderIDs(list))
					}
				}
				for _, targetIdx := range sp.refFrom {
					provID := specs[targetIdx].id
					if vPos, vOK := pos[provID]; vOK && vPos >= uPos {
						rt.Fatalf("%s: secret provider %s (pos %d) must precede holder %s (pos %d); order=%v",
							label, provID, vPos, sp.id, uPos, orderIDs(list))
					}
				}
			}
		}

		all := rLoaded.DependencyOrder()
		if len(all) != n {
			rt.Fatalf("DependencyOrder() len = %d, want %d", len(all), n)
		}
		checkOrder("all", all)

		seedIdx := rapid.IntRange(0, n-1).Draw(rt, "seed")
		seedID := specs[seedIdx].id
		affected := rLoaded.DependencyOrder(seedID)
		checkOrder("seeded("+seedID+")", affected)

		// Compute expected transitive closure of dependents from seedID over both Depends and secret references.
		expected := map[string]bool{seedID: true}
		for changed := true; changed; {
			changed = false
			for _, sp := range specs {
				if expected[sp.id] {
					continue
				}
				for _, dep := range sp.deps {
					if expected[dep.ID] {
						expected[sp.id] = true
						changed = true
					}
				}
				for _, targetIdx := range sp.refFrom {
					if expected[specs[targetIdx].id] {
						expected[sp.id] = true
						changed = true
					}
				}
			}
		}
		gotSet := map[string]bool{}
		for _, p := range affected {
			gotSet[p.Record.ID] = true
		}
		if len(gotSet) != len(expected) {
			rt.Fatalf("seeded(%s) set = %v, want %v", seedID, orderIDs(affected), expected)
		}
		for id := range expected {
			if !gotSet[id] {
				rt.Fatalf("seeded(%s) missing transitive dependent %s: got %v", seedID, id, orderIDs(affected))
			}
		}
	})
}
