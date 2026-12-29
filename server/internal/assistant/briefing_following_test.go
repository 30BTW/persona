//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/settings/timezone"
	"github.com/nwverse/persona/server/internal/prompts"
)

// A cold-start briefing loads the Inbox, then carries both lists to the model even when a card carries the other facts.
func TestBriefFactsIncludeInboxFollowUps(t *testing.T) {
	needsLarkLayer(t)
	e := newBriefEnv(t)
	setSettings(t, e.s, func(v *Settings) { v.Zone = timezone.Named("UTC") })
	waitNeedsYouIdle(t, e.s)
	e.setFeatures(FeishuFeatures{Main: true, Board: true, Pushes: true})
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	since, checkAt := now.Add(-25*time.Hour), now.Add(time.Hour)
	item := &record.InboxItem{
		ID: "inbox-follow", Title: "Inbox reply", Handling: &InboxHandling{State: record.HandlingWaiting, Since: &since},
		Follow: &InboxFollow{Who: "Reviewer", Next: "Ask for a reply", CheckAt: &checkAt, Checks: 2},
	}
	before := briefFollowingTestCopy([]record.InboxItem{*item})[0]
	e.s.inbox.Hold()
	e.s.inbox.look().Items()[item.ID] = item
	e.s.inbox.Release()

	facts := e.s.briefFactsAt(context.Background(), now, "")
	want := []prompts.BriefFollow{{Title: "Inbox reply", Who: "Reviewer", Next: "Ask for a reply"}}
	if !reflect.DeepEqual(facts.InboxWaiting, want) {
		t.Fatalf("InboxWaiting = %+v, want %+v", facts.InboxWaiting, want)
	}
	if !reflect.DeepEqual(facts.InboxDue, want) {
		t.Fatalf("InboxDue = %+v, want %+v", facts.InboxDue, want)
	}
	text := e.s.briefModelText(facts)
	if !facts.Card || !e.s.inbox.Loaded() {
		t.Fatalf("Card = %v, inbox loaded = %v; want a card and a completed cold-start load", facts.Card, e.s.inbox.Loaded())
	}
	if strings.Count(text, item.Title) < 2 || !strings.Contains(text, item.Follow.Who) || !strings.Contains(text, item.Follow.Next) ||
		!strings.Contains(text, "即使上面有卡片") {
		t.Fatalf("the model did not receive both follow-up facts with the card exception:\n%s", text)
	}
	if !reflect.DeepEqual(*item, before) {
		t.Fatalf("the briefing changed the item:\n got %+v\nwant %+v", *item, before)
	}
}
