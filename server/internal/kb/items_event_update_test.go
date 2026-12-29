package kb

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// A connector that re-emits an event under the same kind, id, title and start (a calendar sync does every round)
// must still persist changed end_at, where and url fields, and a changed where must ask for a fresh tag result.
func TestIngestItemsUpdatesChangedEventMetadata(t *testing.T) {
	ctx := context.Background()
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &Engine{Store: store}
	at := time.Date(2026, 12, 30, 1, 0, 0, 0, time.UTC)
	tagged := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	base := kbwire.Item{
		Kind: KindEvent, ID: "e1", Title: "Standup", At: at,
		EndAt: at.Add(30 * time.Minute), Where: "Work", URL: "https://calendar.example/e1",
		TaggedAt: tagged,
	}
	if res, err := eng.IngestItems(ctx, "larkx", []kbwire.Item{base}); err != nil || res != (ingestItemsResult{Written: 1}) {
		t.Fatalf("first ingest = %+v, %v; want {Written:1}", res, err)
	}
	if res, err := eng.IngestItems(ctx, "larkx", []kbwire.Item{base}); err != nil || res != (ingestItemsResult{Skipped: 1}) {
		t.Fatalf("unchanged re-ingest = %+v, %v; want {Skipped:1}", res, err)
	}

	extended := base
	extended.EndAt = at.Add(90 * time.Minute)
	if res, err := eng.IngestItems(ctx, "larkx", []kbwire.Item{extended}); err != nil || res != (ingestItemsResult{Updated: 1}) {
		t.Fatalf("extended end_at ingest = %+v, %v; want {Updated:1}", res, err)
	}
	stored, ok := store.Item(KindEvent, "e1")
	if !ok || !stored.EndAt.Equal(extended.EndAt) || !stored.TaggedAt.Equal(tagged) {
		t.Fatalf("extended event = %+v, ok=%v; want end_at %v and kept TaggedAt %v", stored, ok, extended.EndAt, tagged)
	}

	linked := extended
	linked.URL = "https://calendar.example/e1?moved"
	if res, err := eng.IngestItems(ctx, "larkx", []kbwire.Item{linked}); err != nil || res != (ingestItemsResult{Updated: 1}) {
		t.Fatalf("changed url ingest = %+v, %v; want {Updated:1}", res, err)
	}
	stored, ok = store.Item(KindEvent, "e1")
	if !ok || stored.URL != linked.URL || !stored.TaggedAt.Equal(tagged) {
		t.Fatalf("changed url event = %+v, ok=%v; want url %q and kept TaggedAt %v", stored, ok, linked.URL, tagged)
	}

	moved := linked
	moved.Where = "Team"
	if res, err := eng.IngestItems(ctx, "larkx", []kbwire.Item{moved}); err != nil || res != (ingestItemsResult{Updated: 1}) {
		t.Fatalf("changed where ingest = %+v, %v; want {Updated:1}", res, err)
	}
	stored, ok = store.Item(KindEvent, "e1")
	if !ok || stored.Where != moved.Where || !stored.TaggedAt.IsZero() {
		t.Fatalf("changed where event = %+v, ok=%v; want where %q and cleared TaggedAt", stored, ok, moved.Where)
	}
	if res, err := eng.IngestItems(ctx, "larkx", []kbwire.Item{moved}); err != nil || res != (ingestItemsResult{Skipped: 1}) {
		t.Fatalf("unchanged final re-ingest = %+v, %v; want {Skipped:1}", res, err)
	}
}
