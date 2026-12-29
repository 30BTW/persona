package curate

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestOwnEditColdEntryPreservesColdDigestBodies(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	const (
		entryID   = "e-synthetic-cold"
		digestKey = "chats/synthetic@2026-10-01"
	)
	st.Lock()
	st.S.ActiveDays = []string{"2026-11-30"}
	st.S.Entries[entryID] = &entry.Entry{
		ID: entryID, Facet: entry.Judgement, Grain: entry.Action, Status: entry.Dormant,
		Text: "synthetic cold entry", Origin: entry.Behavior,
		First: "2026-09-01", Last: "2026-09-01", Updated: "2026-09-01T00:00:00Z",
	}
	st.S.Digests[digestKey] = &store.Digest{
		Chat: "chats/synthetic", Day: "2026-10-01", Key: "digest-synthetic",
		Points: []store.Point{{Text: "synthetic digest point"}},
		Items:  []string{"synthetic digest item"},
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if err := st.Retier("2026-11-30"); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if got := st.LastRetier(); got == nil || got.DigestBodies != 1 {
		st.Unlock()
		t.Fatalf("initial retier report = %+v, want one digest body", got)
	}
	if _, err := st.MigrateToSplit(store.SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	lazy, err := store.OpenWithOptions(dir, store.OpenOptions{LazyLedgers: true})
	if err != nil {
		t.Fatal(err)
	}
	defer lazy.Close()
	if lazy.LedgerLoaded(store.LedgerDomainDigests) {
		t.Fatal("digest ledger is loaded before the cold edit; test does not cover the lazy stub state")
	}

	c := &Curator{
		St: lazy, Cfg: Defaults(), Loc: time.UTC,
		Now: func() time.Time { return time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC) },
	}
	if _, err := c.Own(entryID, ActEdit, "synthetic user edit text"); err != nil {
		t.Fatalf("Own edit on cold entry: %v", err)
	}

	full, err := store.Load(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	d := full.Digests[digestKey]
	if d == nil {
		t.Fatalf("digest %q is missing after the cold edit", digestKey)
	}
	if len(d.Points) != 1 || d.Points[0].Text != "synthetic digest point" {
		t.Fatalf("digest points were lost after the cold edit: %+v", d.Points)
	}
	if len(d.Items) != 1 || d.Items[0] != "synthetic digest item" {
		t.Fatalf("digest items were lost after the cold edit: %+v", d.Items)
	}
}
