package curate

import (
	"context"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestLegacyPersonExclusionIsReviewableAndUndoable(t *testing.T) {
	c, _ := newCurator(t, nil, "review")
	c.Src = nil
	ctx := context.Background()
	const who = "person:account-1"
	target := "people/account-1"
	c.St.S.Contacts[who] = &entry.Contact{
		Person: who, Name: "Alice Chen", Score: 9, Manual: people.Added,
		Ties: map[string]int{people.TieDM: 3}, PortraitTier: entry.PortraitTierFocus,
	}
	p := c.propose("not_a_person", "Legacy candidate", "", target, Change{
		Update: &wire.KBUpdateParams{Kind: "people", ID: "account-1"},
	}, nil, nil, legacyPersonExclusionNeeds)
	p.Shown = "2026-10-01"
	id := p.ID
	rows := []wire.KBEntry{{ID: "account-1", Name: "Alice Chen"}}
	c.releasePersonExclusions(rows)
	c.releasePersonExclusions(rows)
	p = c.St.S.Proposal(id)
	if p.Status != "pending" || p.Needs != "" || p.Shown != "" || len(c.St.S.Proposals) != 1 {
		t.Fatalf("legacy proposal did not reopen in place: %+v", p)
	}
	if BatchExcludedReason(p) == "" || c.St.S.Contacts[who].FocusExclusion != "" {
		t.Fatal("the exclusion requires individual review")
	}
	if _, err := c.Decide(ctx, id, "accept", ""); err != nil {
		t.Fatal(err)
	}
	p = c.St.S.Proposal(id)
	ct := c.St.S.Contacts[who]
	if p.Status != "accepted" || p.ApplyLog == "" || ct.FocusExclusion != p.ApplyLog {
		t.Fatalf("local exclusion not recorded: proposal=%+v contact=%+v", p, ct)
	}
	if c.St.S.Contacts[who].Ties[people.TieDM] != 3 || people.FocusScore(ct, c.today()) != 0 ||
		len(people.FocusRoster(c.St.S.Contacts, 25, c.today())) != 0 {
		t.Fatal("reviewed exclusion should remove the seat and preserve interaction history")
	}
	reloaded, err := store.Open(c.St.Dir)
	if err != nil {
		t.Fatal(err)
	}
	c.St = reloaded
	if err := c.Undo(ctx, p.ApplyLog); err != nil {
		t.Fatal(err)
	}
	ct = c.St.S.Contacts[who]
	if c.St.S.Proposal(id).Status != "undone" || ct.FocusExclusion != "" || ct.Manual != people.Added ||
		!entry.IsFocusContact(ct) || ct.Ties[people.TieDM] != 3 {
		t.Fatalf("undo did not restore the score and existing focus choice: %+v", ct)
	}
}
