package ledger

import (
	"context"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestMapModelEarlySkipClearsPreviousSuggestion(t *testing.T) {
	e := makeSyntheticEntry("e-old-suggestion", "Synthetic requirement with a stale destination", entry.SelfReport)
	e.MapSuggestion = &entry.LedgerMapSuggestion{Action: "new", Day: "2026-12-28"}
	st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
	m := &rawMapModel{fn: func(_ context.Context, _ int, _ model.Request, _ mapInput) (string, error) {
		return `{"mappings":[{"entry_id":"e-old-suggestion","action":"attach","is_adhoc_shell":true}]}`, nil
	}}
	if _, err := Map(context.Background(), st, NewState(), MapOptions{
		Model: m, Lang: "en", AsOfDay: "2026-12-29",
	}); err != nil {
		t.Fatalf("Map: %v", err)
	}
	if e.MapSuggestion == nil {
		t.Fatal("early skip left no current suggestion marker; want cleared action with current day")
	}
	if e.MapSuggestion.Action != "" || e.MapSuggestion.Day != "2026-12-29" {
		t.Fatalf("stale suggestion survived early skip: %+v", e.MapSuggestion)
	}
}
