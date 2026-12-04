//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"testing"
	"time"
)

func TestFeedPaginationCursorRoundtrip(t *testing.T) {
	s, _ := newTaskService(t)
	old := time.Now().UTC().Add(-3 * time.Hour)
	since, changed := old.Add(time.Hour), old.Add(2*time.Hour)
	body, _ := json.Marshal(map[string]any{"draft": "Old progress", "dismissed_at": changed, "dismissal_id": "synthetic-decision", "dismissal_updated_at": changed})
	s.tasks.mu.Lock()
	// Reverse insertion order also verifies store-less (at,id) ordering and
	// tie-breaking, rather than relying on the map's append order.
	for i := 499; i >= 0; i-- {
		s.tasks.feed["page-chat"] = append(s.tasks.feed["page-chat"], FeedItem{ID: fmt.Sprintf("page-%03d", i), Conversation: "page-chat", At: old, Kind: feedMessage, Body: body})
	}
	s.tasks.feed["page-chat"] = append(s.tasks.feed["page-chat"], FeedItem{ID: "new-progress", Conversation: "page-chat", At: since.Add(time.Minute), Kind: feedMessage, Body: json.RawMessage(`{"draft":"New progress"}`)})
	s.tasks.mu.Unlock()
	path := "/api/v1/assistant/conversations/page-chat/feed"
	code, first := inboxCall(t, s, "GET", path+"?paginate=1&since="+url.QueryEscape(since.Format(time.RFC3339Nano)), "")
	if code != 200 {
		t.Fatalf("first page: %d %v", code, first)
	}
	items := pageItems(t, first)
	cursor, ok := first["next_cursor"].(string)
	if len(items) != 500 || !ok || cursor == "" || items[0].ID != "page-000" || items[499].ID != "page-499" {
		t.Fatalf("first page: %d items, cursor %q", len(items), cursor)
	}
	window, err := parseFeedCursor(cursor, "page-chat")
	if err != nil || !window.Since.Equal(since) {
		t.Fatalf("cursor window: %+v %v", window, err)
	}
	s.tasks.mu.Lock()
	s.tasks.feed["page-chat"] = append(s.tasks.feed["page-chat"], FeedItem{ID: "after-window", Conversation: "page-chat", At: window.Until.Add(time.Second), Kind: feedMessage})
	s.tasks.mu.Unlock()
	code, second := inboxCall(t, s, "GET", path+"?cursor="+url.QueryEscape(cursor), "")
	more := pageItems(t, second)
	if code != 200 || len(more) != 1 || more[0].ID != "new-progress" || second["next_cursor"] != "" {
		t.Fatalf("second page: %d %v", code, second)
	}
	if len(items)+len(more) != 501 {
		t.Fatal("updated old cards starved new progress")
	}
	_, legacy := inboxCall(t, s, "GET", path+"?since="+url.QueryEscape(since.Format(time.RFC3339Nano)), "")
	if _, present := legacy["next_cursor"]; present {
		t.Fatal("legacy response acquired pagination fields")
	}
	for _, query := range []string{"cursor=", "cursor=invalid", "cursor=" + url.QueryEscape(cursor) + "&since=" + url.QueryEscape(since.Format(time.RFC3339Nano))} {
		if code, _ := inboxCall(t, s, "GET", path+"?"+query, ""); code != 400 {
			t.Fatalf("invalid cursor query %q: %d", query, code)
		}
	}
	if code, _ := inboxCall(t, s, "GET", "/api/v1/assistant/conversations/other-chat/feed?cursor="+url.QueryEscape(cursor), ""); code != 400 {
		t.Fatalf("cross-conversation cursor: %d", code)
	}
}

func TestFeedPaginationRejectsInvalidCursorState(t *testing.T) {
	now := time.Now().UTC()
	base := feedCursor{Version: 1, Conversation: "chat", Until: now, AfterAt: now.Add(-time.Minute), AfterID: "synthetic-card"}
	for _, change := range []func(*feedCursor){
		func(c *feedCursor) { c.Version = 2 },
		func(c *feedCursor) { c.Until = time.Time{} },
		func(c *feedCursor) { c.AfterAt = c.Until.Add(time.Second) },
		func(c *feedCursor) { c.AfterID = "" },
		func(c *feedCursor) { c.Since = c.Until.Add(time.Second) },
	} {
		c := base
		change(&c)
		raw, _ := json.Marshal(c)
		if _, err := parseFeedCursor(base64.RawURLEncoding.EncodeToString(raw), "chat"); err == nil {
			t.Fatalf("accepted invalid cursor: %+v", c)
		}
	}
}

