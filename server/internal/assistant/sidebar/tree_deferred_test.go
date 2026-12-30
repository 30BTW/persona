package sidebar_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/sidebar"
)

func TestLegacyProjectionMergesDedupesAndSortsConversationDeferred(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	in := sidebar.DirectionTree{
		Directions: []sidebar.TreeDirection{{
			ID:        "main",
			Secretary: true,
			Tasks:     []sidebar.TreeTask{},
			Deferred:  []sidebar.DeferredTask{{ID: "b", Title: "B", Last: now.Add(-3 * time.Hour)}},
		}},
		Conversations: []sidebar.TreeDirection{
			{
				ID:       "chat-one",
				Tasks:    []sidebar.TreeTask{{ID: "open-one", Title: "Open", State: "needs_you"}},
				Deferred: []sidebar.DeferredTask{{ID: "b", Title: "B again", Last: now.Add(-3 * time.Hour)}, {ID: "c", Title: "C", Last: now.Add(-2 * time.Hour)}},
			},
			{
				ID:       "chat-two",
				Deferred: []sidebar.DeferredTask{{ID: "a", Title: "A", Last: now.Add(-1 * time.Hour)}},
			},
		},
	}
	in.Directions[0].Counts.NeedsYou = 1
	in.Directions[0].Counts.CanWait = 1
	in.Conversations[0].Counts.NeedsYou = 1
	in.Conversations[0].Counts.CanWait = 2
	in.Conversations[1].Counts.CanWait = 1
	legacy := in.LegacyProjection()
	if len(legacy.Conversations) != 0 {
		t.Fatalf("legacy conversations = %+v, want omitted", legacy.Conversations)
	}
	if len(legacy.Directions) != 1 || !legacy.Directions[0].Secretary {
		t.Fatalf("legacy directions = %+v", legacy.Directions)
	}
	sec := legacy.Directions[0]
	if sec.Counts.CanWait != 4 {
		t.Errorf("legacy secretary counts.can_wait = %d, want 4", sec.Counts.CanWait)
	}
	if sec.Counts.NeedsYou != 2 {
		t.Errorf("legacy secretary needs_you = %d, want 2 (deferred never counted in needs_you)", sec.Counts.NeedsYou)
	}
	if len(sec.Tasks) != 1 || sec.Tasks[0].ID != "open-one" {
		t.Errorf("legacy secretary tasks = %+v, want only open task", sec.Tasks)
	}
	var deferredIDs []string
	for _, d := range sec.Deferred {
		deferredIDs = append(deferredIDs, d.ID)
	}
	if !slices.Equal(deferredIDs, []string{"a", "c", "b"}) {
		t.Errorf("legacy secretary deferred_tasks = %v, want deduped newest-first [a c b]", deferredIDs)
	}
	if len(in.Directions[0].Deferred) != 1 {
		t.Errorf("legacyProjection mutated source deferred: %v", in.Directions[0].Deferred)
	}
}

func TestDeferredWireJSONSortAndHiddenDetection(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	dir := sidebar.TreeDirection{
		ID:       "chat",
		Deferred: []sidebar.DeferredTask{{ID: "b", Title: "B", Last: now}, {ID: "a", Title: "A", Last: now}, {ID: "b", Title: "B again", Last: now}},
	}
	dir.Counts.CanWait = 2
	dir.SortDeferred()
	if len(dir.Deferred) != 2 || dir.Deferred[0].ID != "a" || dir.Deferred[1].ID != "b" {
		t.Fatalf("sorted deferred = %+v, want deduped [a b]", dir.Deferred)
	}
	raw, err := json.Marshal(dir)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	counts, _ := wire["counts"].(map[string]any)
	if counts["can_wait"] != float64(2) {
		t.Errorf("wire counts.can_wait = %v, want 2", counts["can_wait"])
	}
	rows, _ := wire["deferred_tasks"].([]any)
	if len(rows) != 2 {
		t.Fatalf("wire deferred_tasks = %v, want two rows", wire["deferred_tasks"])
	}
	first, _ := rows[0].(map[string]any)
	if first["id"] != "a" || first["title"] != "A" || len(first) != 2 {
		t.Errorf("wire deferred_tasks[0] = %v, want id/title only (last omitted)", first)
	}
	empty, _ := json.Marshal(sidebar.TreeDirection{ID: "empty"})
	if strings.Contains(string(empty), "deferred_tasks") || strings.Contains(string(empty), "can_wait") {
		t.Errorf("empty direction wire = %s, want can_wait and deferred_tasks omitted", empty)
	}
	if !sidebar.VisitTreeRows([]sidebar.TreeDirection{dir}, map[string]bool{"a": true}, func(string) bool { return false }) {
		t.Error("VisitTreeRows missed a hidden deferred task")
	}
	if sidebar.VisitTreeRows([]sidebar.TreeDirection{dir}, map[string]bool{"other": true}, func(string) bool { return false }) {
		t.Error("VisitTreeRows reported a hidden row for visible deferred tasks")
	}
}
