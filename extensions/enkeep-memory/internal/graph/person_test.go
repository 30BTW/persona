package graph

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestPersonGraphValidatesSeedsMentionsAndLegacyNodes(t *testing.T) {
	b := newBuilder(t)
	for _, name := range []string{" ", "TLS Handshake", "Example Storage Cluster", "Review account settings",
		"Follow up on " + strings.Repeat("an example task ", 4), "Alert Bot"} {
		if id := b.Seed("person", "people/example", name, nil); id != "" {
			t.Errorf("seeded invalid person %q", name)
		}
		if id, ok := b.Resolve(name, "person", "", nil); ok || id != "" {
			t.Errorf("resolved invalid person %q", name)
		}
	}
	if id := b.Seed("person", "people/mail-notifications@example.com", "Alice Chen", nil); id != "" {
		t.Fatal("seeded a shared mailbox under a human name")
	}
	valid := b.Seed("person", "people/example", "Alys Chen", nil)
	legacy := b.newNode("person", "Example Storage Cluster", "active")
	if b.ExcludeInvalidPeople() != 1 || b.G.Nodes[legacy].Status != "not_entity" ||
		b.G.Nodes[valid].Status != "active" || b.ExcludeInvalidPeople() != 0 {
		t.Fatal("graph maintenance should retain the legacy node and exclude it from the live graph")
	}
	if _, ok := b.Resolve("Example Storage Cluster", "person", legacy, nil); ok {
		t.Fatal("a known graph ID bypassed person validation")
	}
}

func TestPersonGraphKeepsDistinctAccountReferencesSeparate(t *testing.T) {
	b := newBuilder(t)
	a := b.Seed("person", "people/unique-1", "Alice Chen", []string{"Alys Chen"})
	c := b.Seed("person", "people/unique-2", "Alys Chen", nil)
	homograph := b.Seed("person", "people/unique-3", "Alice Chen", nil)
	if a == "" || c == "" || homograph == "" || a == c || a == homograph || c == homograph {
		t.Fatal("similar or identical names should not share a node when account IDs differ")
	}
	if got := b.Seed("person", "people/unique-1", "Alice Chen", nil); got != a {
		t.Fatal("the original account should resolve to its existing node")
	}
	if len(b.SameNameCandidates()) != 0 || len(tier2Candidates(b.G)) != 0 {
		t.Fatal("distinct accounts should not become name or alias merge candidates")
	}
	if err := b.Merge(c, a, "name-match"); err == nil {
		t.Fatal("the merge writer should reject a stale or name-only candidate")
	}
	unreferenced := b.newNode("person", "Alice", "candidate")
	if err := b.Merge(a, unreferenced, "same-account-alias"); err != nil {
		t.Fatal(err)
	}
	if err := b.Merge(c, unreferenced, "name-match"); err == nil {
		t.Fatal("a root with an anchored child should retain the account protection")
	}
	st := &store.State{Graph: b.G, PersonMerges: []entry.PersonMerge{
		{ID: "confirmed", Persons: []string{"person:unique-1", "person:unique-2"}},
	}}
	if err := b.Unmerge(a); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveAndMergeAt(context.Background(), st, nil, b.Today); err != nil {
		t.Fatal(err)
	}
	if b.G.Resolve(a) != b.G.Resolve(c) || b.G.Resolve(homograph) == b.G.Resolve(a) {
		t.Fatal("only the explicitly confirmed group should be merged")
	}
}
