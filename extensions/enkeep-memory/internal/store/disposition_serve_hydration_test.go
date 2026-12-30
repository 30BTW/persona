package store

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestServeSlimReopenHydratesDisposition(t *testing.T) {
	dir := t.TempDir()
	opts := OpenOptions{SlimServeEntries: true}
	st, err := OpenWithOptions(dir, opts)
	if err != nil {
		t.Fatal(err)
	}
	e := &entry.Entry{ID: "entry-a", Facet: entry.Interaction, Type: "correction", Last: "2026-12-30",
		Verdicts: []entry.Verdict{{Mark: "disposition", By: "supervisor", At: "2026-12-30T00:00:00Z",
			Disposition: &entry.DispositionRecord{OpID: "rop-synthetic", Action: "discard", PendingDay: "2026-12-30", At: "2026-12-30T00:00:00Z"}}}}
	st.Replace(&State{Entries: map[string]*entry.Entry{e.ID: e}})
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenWithOptions(dir, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	reopened.Lock()
	got := reopened.S.Entries[e.ID]
	reopened.Unlock()
	if got == nil || got.LatestDisposition() == nil || got.LatestDisposition().OpID != "rop-synthetic" {
		t.Fatalf("disposition did not survive slim reopen: %+v", got)
	}
}