func TestFeedPaginationSnapshotZeroOmitsRepeatedSnapshotsOnContinuationPages(t *testing.T) {
	s, _ := newTaskService(t)
	setSettings(t, s, func(v *Settings) { v.Main = "page-chat" })
	now := time.Now().UTC()
	old := now.Add(-3 * time.Hour)
	since := old.Add(time.Hour)
	changed := old.Add(2 * time.Hour)
	body, _ := json.Marshal(map[string]any{"draft": "Old progress", "dismissed_at": changed, "dismissal_id": "synthetic-decision", "dismissal_updated_at": changed})

	// Seed a cross-conversation pending plan (hydrated into Main's snapshot) and a page-2-only plan.
	if err := s.savePlan(t.Context(), &TaskPlan{ID: "plan-pending-other", Conversation: "side-chat", State: planOpen, CreatedAt: old, UpdatedAt: old}); err != nil {
		t.Fatal(err)
	}
	if err := s.savePlan(t.Context(), &TaskPlan{ID: "plan-page-two", Conversation: "page-chat", State: planStarted, CreatedAt: since.Add(time.Minute), UpdatedAt: since.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	s.tasks.mu.Lock()
	for i := 499; i >= 0; i-- {
		s.tasks.feed["page-chat"] = append(s.tasks.feed["page-chat"], FeedItem{ID: fmt.Sprintf("page-%03d", i), Conversation: "page-chat", At: old, Kind: feedMessage, Body: body})
	}
	s.tasks.feed["page-chat"] = append(s.tasks.feed["page-chat"], FeedItem{ID: "plan-item-2", Conversation: "page-chat", At: since.Add(time.Minute), Kind: feedPlan, Ref: "plan-page-two"})
	s.tasks.mu.Unlock()

	path := "/api/v1/assistant/conversations/page-chat/feed"

	// First page ignores snapshot=0 (no cursor) and always returns the full conversation snapshot.
	code, first := inboxCall(t, s, "GET", path+"?paginate=1&snapshot=0&since="+url.QueryEscape(since.Format(time.RFC3339Nano)), "")
	if code != 200 {
		t.Fatalf("first page: %d %v", code, first)
	}
	cursor, _ := first["next_cursor"].(string)
	if cursor == "" {
		t.Fatalf("first page missing next_cursor: %v", first)
	}
	for _, key := range []string{"views", "view_actions", "view_blocks", "pending_plan_ids"} {
		if _, ok := first[key]; !ok {
			t.Fatalf("first page missing snapshot field %q", key)
		}
	}
	firstPlans, _ := first["plans"].(map[string]any)
	if firstPlans["plan-pending-other"] == nil {
		t.Fatalf("first page missing main pending plan: %v", firstPlans)
	}

	// Legacy continuation page (without snapshot=0) stays 100% compatible and keeps snapshot fields.
	code, legacySecond := inboxCall(t, s, "GET", path+"?cursor="+url.QueryEscape(cursor), "")
	if code != 200 {
		t.Fatalf("legacy second page: %d %v", code, legacySecond)
	}
	for _, key := range []string{"views", "view_actions", "view_blocks", "pending_plan_ids"} {
		if _, ok := legacySecond[key]; !ok {
			t.Fatalf("legacy continuation page lost snapshot field %q", key)
		}
	}
	legacyPlans, _ := legacySecond["plans"].(map[string]any)
	if legacyPlans["plan-pending-other"] == nil || legacyPlans["plan-page-two"] == nil {
		t.Fatalf("legacy continuation plans = %v", legacyPlans)
	}

	// Continuation page with snapshot=0 omits conversation-wide snapshot fields while keeping page-local items & plans.
	code, slimSecond := inboxCall(t, s, "GET", path+"?cursor="+url.QueryEscape(cursor)+"&snapshot=0", "")
	if code != 200 {
		t.Fatalf("slim second page: %d %v", code, slimSecond)
	}
	items := pageItems(t, slimSecond)
	if len(items) != 1 || items[0].ID != "plan-item-2" || slimSecond["next_cursor"] != "" {
		t.Fatalf("slim second page items/cursor: %d %v", len(items), slimSecond)
	}
	for _, key := range []string{"views", "view_actions", "view_blocks", "pending_plan_ids"} {
		if _, ok := slimSecond[key]; ok {
			t.Fatalf("slim continuation page unexpectedly carried snapshot field %q", key)
		}
	}
	slimPlans, _ := slimSecond["plans"].(map[string]any)
	if slimPlans["plan-page-two"] == nil {
		t.Fatalf("slim continuation page lost page-local plan: %v", slimPlans)
	}
	if slimPlans["plan-pending-other"] != nil {
		t.Fatalf("slim continuation page repeated main pending plan: %v", slimPlans)
	}
}
