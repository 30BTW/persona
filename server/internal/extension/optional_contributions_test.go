package extension

import (
	"context"
	"testing"
)

// optionalContributionOwner installs the exported-point owner in one of the states a contribution can meet.
func optionalContributionOwner(t *testing.T, r *Registry, state string) *Extension {
	t.Helper()
	if state == "absent" {
		return nil
	}
	edit := func(m map[string]any) {
		m["id"] = "search"
		m["exports"] = map[string]any{"extension_points": []any{map[string]any{
			"id": "sources", "version": 1,
			"schema": map[string]any{"type": "object", "properties": map[string]any{
				"id": map[string]any{"type": "string"}, "title": map[string]any{"type": "string"}}},
		}}}
		if state == "not_ready" {
			m["configuration"] = map[string]any{"type": "object",
				"properties": map[string]any{"endpoint": map[string]any{"type": "string"}},
				"required":   []any{"endpoint"}}
		}
	}
	pv, err := r.Preview(t.Context(), dependencyPackage(t, "search", "1.0.0", nil, edit), "")
	if err != nil {
		t.Fatal(err)
	}
	owner, err := r.Install(t.Context(), pv.ID, pv.Digest, "test")
	if err != nil {
		t.Fatal(err)
	}
	if state == "disabled" {
		if err := r.SetEnabled(t.Context(), "search", false, "test"); err != nil {
			t.Fatal(err)
		}
	}
	return owner
}

