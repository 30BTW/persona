package knowledge

import (
	"encoding/json"
	"strings"
	"testing"

	memorypurge "github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
)

func TestPendingDeleteKeepsKBOpen(t *testing.T) {
	c, _, store, _ := newSourceEventHarness(t)
	if _, err := c.Get(t.Context()); err != nil {
		t.Fatal(err)
	}
	// No engine is configured. The owner deletes one connector's archive and the local step fails (disk, readback, crash).
	i, err := memorypurge.Accept(t.Context(), store, "", assistantwire.PurgeSelector{Source: "example-a"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := memorypurge.Failed(t.Context(), store, i.Tombstone); err != nil {
		t.Fatal(err)
	}
	_, err = c.Get(t.Context())
	t.Logf("KB open while an unrelated connector's deletion is pending: %v", err)
	if err != nil {
		t.Error("every KB read, kb_search included, is refused")
	}
}

func TestPurgeSearchOnlyHidesSelectedSource(t *testing.T) {
	c, e, store, _ := newSourceEventHarness(t)
	ctx := t.Context()
	for _, name := range []string{"selected", "other"} {
		if err := e.Store.PutItem(&kb.Item{ID: name, Kind: kb.KindDoc, Source: name, Title: "orchard " + name, Content: "orchard notes"}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want int) {
		t.Helper()
		opened, err := c.Get(ctx)
		if err != nil {
			t.Fatal(err)
		}
		got, _, _, err := opened.SearchTieredResultsContextOutcome(ctx, "orchard", kb.KindDoc, true, 10, nil)
		if err != nil || len(got) != want || want == 1 && got[0].Entry.ID != "other" {
			t.Fatalf("hits=%+v err=%v", got, err)
		}
		hits, err := e.SearchKindFilteredContext(ctx, "orchard", kb.KindDoc, true, 20, nil)
		if err != nil || len(hits) == 0 {
			t.Fatal("filtered search", err)
		}
		for _, hit := range hits {
			if want == 1 && strings.Contains(hit.Path, "selected") {
				t.Fatal("selected source escaped filtered search")
			}
		}
		if _, err = e.Get(kb.KindDoc, "other", 0); err != nil {
			t.Fatal(err)
		}
		if _, err = e.Get(kb.KindDoc, "selected", 0); (err == nil) != (want == 2) {
			t.Fatalf("selected: %v", err)
		}
	}
	check(2)
	i, err := memorypurge.Accept(ctx, store, "pending", assistantwire.PurgeSelector{Source: "selected"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	check(1)
	if err := memorypurge.Failed(ctx, store, i.Tombstone); err != nil {
		t.Fatal(err)
	}
	check(1)
}

func TestMemoryOffHasNoEventsOrExtraArguments(t *testing.T) {
	c := newKBService(t, newFakeHub())
	for _, l := range c.LaneSet(&Rounds{}).lanes {
		if l.name == "source-events" || l.name == "memory-retain" || l.name == "memory-receipts" {
			t.Fatal(l.name)
		}
	}
	args := json.RawMessage(`{"query":"Example","unused":true}`)
	got := c.AgentKnowledgeCall(t.Context(), assistantwire.KBAgentSearch, args, false, false, nil)
	if got.IsError || got.Content[0].Text != `{"paths":[],"truncated":false}` {
		t.Fatal(got)
	}
}
