//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/conversationtopics"
	"github.com/nwverse/persona/server/internal/assistant/conversationtopics/conversationtopicsadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

var conversationTopicTestAt = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

func conversationTopicRow(id, title, status string) db.AssistantConversationTopicRow {
	return db.AssistantConversationTopicRow{LogicalConversationID: "conversation-a", ID: id, Title: title, Status: status,
		SourceItemID: "item-1", UpdatedAt: conversationTopicTestAt}
}

func TestConversationTopicsFirstAutomaticOrganization(t *testing.T) {
	got, err := reconcileConversationTopics(nil, []db.AssistantConversationTopicRow{
		conversationTopicRow("topic-a", "Choose a launch date", "needs_action"),
	}, map[string]string{"topic-a": "none"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "topic-a" || got[0].Status != "needs_action" {
		t.Fatalf("first organization = %+v", got)
	}
}

func TestConversationTopicsIncrementalOrganizationAddsAMissedTopic(t *testing.T) {
	current := []db.AssistantConversationTopicRow{conversationTopicRow("topic-a", "Choose a launch date", "resolved")}
	got, err := reconcileConversationTopics(current, []db.AssistantConversationTopicRow{
		conversationTopicRow("topic-b", "Confirm the release owner", "needs_action"),
	}, map[string]string{"topic-b": "none"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "topic-a" || got[1].ID != "topic-b" {
		t.Fatalf("incremental organization = %+v", got)
	}
	if got[0].Status != "resolved" {
		t.Fatal("an unrelated resolved topic was rewritten")
	}
}

func TestConversationTopicsLateModelWritePreservesOwnerCorrectionAndTombstone(t *testing.T) {
	deletedAt := conversationTopicTestAt.Add(time.Minute)
	resolved := conversationTopicRow("topic-a", "Owner wording", "resolved")
	resolved.Resolution = "The owner decided not to proceed."
	resolved.UserOverride = true
	deleted := conversationTopicRow("topic-b", "Deleted topic", "needs_action")
	deleted.DeletedAt = &deletedAt
	current := []db.AssistantConversationTopicRow{resolved, deleted}
	got, err := reconcileConversationTopics(current, []db.AssistantConversationTopicRow{
		conversationTopicRow("topic-a", "Model replacement", "needs_action"),
		conversationTopicRow("topic-b", "Resurrected topic", "needs_action"),
	}, map[string]string{"topic-a": "none", "topic-b": "none"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Title != "Owner wording" || got[0].Status != "resolved" || got[0].Resolution != resolved.Resolution {
		t.Fatalf("late model write replaced the owner correction: %+v", got)
	}
	if got[1].DeletedAt == nil || !got[1].DeletedAt.Equal(deletedAt) || got[1].Title != "Deleted topic" {
		t.Fatalf("late model write resurrected a tombstone: %+v", got[1])
	}
}

func TestConversationTopicsPreviouslyVerifiedHandoffSurvivesLinkChanges(t *testing.T) {
	old := conversationTopicRow("topic-a", "Hand off the release", "handed_off")
	old.TodoID = "todo-missing-now"
	old.SourceItemID = "item-old"
	current := &db.AssistantConversationTopicSnapshot{Topics: []db.AssistantConversationTopicRow{old}}
	proof := (withKnowledge(&Service{})).conversationTopicProofFromItems(t.Context(), conversationTopicResolved{}, current, old, nil)
	if proof != "todo" {
		t.Fatalf("an already verified to-do handoff was rejudged by its later deletion: %q", proof)
	}
	old.TodoID = ""
	old.TargetConversationID = "conversation-b"
	current.Topics[0] = old
	proof = (withKnowledge(&Service{})).conversationTopicProofFromItems(t.Context(), conversationTopicResolved{}, current, old, nil)
	if proof != "delivered" {
		t.Fatalf("an already verified conversation handoff left the incremental page: %q", proof)
	}
}

func TestConversationTopicsQueuedConversationSendStaysNeedsAction(t *testing.T) {
	queued := conversationTopicRow("topic-a", "Ask another conversation", "handed_off")
	queued.TargetConversationID = "conversation-b"
	got, err := reconcileConversationTopics(nil, []db.AssistantConversationTopicRow{queued}, map[string]string{"topic-a": "queued"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Status != "needs_action" {
		t.Fatalf("queued handoff = %+v", got)
	}
	queued.ID = "topic-b"
	got, err = reconcileConversationTopics(nil, []db.AssistantConversationTopicRow{queued}, map[string]string{"topic-b": "delivered"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Status != "handed_off" {
		t.Fatalf("confirmed delivery = %+v", got)
	}
}

func TestConversationTopicsNewMessageMarksBoardStale(t *testing.T) {
	got, err := conversationtopicsadapt.Stale("fresh")
	if err != nil {
		t.Fatal(err)
	}
	if got.Freshness != "stale" {
		t.Fatalf("freshness = %q", got.Freshness)
	}
	if conversationtopics.FreshnessAfterMessage(conversationtopics.FreshnessFresh()) != conversationtopics.FreshnessStale() {
		t.Fatal("new content did not invalidate the coverage watermark")
	}
}

func TestConversationTopicsReducerKeepsTheThirtyTopicLimit(t *testing.T) {
	proposed := make([]db.AssistantConversationTopicRow, 31)
	evidence := map[string]string{}
	for i := range proposed {
		id := string(rune('a'+i/26)) + string(rune('a'+i%26))
		proposed[i] = conversationTopicRow(id, "Topic", "needs_action")
		evidence[id] = "none"
	}
	if _, err := reconcileConversationTopics(nil, proposed, evidence); err == nil {
		t.Fatal("31 topics exceeded the per-conversation limit")
	}
}

func TestConversationTopicsReconcileAtLimitEvictsOldestAutomaticResolvedAndPreservesOverrides(t *testing.T) {
	deletedAt := conversationTopicTestAt.Add(10 * time.Minute)
	current := make([]db.AssistantConversationTopicRow, 0, db.AssistantConversationTopicsMost+3)

	// 2 owner-overridden resolved topics (oldest timestamps — must NEVER be evicted).
	for i := range 2 {
		row := conversationTopicRow(fmt.Sprintf("owner-resolved-%d", i), "Owner resolved", "resolved")
		row.Resolution = "Owner decided."
		row.UserOverride = true
		row.UpdatedAt = conversationTopicTestAt.Add(time.Duration(i) * time.Second)
		current = append(current, row)
	}
	// 10 automatic resolved topics with ascending UpdatedAt.
	for i := range 10 {
		row := conversationTopicRow(fmt.Sprintf("auto-resolved-%02d", i), "Auto resolved", "resolved")
		row.Resolution = "Done."
		row.UpdatedAt = conversationTopicTestAt.Add(time.Duration(10+i) * time.Second)
		current = append(current, row)
	}
	// 18 automatic active topics (total 30 live).
	for i := range 18 {
		row := conversationTopicRow(fmt.Sprintf("auto-active-%02d", i), "Active work", "needs_action")
		row.UpdatedAt = conversationTopicTestAt.Add(time.Duration(30+i) * time.Second)
		current = append(current, row)
	}
	// 3 deletion tombstones (must stay persisted and must not consume live slots).
	for i := range 3 {
		row := conversationTopicRow(fmt.Sprintf("tombstone-%d", i), "Deleted", "needs_action")
		row.DeletedAt = &deletedAt
		row.UserOverride = true
		current = append(current, row)
	}

	proposed := []db.AssistantConversationTopicRow{
		conversationTopicRow("new-topic-1", "New decision 1", "needs_action"),
		conversationTopicRow("new-topic-2", "New decision 2", "needs_action"),
	}
	res, err := reconcileConversationTopicsWithRemovals(current, proposed, nil, map[string]string{
		"new-topic-1": "none",
		"new-topic-2": "none",
	})
	if err != nil {
		t.Fatalf("reconcile at limit failed: %v", err)
	}
	if len(res.pruned) != 2 || res.pruned[0] != "auto-resolved-00" || res.pruned[1] != "auto-resolved-01" {
		t.Fatalf("pruned = %v, want [auto-resolved-00 auto-resolved-01]", res.pruned)
	}
	liveCount, tombstones := 0, 0
	byID := map[string]db.AssistantConversationTopicRow{}
	for _, row := range res.topics {
		byID[row.ID] = row
		if row.DeletedAt != nil {
			tombstones++
		} else {
			liveCount++
		}
	}
	if liveCount != db.AssistantConversationTopicsMost || tombstones != 3 {
		t.Fatalf("live=%d tombstones=%d, want 30 and 3", liveCount, tombstones)
	}
	for _, want := range []string{"owner-resolved-0", "owner-resolved-1", "auto-resolved-02", "auto-active-00", "new-topic-1", "new-topic-2"} {
		if _, ok := byID[want]; !ok {
			t.Fatalf("expected topic %q to be preserved", want)
		}
	}
	for _, gone := range []string{"auto-resolved-00", "auto-resolved-01"} {
		if _, ok := byID[gone]; ok {
			t.Fatalf("expected evicted topic %q to be removed", gone)
		}
	}
}

func TestConversationTopicsReconcileModelMergeShrinksAndProtectsOverrides(t *testing.T) {
	deletedAt := conversationTopicTestAt.Add(time.Minute)
	owner := conversationTopicRow("topic-owner", "Owner topic", "needs_action")
	owner.UserOverride = true
	tombstone := conversationTopicRow("topic-tombstone", "Deleted topic", "needs_action")
	tombstone.DeletedAt = &deletedAt
	current := []db.AssistantConversationTopicRow{
		conversationTopicRow("topic-a", "Release checklist part 1", "needs_action"),
		conversationTopicRow("topic-b", "Release checklist part 2", "needs_action"),
		conversationTopicRow("topic-c", "Unrelated topic", "needs_action"),
		owner,
		tombstone,
	}
	proposed := []db.AssistantConversationTopicRow{
		conversationTopicRow("topic-a", "Consolidated release checklist", "needs_action"),
	}
	// Model requests removing duplicate topic-b, plus erroneously lists topic-a (kept), topic-owner, and tombstone.
	removed := []string{"topic-b", "topic-a", "topic-owner", "topic-tombstone", "nonexistent-id"}
	res, err := reconcileConversationTopicsWithRemovals(current, proposed, removed, map[string]string{"topic-a": "none"})
	if err != nil {
		t.Fatalf("merge shrink failed: %v", err)
	}
	if len(res.pruned) != 1 || res.pruned[0] != "topic-b" {
		t.Fatalf("pruned = %v, want [topic-b]", res.pruned)
	}
	byID := map[string]db.AssistantConversationTopicRow{}
	for _, row := range res.topics {
		byID[row.ID] = row
	}
	if _, exists := byID["topic-b"]; exists {
		t.Fatal("merged duplicate topic-b should have been removed")
	}
	if byID["topic-a"].Title != "Consolidated release checklist" {
		t.Fatalf("topic-a not updated: %+v", byID["topic-a"])
	}
	if _, exists := byID["topic-c"]; !exists {
		t.Fatal("untouched topic-c was unexpectedly dropped")
	}
	if !byID["topic-owner"].UserOverride || byID["topic-tombstone"].DeletedAt == nil {
		t.Fatalf("protected rows altered: owner=%+v tombstone=%+v", byID["topic-owner"], byID["topic-tombstone"])
	}
}

func TestConversationTopicsReconcileAllUserOverridesAndActiveFallback(t *testing.T) {
	t.Run("30 user_override topics cannot be evicted automatically", func(t *testing.T) {
		current := make([]db.AssistantConversationTopicRow, db.AssistantConversationTopicsMost)
		for i := range current {
			row := conversationTopicRow(fmt.Sprintf("owner-%02d", i), "Owner pinned", "resolved")
			row.Resolution = "Owner decision."
			row.UserOverride = true
			current[i] = row
		}
		_, err := reconcileConversationTopicsWithRemovals(current, []db.AssistantConversationTopicRow{
			conversationTopicRow("auto-overflow", "New auto topic", "needs_action"),
		}, nil, map[string]string{"auto-overflow": "none"})
		if !errors.Is(err, db.ErrAssistantConversationTopicLimit) {
			t.Fatalf("overflow against 30 user_override rows = %v, want ErrAssistantConversationTopicLimit", err)
		}
	})

	t.Run("30 automatic active topics evict oldest omitted active so long conversations still advance", func(t *testing.T) {
		current := make([]db.AssistantConversationTopicRow, db.AssistantConversationTopicsMost)
		for i := range current {
			row := conversationTopicRow(fmt.Sprintf("active-%02d", i), "Active", "needs_action")
			row.UpdatedAt = conversationTopicTestAt.Add(time.Duration(i) * time.Second)
			current[i] = row
		}
		res, err := reconcileConversationTopicsWithRemovals(current, []db.AssistantConversationTopicRow{
			conversationTopicRow("new-active", "Recent active topic", "needs_action"),
		}, nil, map[string]string{"new-active": "none"})
		if err != nil {
			t.Fatalf("active eviction failed: %v", err)
		}
		if len(res.pruned) != 1 || res.pruned[0] != "active-00" || len(res.topics) != db.AssistantConversationTopicsMost {
			t.Fatalf("pruned=%v len=%d", res.pruned, len(res.topics))
		}
	})

	t.Run("full-board proposal over 30 echoes existing topics and evicts oldest automatic rows", func(t *testing.T) {
		deletedAt := conversationTopicTestAt.Add(10 * time.Minute)
		later := conversationTopicTestAt.Add(30 * time.Minute)
		current := make([]db.AssistantConversationTopicRow, 0, db.AssistantConversationTopicsMost+2)

		// 2 owner-overridden resolved topics (oldest timestamps — must NEVER be evicted).
		for i := range 2 {
			row := conversationTopicRow(fmt.Sprintf("owner-resolved-%d", i), "Owner resolved", "resolved")
			row.Resolution = "Owner decided."
			row.UserOverride = true
			row.UpdatedAt = conversationTopicTestAt.Add(time.Duration(i) * time.Second)
			current = append(current, row)
		}
		// 6 automatic resolved topics with ascending UpdatedAt.
		for i := range 6 {
			row := conversationTopicRow(fmt.Sprintf("auto-resolved-%02d", i), "Auto resolved", "resolved")
			row.Resolution = "Done."
			row.UpdatedAt = conversationTopicTestAt.Add(time.Duration(10+i) * time.Second)
			current = append(current, row)
		}
		// 22 automatic active topics (total 30 live).
		for i := range 22 {
			row := conversationTopicRow(fmt.Sprintf("auto-active-%02d", i), "Active work", "needs_action")
			row.UpdatedAt = conversationTopicTestAt.Add(time.Duration(30+i) * time.Second)
			current = append(current, row)
		}
		// 2 deletion tombstones (must stay persisted and must not consume live capacity).
		for i := range 2 {
			row := conversationTopicRow(fmt.Sprintf("tombstone-%d", i), "Deleted", "needs_action")
			row.DeletedAt = &deletedAt
			row.UserOverride = true
			current = append(current, row)
		}

		// Model echoes all 30 live topics (updating one active topic and newly resolving another) plus 5 brand-new topics (35 total).
		proposed := make([]db.AssistantConversationTopicRow, 0, db.AssistantConversationTopicsMost+5)
		evidence := map[string]string{}
		for _, row := range current {
			if row.DeletedAt != nil {
				continue
			}
			echo := row
			echo.UpdatedAt = later
			if echo.ID == "auto-active-00" {
				echo.Title = "Updated active work"
			}
			if echo.ID == "auto-active-01" {
				echo.Status = "resolved"
				echo.Resolution = "Resolved during this pass."
			}
			proposed = append(proposed, echo)
			evidence[echo.ID] = "none"
		}
		for i := range 5 {
			id := fmt.Sprintf("new-topic-%d", i+1)
			row := conversationTopicRow(id, fmt.Sprintf("New topic %d", i+1), "needs_action")
			row.UpdatedAt = later
			proposed = append(proposed, row)
			evidence[id] = "none"
		}
		if len(proposed) != 35 {
			t.Fatalf("precondition failed: len(proposed) = %d, want 35", len(proposed))
		}

		res, err := reconcileConversationTopicsWithRemovals(current, proposed, nil, evidence)
		if err != nil {
			t.Fatalf("full-board over-cap proposal failed: %v", err)
		}
		wantPruned := []string{"auto-resolved-00", "auto-resolved-01", "auto-resolved-02", "auto-resolved-03", "auto-resolved-04"}
		if len(res.pruned) != len(wantPruned) {
			t.Fatalf("pruned = %v, want %v", res.pruned, wantPruned)
		}
		for i, want := range wantPruned {
			if res.pruned[i] != want {
				t.Fatalf("pruned[%d] = %q, want %q (all=%v)", i, res.pruned[i], want, res.pruned)
			}
		}
		liveCount, tombstones := 0, 0
		byID := map[string]db.AssistantConversationTopicRow{}
		for _, row := range res.topics {
			byID[row.ID] = row
			if row.DeletedAt != nil {
				tombstones++
			} else {
				liveCount++
			}
		}
		if liveCount != db.AssistantConversationTopicsMost || tombstones != 2 {
			t.Fatalf("live=%d tombstones=%d, want 30 and 2", liveCount, tombstones)
		}
		if byID["auto-active-00"].Title != "Updated active work" {
			t.Fatalf("updated topic lost edit: %+v", byID["auto-active-00"])
		}
		if byID["auto-active-01"].Status != "resolved" || byID["auto-active-01"].Resolution != "Resolved during this pass." {
			t.Fatalf("newly resolved topic lost resolution: %+v", byID["auto-active-01"])
		}
		for _, want := range []string{"owner-resolved-0", "owner-resolved-1", "auto-resolved-05", "tombstone-0", "tombstone-1", "new-topic-1", "new-topic-5"} {
			if _, ok := byID[want]; !ok {
				t.Fatalf("expected topic %q to be preserved", want)
			}
		}
	})

	t.Run("full-board proposal over 30 with all active topics evicts by original UpdatedAt", func(t *testing.T) {
		later := conversationTopicTestAt.Add(time.Hour)
		current := make([]db.AssistantConversationTopicRow, db.AssistantConversationTopicsMost)
		proposed := make([]db.AssistantConversationTopicRow, 0, db.AssistantConversationTopicsMost+3)
		evidence := map[string]string{}
		for i := range current {
			row := conversationTopicRow(fmt.Sprintf("active-%02d", i), "Active", "needs_action")
			row.UpdatedAt = conversationTopicTestAt.Add(time.Duration(i) * time.Second)
			current[i] = row
			echo := row
			echo.UpdatedAt = later
			proposed = append(proposed, echo)
			evidence[echo.ID] = "none"
		}
		for i := range 3 {
			id := fmt.Sprintf("fresh-%d", i)
			row := conversationTopicRow(id, "Fresh active", "needs_action")
			row.UpdatedAt = later
			proposed = append(proposed, row)
			evidence[id] = "none"
		}
		res, err := reconcileConversationTopicsWithRemovals(current, proposed, nil, evidence)
		if err != nil {
			t.Fatalf("echoed active eviction failed: %v", err)
		}
		if len(res.pruned) != 3 || res.pruned[0] != "active-00" || res.pruned[1] != "active-01" || res.pruned[2] != "active-02" || len(res.topics) != db.AssistantConversationTopicsMost {
			t.Fatalf("pruned=%v len=%d", res.pruned, len(res.topics))
		}
	})

	t.Run("full-board proposal echoing 30 user_override rows plus 1 new topic still returns limit error", func(t *testing.T) {
		current := make([]db.AssistantConversationTopicRow, db.AssistantConversationTopicsMost)
		proposed := make([]db.AssistantConversationTopicRow, 0, db.AssistantConversationTopicsMost+1)
		evidence := map[string]string{}
		for i := range current {
			row := conversationTopicRow(fmt.Sprintf("owner-%02d", i), "Owner pinned", "resolved")
			row.Resolution = "Owner decision."
			row.UserOverride = true
			current[i] = row
			proposed = append(proposed, row)
			evidence[row.ID] = "none"
		}
		overflow := conversationTopicRow("auto-overflow", "New auto topic", "needs_action")
		proposed = append(proposed, overflow)
		evidence[overflow.ID] = "none"
		_, err := reconcileConversationTopicsWithRemovals(current, proposed, nil, evidence)
		if !errors.Is(err, db.ErrAssistantConversationTopicLimit) {
			t.Fatalf("echoed overflow against 30 user_override rows = %v, want ErrAssistantConversationTopicLimit", err)
		}
	})

	t.Run("more than 30 brand-new topics in a single proposal still returns limit error", func(t *testing.T) {
		current := []db.AssistantConversationTopicRow{conversationTopicRow("existing-00", "Existing", "resolved")}
		current[0].Resolution = "Done."
		proposed := make([]db.AssistantConversationTopicRow, db.AssistantConversationTopicsMost+1)
		evidence := map[string]string{}
		for i := range proposed {
			id := fmt.Sprintf("brand-new-%02d", i)
			proposed[i] = conversationTopicRow(id, "Brand new", "needs_action")
			evidence[id] = "none"
		}
		_, err := reconcileConversationTopicsWithRemovals(current, proposed, nil, evidence)
		if !errors.Is(err, db.ErrAssistantConversationTopicLimit) {
			t.Fatalf("31 brand-new topics against existing board = %v, want ErrAssistantConversationTopicLimit", err)
		}
	})
}

func TestConversationTopicsInputBudgetDoesNotCoverTheUnreadTail(t *testing.T) {
	items := make([]proto.Item, 14)
	for i := range items {
		items[i] = proto.Item{ID: fmt.Sprintf("item-%d", i+1), Seq: i + 1, Role: "user", Kind: proto.KindText,
			Text: strings.Repeat("x", conversationTopicItemRunes)}
	}
	materials, truncated, cutoff := conversationTopicMaterials(items)
	if !truncated || cutoff == 0 || len(materials) == 0 {
		t.Fatalf("budget result: materials=%d truncated=%v cutoff=%d", len(materials), truncated, cutoff)
	}
	history := conversationTopicHistory{items: items, materials: materials, throughID: "item-14", throughSeq: 14}
	history.excludeFrom(cutoff, "previous", 7)
	if history.throughID != fmt.Sprintf("item-%d", cutoff-1) || history.throughSeq != cutoff-1 {
		t.Fatalf("coverage advanced over unread input: %+v", history)
	}
	for _, item := range history.items {
		if item.Seq >= cutoff {
			t.Fatalf("unread item %d remained in the model batch", item.Seq)
		}
	}
}

func TestConversationTopicsPagedHistoryBudgetRewindsCoverage(t *testing.T) {
	s, _, _, runtime, _ := conversationTopicIntegrationFixture(t)
	after := 0
	items := make([]proto.Item, logicalPageLimit(historyParams{After: &after})+1)
	for i := range items {
		items[i] = proto.Item{ID: fmt.Sprintf("item-%d", i+1), Seq: i + 1, Role: "user", Kind: proto.KindText,
			Text: strings.Repeat("x", conversationTopicItemRunes)}
	}
	runtime.items = items
	resolved, err := s.resolveConversationTopics(t.Context(), "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}
	history, err := s.readConversationTopicHistory(t.Context(), resolved, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, truncated, budgetCutoff := conversationTopicMaterials(items)
	if !truncated || budgetCutoff == 0 {
		t.Fatalf("test input did not exceed the rune budget: cutoff=%d", budgetCutoff)
	}
	if history.throughSeq >= budgetCutoff || history.throughSeq != budgetCutoff-1 {
		t.Fatalf("coverage = (%q, %d), budget cutoff = %d", history.throughID, history.throughSeq, budgetCutoff)
	}
	runtime.mu.Lock()
	reads := runtime.reads
	runtime.mu.Unlock()
	if reads < 2 {
		t.Fatalf("test input used %d page(s), want a paginated read", reads)
	}
}

func TestConversationTopicsOversizeGoalCommitsFailure(t *testing.T) {
	s, f, d, runtime, model := conversationTopicIntegrationFixture(t)
	topic := conversationTopicModelTopic{ID: "topic-a", Title: "Choose the release date", Status: "needs_action", SourceItemID: "item-1"}
	model.results = []conversationTopicModelResult{
		{Goal: "Keep the existing goal", Topics: []conversationTopicModelTopic{topic}},
		{Goal: strings.Repeat("界", 501), Topics: []conversationTopicModelTopic{topic}},
	}
	resolved, err := s.resolveConversationTopics(t.Context(), "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.organizeConversationTopics(t.Context(), resolved); err != nil {
		t.Fatal(err)
	}
	runtime.items = append(runtime.items, proto.Item{ID: "item-2", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "New work arrived"})
	f.setSessions("server", proto.Session{SessionID: "side-chat", Assistant: true, Archived: true, Rev: 101})
	if err := s.organizeConversationTopics(t.Context(), resolved); err != nil {
		t.Fatal(err)
	}
	snapshot, err := d.AssistantConversationTopics(t.Context(), resolved.key)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Board.Freshness != "error" || snapshot.Board.LastError != string(assistantwire.ConversationTopicBoardInvalid) || snapshot.Board.Goal != "Keep the existing goal" || snapshot.Board.Version != 2 {
		t.Fatalf("oversize goal did not commit a recoverable failure: %+v", snapshot.Board)
	}
}

func TestConversationTopicsFailureKeepsTheOldHistoryGeneration(t *testing.T) {
	s, _, d, _, _ := conversationTopicIntegrationFixture(t)
	ctx := t.Context()
	resolved, err := s.resolveConversationTopics(ctx, "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}
	board := db.AssistantConversationTopicBoardRow{LogicalConversationID: resolved.key.LogicalConversationID,
		MachineID: resolved.key.MachineID, Space: resolved.key.Space, History: "old-history", Epoch: 4, ProjectionVersion: 9,
		CoveredThroughItemID: "old-item", CoveredThroughSeq: 12, Freshness: "stale", UpdatedAt: conversationTopicTestAt}
	snapshot, err := d.ApplyAssistantConversationTopicsAutomatic(ctx, resolved.key, 0, board, nil)
	if err != nil {
		t.Fatal(err)
	}
	resolved.logical.History = "new-history"
	resolved.logical.Epoch = 5
	resolved.logical.ProjectionVersion = 10
	if err := s.commitConversationTopicFailure(ctx, resolved, snapshot, assistantwire.ConversationTopicModelError, errors.New("upstream timeout")); err != nil {
		t.Fatal(err)
	}
	got, err := d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil {
		t.Fatal(err)
	}
	if got.Board.History != "old-history" || got.Board.Epoch != 4 || got.Board.ProjectionVersion != 9 || got.Board.CoveredThroughSeq != 12 {
		t.Fatalf("failure rebound an old cursor to a new generation: %+v", got.Board)
	}
	if got.Board.Freshness != "error" || got.Board.LastError != string(assistantwire.ConversationTopicModelError) {
		t.Fatalf("failure did not persist its stable diagnostic: %+v", got.Board)
	}
}

func TestConversationTopicsModelRequestOptionsAndFailureCauses(t *testing.T) {
	var (
		logMu sync.Mutex
		logs  []string
	)
	capture := func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	}
	s, f, d, runtime, model := conversationTopicIntegrationFixtureWithLog(t, capture)
	ctx := t.Context()
	resolved, err := s.resolveConversationTopics(ctx, "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Truncation records model_truncated, preserves watermark 0, and sends DisableThinking + BoundOutput.
	model.errs = []error{fmt.Errorf("%w (max_tokens 8000)", ai.ErrTruncated)}
	if err := s.organizeConversationTopics(ctx, resolved); err != nil {
		t.Fatal(err)
	}
	req := model.LastRequest()
	if !req.DisableThinking || !req.BoundOutput || req.MaxTokens != conversationTopicMaxTokens {
		t.Fatalf("model request = %+v, want DisableThinking=true BoundOutput=true MaxTokens=%d", req, conversationTopicMaxTokens)
	}
	snap, err := d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil || snap == nil || snap.Board.Freshness != "error" || snap.Board.LastError != string(assistantwire.ConversationTopicModelTruncated) || snap.Board.CoveredThroughSeq != 0 {
		t.Fatalf("truncated failure board = %+v, %v", snap, err)
	}

	// 2. Non-truncation model error records model_error.
	s.conversationTopicsClearBackoff(resolved.key)
	model.errs = []error{nil, errors.New("upstream 502")}
	if err := s.organizeConversationTopics(ctx, resolved); err != nil {
		t.Fatal(err)
	}
	snap, err = d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil || snap.Board.LastError != string(assistantwire.ConversationTopicModelError) {
		t.Fatalf("model_error board = %+v, %v", snap, err)
	}

	// 3. Invalid source_item_id records invalid_source.
	s.conversationTopicsClearBackoff(resolved.key)
	model.errs = nil
	model.results = []conversationTopicModelResult{
		{}, {},
		{Goal: "Plan", Topics: []conversationTopicModelTopic{{ID: "t1", Title: "Bad source", Status: "needs_action", SourceItemID: "missing-item"}}},
	}
	if err := s.organizeConversationTopics(ctx, resolved); err != nil {
		t.Fatal(err)
	}
	snap, err = d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil || snap.Board.LastError != string(assistantwire.ConversationTopicInvalidSource) {
		t.Fatalf("invalid_source board = %+v, %v", snap, err)
	}

	// 4. Reconcile failure (duplicate topic IDs) records reconcile.
	s.conversationTopicsClearBackoff(resolved.key)
	model.results = append(model.results, conversationTopicModelResult{
		Goal: "Plan",
		Topics: []conversationTopicModelTopic{
			{ID: "dup", Title: "First", Status: "needs_action", SourceItemID: "item-1"},
			{ID: "dup", Title: "Second", Status: "needs_action", SourceItemID: "item-1"},
		},
	})
	if err := s.organizeConversationTopics(ctx, resolved); err != nil {
		t.Fatal(err)
	}
	snap, err = d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil || snap.Board.LastError != string(assistantwire.ConversationTopicReconcileFailed) {
		t.Fatalf("reconcile board = %+v, %v", snap, err)
	}

	// 5. History read failure records read_history.
	s.conversationTopicsClearBackoff(resolved.key)
	runtime.mu.Lock()
	runtime.offline = true
	runtime.mu.Unlock()
	f.setSessions("server", proto.Session{SessionID: "side-chat", Assistant: true, Archived: true, Rev: 101})
	if err := s.organizeConversationTopics(ctx, resolved); err != nil {
		t.Fatal(err)
	}
	snap, err = d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil || snap.Board.LastError != string(assistantwire.ConversationTopicReadHistoryFailed) {
		t.Fatalf("read_history board = %+v, %v", snap, err)
	}

	logMu.Lock()
	joined := strings.Join(logs, "\n")
	logMu.Unlock()
	for _, want := range []string{"model_truncated", "max_tokens 8000", "model_error", "upstream 502", "invalid_source", "reconcile", "read_history"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("failure logs missing %q:\n%s", want, joined)
		}
	}
}

func TestConversationTopicsErrorBackoffAndImmediateWake(t *testing.T) {
	s, _, d, _, model := conversationTopicIntegrationFixture(t)
	ctx := t.Context()
	now := conversationTopicTestAt
	s.conversationTopicWorkers.now = func() time.Time { return now }

	resolved, err := s.resolveConversationTopics(ctx, "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}

	// First failure arms 30s backoff.
	model.errs = []error{fmt.Errorf("%w (max_tokens 8000)", ai.ErrTruncated)}
	if err := s.organizeConversationTopics(ctx, resolved); err != nil {
		t.Fatal(err)
	}
	if model.Calls() != 1 {
		t.Fatalf("calls = %d, want 1", model.Calls())
	}

	// Repeated settled pass during backoff window does not call the model.
	now = now.Add(15 * time.Second)
	if err := s.organizeConversationTopics(ctx, resolved); err != nil {
		t.Fatal(err)
	}
	if model.Calls() != 1 {
		t.Fatalf("backoff did not skip retry: calls = %d", model.Calls())
	}

	// After 30s, second failure doubles backoff to 1m.
	now = now.Add(20 * time.Second)
	model.errs = []error{nil, fmt.Errorf("%w (max_tokens 8000)", ai.ErrTruncated)}
	if err := s.organizeConversationTopics(ctx, resolved); err != nil {
		t.Fatal(err)
	}
	if model.Calls() != 2 {
		t.Fatalf("after first backoff elapsed: calls = %d, want 2", model.Calls())
	}
	now = now.Add(45 * time.Second)
	if err := s.organizeConversationTopics(ctx, resolved); err != nil {
		t.Fatal(err)
	}
	if model.Calls() != 2 {
		t.Fatalf("second doubled backoff did not hold at 45s: calls = %d", model.Calls())
	}

	// New message marks board stale and immediately wakes the next pass.
	s.conversationTopicsItems("server", []byte(`{"session_id":"side-chat"}`))
	model.errs = []error{nil, nil, fmt.Errorf("%w (max_tokens 8000)", ai.ErrTruncated)}
	if err := s.organizeConversationTopics(ctx, resolved); err != nil {
		t.Fatal(err)
	}
	if model.Calls() != 3 {
		t.Fatalf("stale board did not wake immediately: calls = %d, want 3", model.Calls())
	}

	// Manual force refresh wakes immediately even inside active error backoff and clears backoff on success.
	model.errs = nil
	model.results = []conversationTopicModelResult{
		{}, {}, {},
		{Goal: "Recovered", Topics: []conversationTopicModelTopic{{ID: "t1", Title: "Ship release", Status: "needs_action", SourceItemID: "item-1"}}},
	}
	if _, err := s.organizeConversationTopicsWithOptions(ctx, resolved, true); err != nil {
		t.Fatal(err)
	}
	if model.Calls() != 4 {
		t.Fatalf("manual refresh did not wake immediately: calls = %d, want 4", model.Calls())
	}
	snap, err := d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil || snap.Board.Freshness != "fresh" || snap.Board.LastError != "" || len(snap.Topics) != 1 {
		t.Fatalf("recovered board = %+v, %v", snap, err)
	}
	if delay := conversationTopicBackoffDelay(10); delay != conversationTopicErrorBackoffMax {
		t.Fatalf("backoff cap = %s, want %s", delay, conversationTopicErrorBackoffMax)
	}
}

func TestConversationTopicsMaterialsAttachConversationSendResult(t *testing.T) {
	items := []proto.Item{
		{ID: "u1", Seq: 1, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tu-sent", ToolName: "mcp__persona__conversation_send",
			ToolInput: []byte(`{"id":"conv-alpha-00000001","text":"Please take item 1"}`)},
		{ID: "r1", Seq: 2, Role: "user", Kind: proto.KindToolResult, ToolUseID: "tu-sent",
			Text: "Sent to 「Alpha」 (conv-alpha-00000001)."},
		{ID: "u2", Seq: 3, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tu-queued", ToolName: "mcp__persona__conversation_send",
			ToolInput: []byte(`{"id":"conv-alpha-00000001","text":"Please take item 2"}`)},
		{ID: "r2", Seq: 4, Role: "user", Kind: proto.KindToolResult, ToolUseID: "tu-queued",
			Text: `"Alpha" is running: the message is queued (1 waiting) and goes in when its current turn ends.`},
		{ID: "u3", Seq: 5, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tu-other", ToolName: "bash",
			ToolInput: []byte(`{"cmd":"echo hi"}`)},
		{ID: "r3", Seq: 6, Role: "user", Kind: proto.KindToolResult, ToolUseID: "tu-other",
			Text: "unrelated tool output"},
	}
	materials, truncated, cutoff := conversationTopicMaterials(items)
	if truncated || cutoff != 0 || len(materials) != 3 {
		t.Fatalf("materials = %d truncated=%v cutoff=%d", len(materials), truncated, cutoff)
	}
	if !strings.Contains(materials[0].Text, "result: Sent to 「Alpha」 (conv-alpha-00000001).") {
		t.Fatalf("sent tool_result missing from material: %q", materials[0].Text)
	}
	if !strings.Contains(materials[1].Text, "result: \"Alpha\" is running: the message is queued (1 waiting)") {
		t.Fatalf("queued tool_result missing from material: %q", materials[1].Text)
	}
	if strings.Contains(materials[2].Text, "unrelated tool output") {
		t.Fatalf("non-send tool_result leaked into material: %q", materials[2].Text)
	}
}

func TestConversationTopicsSourceIndexShortRefsAndCompatibility(t *testing.T) {
	const (
		segOneID   = "0123456789abcdef0123456789abcdef"
		segTwoID   = "fedcba9876543210fedcba9876543210"
		uuidItem   = "11111111-2222-4333-8444-555555555555#0"
		segItemRaw = "93@aaaaaaaaaaaaaaaaaaaa#1"
		segItem    = "segment:" + segOneID + ":" + segItemRaw
		sendItem   = "segment:" + segOneID + ":93@aaaaaaaaaaaaaaaaaaaa#2"
		currOldID  = "segment:" + segTwoID + ":138@bbbbbbbbbbbbbbbbbbbb#0"
		sharedRaw  = "dup-raw#0"
		dupSegOne  = "segment:" + segOneID + ":" + sharedRaw
		dupSegTwo  = "segment:" + segTwoID + ":" + sharedRaw
	)
	deletedAt := conversationTopicTestAt
	current := []db.AssistantConversationTopicRow{
		{ID: "topic-existing", Title: "Old topic", Status: "needs_action", SourceItemID: currOldID},
		{ID: "topic-owner", Title: "Owner manual topic", Status: "needs_action", SourceItemID: "", UserOverride: true},
		{ID: "topic-deleted", Title: "Deleted topic", Status: "needs_action", SourceItemID: "deleted-src", DeletedAt: &deletedAt},
		{ID: "topic-overlap", Title: "Overlaps new history", Status: "needs_action", SourceItemID: uuidItem},
	}
	history := conversationTopicHistory{
		items: []proto.Item{
			{ID: uuidItem, Seq: 91, Role: "user", Kind: proto.KindText, Text: "Choose release date"},
			{ID: segItem, Seq: 93, Role: "assistant", Kind: proto.KindText, Text: "Handing off now"},
			{ID: sendItem, Seq: 93, Role: "assistant", Kind: proto.KindToolUse, ToolName: "mcp__persona__conversation_send"},
			{ID: dupSegOne, Seq: 95, Role: "user", Kind: proto.KindText, Text: "Seg one"},
			{ID: dupSegTwo, Seq: 96, Role: "user", Kind: proto.KindText, Text: "Seg two"},
		},
		materials: []conversationTopicMaterial{
			{ItemID: uuidItem, Seq: 91, Role: "user", Kind: proto.KindText, Text: "Choose release date"},
			{ItemID: segItem, Seq: 93, Role: "assistant", Kind: proto.KindText, Text: "Handing off now"},
			{ItemID: sendItem, Seq: 93, Role: "assistant", Kind: proto.KindToolUse, Text: "conversation_send"},
			{ItemID: dupSegOne, Seq: 95, Role: "user", Kind: proto.KindText, Text: "Seg one"},
			{ItemID: dupSegTwo, Seq: 96, Role: "user", Kind: proto.KindText, Text: "Seg two"},
		},
	}

	idx := newConversationTopicSourceIndex(current, history)

	// 1. Model-facing new_history and current_topics use short monotonic refs instead of long opaque IDs.
	if len(idx.modelNew) != 5 || idx.modelNew[0].ItemID != "m1" || idx.modelNew[1].ItemID != "m2" || idx.modelNew[2].ItemID != "m3" {
		t.Fatalf("modelNew refs = %+v", idx.modelNew)
	}
	if len(idx.modelCurrent) != 3 {
		t.Fatalf("modelCurrent count = %d, want 3 (deleted topic excluded)", len(idx.modelCurrent))
	}
	if idx.modelCurrent[0].SourceItemID != "c1" {
		t.Fatalf("existing topic ref = %q, want c1", idx.modelCurrent[0].SourceItemID)
	}
	if idx.modelCurrent[1].SourceItemID != "" {
		t.Fatalf("owner topic without source got ref %q", idx.modelCurrent[1].SourceItemID)
	}
	if idx.modelCurrent[2].SourceItemID != "m1" {
		t.Fatalf("overlapping topic ref = %q, want m1", idx.modelCurrent[2].SourceItemID)
	}

	// 2. Short refs, canonical IDs, unique unprefixed segment IDs, and bare seq numbers resolve cleanly.
	cases := []struct {
		name      string
		candidate conversationTopicModelTopic
		want      string
		ok        bool
	}{
		{"short ref new UUID", conversationTopicModelTopic{SourceItemID: "m1"}, uuidItem, true},
		{"short ref new segment", conversationTopicModelTopic{SourceItemID: "m2"}, segItem, true},
		{"short ref current", conversationTopicModelTopic{ID: "topic-existing", SourceItemID: "c1"}, currOldID, true},
		{"empty source inherits existing", conversationTopicModelTopic{ID: "topic-existing", SourceItemID: ""}, currOldID, true},
		{"canonical UUID compat", conversationTopicModelTopic{SourceItemID: uuidItem}, uuidItem, true},
		{"canonical segment compat", conversationTopicModelTopic{SourceItemID: segItem}, segItem, true},
		{"canonical current compat", conversationTopicModelTopic{ID: "topic-existing", SourceItemID: currOldID}, currOldID, true},
		{"unprefixed unique segment suffix", conversationTopicModelTopic{SourceItemID: segItemRaw}, segItem, true},
		{"ambiguous unprefixed segment suffix rejected", conversationTopicModelTopic{SourceItemID: sharedRaw}, "", false},
		{"bare seq unique", conversationTopicModelTopic{SourceItemID: "91"}, uuidItem, true},
		{"bare seq multi-item prefers conversation_send for handoff", conversationTopicModelTopic{Status: "handed_off", TargetConversationID: "conv-b", SourceItemID: "93"}, sendItem, true},
		{"bare seq multi-item default first material", conversationTopicModelTopic{Status: "needs_action", SourceItemID: "93"}, segItem, true},
		{"dropped hex char rejected", conversationTopicModelTopic{SourceItemID: "138@bbbbbbbbbbbbbbbbbbb#0"}, "", false},
		{"mistyped UUID rejected", conversationTopicModelTopic{SourceItemID: "11111111-2222-4333-8444-555555555556#0"}, "", false},
		{"placeholder rejected", conversationTopicModelTopic{SourceItemID: "1016-placeholder"}, "", false},
		{"unknown seq rejected", conversationTopicModelTopic{SourceItemID: "9999"}, "", false},
		{"deleted source rejected for new topic id", conversationTopicModelTopic{ID: "topic-new", SourceItemID: "deleted-src"}, "", false},
		{"deleted source matches tombstone when id empty", conversationTopicModelTopic{ID: "", SourceItemID: "deleted-src"}, "deleted-src", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := idx.resolve(tc.candidate)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("resolve(%+v) = (%q, %v), want (%q, %v)", tc.candidate, got, ok, tc.want, tc.ok)
			}
		})
	}
	if !idx.isNonWritableExisting("topic-owner") || !idx.isNonWritableExisting("topic-deleted") || idx.isNonWritableExisting("topic-existing") {
		t.Fatal("non-writable existing topic classification failed")
	}
}

func TestConversationTopicsHistoryNotReadyClassification(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		ctx := i18n.With(t.Context(), lang)
		if !isConversationTopicHistoryNotReady(ctx, logicalRefusal(ctx, "missing_generation")) {
			t.Fatalf("missing_generation (%s) not classified as transient history-not-ready", lang)
		}
		// Even a plain rpc.Error carrying the localized message or raw code is recognized.
		if !isConversationTopicHistoryNotReady(ctx, &rpc.Error{Code: CodeBadRequest, Message: i18n.T(lang, "assistant-conversation_segments.missing_generation")}) {
			t.Fatalf("localized rpc missing_generation (%s) not classified", lang)
		}
	}
	for _, err := range []error{
		errHistoryGenerationUnavailable,
		fmt.Errorf("wrapped: %w", errHistoryGenerationUnavailable),
		db.ErrConversationHistoryChanged,
		db.ErrConversationSwitchBusy,
		&rpc.Error{Code: "missing_generation", Message: "history not ready"},
	} {
		if !isConversationTopicHistoryNotReady(t.Context(), err) {
			t.Fatalf("expected transient history-not-ready for %v", err)
		}
	}
	for _, err := range []error{
		nil,
		errors.New("machine offline"),
		logicalRefusal(t.Context(), "unavailable"),
		db.ErrConversationDeleted,
		&rpc.Error{Code: codeSessionNotFound, Message: "session not found"},
	} {
		if isConversationTopicHistoryNotReady(t.Context(), err) {
			t.Fatalf("non-transient error %v misclassified as history-not-ready", err)
		}
	}
}

func TestConversationTopicsDeterministicLimitBackoff(t *testing.T) {
	s := withKnowledge(&Service{})
	now := conversationTopicTestAt
	s.conversationTopicWorkers.now = func() time.Time { return now }
	key := db.AssistantConversationTopicKey{MachineID: "server", Space: "", LogicalConversationID: "conv-pinned"}

	// Build a 30-live all-user_override snapshot plus one tombstone.
	deletedAt := now
	pinnedTopics := make([]db.AssistantConversationTopicRow, 0, db.AssistantConversationTopicsMost+1)
	for i := range db.AssistantConversationTopicsMost {
		row := conversationTopicRow(fmt.Sprintf("owner-%02d", i), "Owner pinned", "resolved")
		row.Resolution = "Owner decision."
		row.UserOverride = true
		pinnedTopics = append(pinnedTopics, row)
	}
	tombstone := conversationTopicRow("owner-deleted", "Deleted", "needs_action")
	tombstone.DeletedAt = &deletedAt
	tombstone.UserOverride = true
	pinnedTopics = append(pinnedTopics, tombstone)

	if !conversationTopicsAllUserOverridesAtLimit(pinnedTopics) {
		t.Fatal("expected 30 live user_override rows to be classified as pinned at limit")
	}

	pinnedSnap := &db.AssistantConversationTopicSnapshot{
		Board:  db.AssistantConversationTopicBoardRow{Freshness: "error", LastError: string(assistantwire.ConversationTopicReconcileFailed)},
		Topics: pinnedTopics,
	}

	// Deterministic limit error jumps directly to max backoff (15m) on first failure.
	delay := s.conversationTopicsRecordError(key, "sig-1", conversationTopicErrorBackoffMax, true)
	if delay != conversationTopicErrorBackoffMax {
		t.Fatalf("limit failure delay = %s, want %s", delay, conversationTopicErrorBackoffMax)
	}

	// Backoff holds well past the normal 30s base and even across changed history signatures while all 30 live rows stay user_override.
	now = now.Add(5 * time.Minute)
	if !s.conversationTopicsBackoffActive(key, "sig-1", pinnedSnap, false) {
		t.Fatal("pinned-limit backoff did not hold at 5m")
	}
	if !s.conversationTopicsBackoffActive(key, "sig-2-new-turn", pinnedSnap, false) {
		t.Fatal("pinned-limit backoff did not hold across new history signature")
	}

	// Deleting one user_override row drops live overrides to 29 -> releases pinned-limit hold immediately.
	unpinnedTopics := append([]db.AssistantConversationTopicRow(nil), pinnedTopics...)
	unpinnedTopics[0].DeletedAt = &deletedAt
	if conversationTopicsAllUserOverridesAtLimit(unpinnedTopics) {
		t.Fatal("29 live user_override rows should not be classified as pinned at limit")
	}
	unpinnedSnap := &db.AssistantConversationTopicSnapshot{
		Board:  pinnedSnap.Board,
		Topics: unpinnedTopics,
	}
	if s.conversationTopicsBackoffActive(key, "sig-2-new-turn", unpinnedSnap, false) {
		t.Fatal("pinned-limit backoff did not release after an owner topic was deleted")
	}

	// Manual force refresh clears the backoff immediately even while still pinned.
	if s.conversationTopicsBackoffActive(key, "sig-1", pinnedSnap, true) {
		t.Fatal("force refresh did not bypass pinned-limit backoff")
	}
	if s.conversationTopicsBackoffActive(key, "sig-1", pinnedSnap, false) {
		t.Fatal("force refresh did not clear stored backoff entry")
	}

	// Non-pinned limit failure (e.g., >30 brand-new topics) still jumps to max backoff for the same signature,
	// but releases when a new signature arrives.
	delay = s.conversationTopicsRecordError(key, "sig-1", conversationTopicErrorBackoffMax, false)
	if delay != conversationTopicErrorBackoffMax {
		t.Fatalf("non-pinned limit failure delay = %s, want %s", delay, conversationTopicErrorBackoffMax)
	}
	if !s.conversationTopicsBackoffActive(key, "sig-1", unpinnedSnap, false) {
		t.Fatal("non-pinned limit backoff did not hold for identical signature")
	}
	if s.conversationTopicsBackoffActive(key, "sig-2-new-turn", unpinnedSnap, false) {
		t.Fatal("non-pinned limit backoff should release on a new signature")
	}

	// Non-limit error keeps the standard 30s -> 1m exponential schedule.
	s.conversationTopicsClearBackoff(key)
	if d1 := s.conversationTopicsRecordError(key, "sig-err", 0, false); d1 != conversationTopicErrorBackoffBase {
		t.Fatalf("first standard error delay = %s, want %s", d1, conversationTopicErrorBackoffBase)
	}
	if d2 := s.conversationTopicsRecordError(key, "sig-err", 0, false); d2 != 2*conversationTopicErrorBackoffBase {
		t.Fatalf("second standard error delay = %s, want %s", d2, 2*conversationTopicErrorBackoffBase)
	}
}

func TestConversationTopicsInvalidationIsConversationContent(t *testing.T) {
	if !conversationContentEvent(string(assistantwire.ConversationTopicsChanged)) {
		t.Fatal("a deleted conversation could replay its review invalidation")
	}
}