func optionalContributionSender(t *testing.T, r *Registry, depends bool, point string) *Extension {
	t.Helper()
	pv, err := r.Preview(t.Context(), dependencyPackage(t, "sender", "1.0.0", nil, func(m map[string]any) {
		if depends {
			m["depends"] = []any{map[string]any{"id": "search"}}
		}
		m["contributes"] = map[string]any{point: []any{map[string]any{"id": "notes", "title": "Notes"}}}
	}), "")
	if err != nil {
		t.Fatal(err)
	}
	p, err := r.Install(t.Context(), pv.ID, pv.Digest, "test")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// TestContributionWithoutDepends: registering at another extension's point is optional. The contributor starts with no
// Missing diagnosis whenever the owner is absent, off, unready, missing the point or rejects the item's schema; only
// when depends names the owner do those same cases block it.
func TestContributionWithoutDepends(t *testing.T) {
	ctx := context.Background()
	states := []string{"absent", "disabled", "not_ready", "no_point", "bad_schema", "ready"}
	for _, depends := range []bool{false, true} {
		for _, state := range states {
			name := "optional"
			if depends {
				name = "depends"
			}
			t.Run(name+"/"+state, func(t *testing.T) {
				r, _, _ := newTestRegistry(t)
				owner := optionalContributionOwner(t, r, state)
				point := "search.sources"
				if state == "no_point" {
					point = "search.nope"
				}
				if state == "bad_schema" {
					// The item does not match the exported schema (no title property allowed).
					pv, err := r.Preview(ctx, dependencyPackage(t, "sender", "1.0.0", nil, func(m map[string]any) {
						if depends {
							m["depends"] = []any{map[string]any{"id": "search"}}
						}
						m["contributes"] = map[string]any{"search.sources": []any{map[string]any{"id": "x", "color": "red"}}}
					}), "")
					if err != nil {
						t.Fatal(err)
					}
					if _, err = r.Install(ctx, pv.ID, pv.Digest, "test"); err != nil {
						t.Fatal(err)
					}
				} else {
					optionalContributionSender(t, r, depends, point)
				}
				sender := r.Get("sender")
				missing := r.Missing(ctx, sender)
				wantBlocked := depends && state != "ready"
				if wantBlocked && len(missing) == 0 {
					t.Fatalf("depends: expected a needs_setup diagnosis, got none")
				}
				if !wantBlocked && len(missing) != 0 {
					t.Fatalf("optional contribution must not block the sender: %v", missing)
				}
				got := r.ContributionsTo("search")
				wantItem := state == "ready"
				if wantItem != (len(got["sources"]) == 1) {
					t.Fatalf("ContributionsTo=%v, want item=%v (depends=%v)", got, wantItem, depends)
				}
				dependents := r.Dependents("search")
				if depends != (len(dependents) == 1) {
					t.Fatalf("Dependents(search)=%v, depends=%v", dependents, depends)
				}
				if owner != nil && state == "ready" && !depends {
					if len(owner.Full.ContributesTo()) != 0 {
						t.Fatalf("owner unexpectedly contributes to others: %v", owner.Full.ContributesTo())
					}
				}
			})
		}
	}
}

// TestOptionalContributionLifecycle: the registration appears once the owner is installed, disappears when it is
// disabled, returns when enabled, and survives the owner's uninstall/reinstall cycle without a depends edge.
func TestOptionalContributionLifecycle(t *testing.T) {
	ctx := context.Background()
	r, _, _ := newTestRegistry(t)
	optionalContributionSender(t, r, false, "search.sources")
	if got := r.ContributionsTo("search"); len(got) != 0 {
		t.Fatal("owner absent: contribution visible:", got)
	}
	optionalContributionOwner(t, r, "ready")
	if got := r.ContributionsTo("search"); len(got["sources"]) != 1 {
		t.Fatal("owner installed:", got)
	}
	if err := r.SetEnabled(ctx, "search", false, "test"); err != nil {
		t.Fatal(err)
	}
	if got := r.ContributionsTo("search"); len(got) != 0 {
		t.Fatal("owner disabled: contribution visible:", got)
	}
	if err := r.SetEnabled(ctx, "search", true, "test"); err != nil {
		t.Fatal(err)
	}
	if got := r.ContributionsTo("search"); len(got["sources"]) != 1 {
		t.Fatal("owner re-enabled:", got)
	}
	if err := r.Uninstall(ctx, "search", false, "test"); err != nil {
		t.Fatal(err)
	}
	if got := r.ContributionsTo("search"); len(got) != 0 {
		t.Fatal("owner uninstalled: contribution visible:", got)
	}
	optionalContributionOwner(t, r, "ready")
	if got := r.ContributionsTo("search"); len(got["sources"]) != 1 {
		t.Fatal("owner reinstalled:", got)
	}
	if ds := r.Dependents("search"); len(ds) != 0 {
		t.Fatal("an optional registration is a dependent edge:", ds)
	}
}

// TestMutualContributionsAreNotCycle: two extensions can contribute to each other's points without depending on each
// other; the dependency graph walks depends only and DependencyOrder must terminate.
func TestMutualContributionsAreNotCycle(t *testing.T) {
	ctx := context.Background()
	r, _, _ := newTestRegistry(t)
	install := func(id, ownPoint, owner, ownerPoint string) {
		t.Helper()
		pv, err := r.Preview(ctx, dependencyPackage(t, id, "1.0.0", nil, func(m map[string]any) {
			m["exports"] = map[string]any{"extension_points": []any{map[string]any{"id": ownPoint, "version": 1}}}
			m["contributes"] = map[string]any{owner + "." + ownerPoint: []any{map[string]any{"id": id + "-item"}}}
		}), "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = r.Install(ctx, pv.ID, pv.Digest, "test"); err != nil {
			t.Fatal(err)
		}
	}
	install("alpha", "pa", "beta", "pb")
	install("beta", "pb", "alpha", "pa")
	if err := r.ValidateDependencyGraph(r.Get("alpha").Full, r.Get("beta").Full); err != nil {
		t.Fatal("mutual registration reported a cycle:", err)
	}
	if cycle := dependencyCycle(r.dependencyGraph(ctx).nodes, "alpha"); len(cycle) != 0 {
		t.Fatal("cycle found:", cycle)
	}
	order := r.DependencyOrder("alpha", "beta")
	if len(order) != 2 {
		t.Fatalf("DependencyOrder did not return both nodes: %d", len(order))
	}
	if got := r.ContributionsTo("beta"); len(got["pb"]) != 1 {
		t.Fatal("alpha's contribution missing from beta:", got)
	}
	if got := r.ContributionsTo("alpha"); len(got["pa"]) != 1 {
		t.Fatal("beta's contribution missing from alpha:", got)
	}
}

// TestCallScopeWithoutTarget: an extensions.call:<id> scope is a permission only; the named target need not be
// installed for the extension to install and be ready.
func TestCallScopeWithoutTarget(t *testing.T) {
	ctx := context.Background()
	r, _, _ := newTestRegistry(t)
	pv, err := r.Preview(ctx, dependencyPackage(t, "caller", "1.0.0", nil, func(m map[string]any) {
		m["permissions"] = map[string]any{"hub": []any{"extensions.call:ghost"}}
	}), "")
	if err != nil {
		t.Fatal(err)
	}
	p, err := r.Install(ctx, pv.ID, pv.Digest, "test")
	if err != nil {
		t.Fatal(err)
	}
	if got := r.Missing(ctx, p); len(got) != 0 {
		t.Fatal("call scope on an absent target blocked the extension:", got)
	}
}
