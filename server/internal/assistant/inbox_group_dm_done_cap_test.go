//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/connector"
)

// A model may assign messages to a listed high-count direct-chat event; the ordinary write path reopens it.
func TestInboxGroupModelReopensDoneDMAtOrAboveCountCap(t *testing.T) {
	for _, tc := range []struct {
		name  string
		count int
	}{
		{name: "at cap", count: source.GroupDoneCountMax},
		{name: "above cap", count: source.GroupDoneCountMax + 25},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, h, open, done := groupDMJoinFixture(t, connector.GroupFallbackResult{})
			now := time.Now()
			open.UpdatedAt = now.Add(-time.Hour)
			done.UpdatedAt = now.Add(-30 * time.Minute)
			doneAt := done.UpdatedAt
			done.DoneAt, done.Count, done.Read = &doneAt, tc.count, true

			seen := map[string]groupEvent{}
			for _, event := range h.Service.groupEvents("lark", "chat:F1", "", nil) {
				seen[event.ID] = event
			}
			if _, ok := seen[done.ID]; !ok {
				t.Fatalf("done direct-chat candidate %s is missing: %+v", done.ID, seen)
			}
			var answer groupAnswer
			if err := json.Unmarshal([]byte(`{"assign":[{"message":"m1060","event":"lark:F1:900"},{"message":"m1061","event":"lark:F1:900"}],
				"events":[{"event":"lark:F1:900","title":"Release follow-up","summary":"New timing details","tier":"action","reason":"Needs a reply"}]}`), &answer); err != nil {
				t.Fatal(err)
			}
			plan, err := checkGroupAnswer(answer, g.batch.Group.New, seen)
			if err != nil {
				t.Fatalf("model answer rejected: %v", err)
			}
			h.Service.writeGroup(context.Background(), sourceOf(g), *g.batch, plan)

			if len(g.appends) != 1 || g.appends[0].Event != done.ID || g.appends[0].Continues != "" ||
				!slices.Equal(g.appends[0].Messages, []string{"m1060", "m1061"}) {
				t.Fatalf("appends %+v", g.appends)
			}
			if !done.Open() || done.DoneBy != "" || done.Read || done.Title != "Release follow-up" ||
				done.Summary != "New timing details" || done.Tier != record.TierAction || done.Reason != "Needs a reply" ||
				done.Count != tc.count+2 || done.Last != "1061" {
				t.Fatalf("reopened event %+v", done)
			}
			kinds := chainKinds(done)
			if len(kinds) < 2 || kinds[0] != record.ChainReceived || kinds[1] != ChainReopened {
				t.Fatalf("chain %v", kinds)
			}
			if len(h.Service.inbox.look().Items()) != 2 || h.Service.inbox.look().Items()["lark:F1:1060"] != nil {
				t.Fatalf("the model answer opened another event: %v", h.Service.inbox.look().Items())
			}
		})
	}
}

// The direct-chat fallback rewrite uses the same candidates and reopens a recent done event at the count cap.
func TestInboxGroupDMFallbackNewReopensDoneAtCountCap(t *testing.T) {
	g, h, open, done := groupDMJoinFixture(t, connector.GroupFallbackResult{})
	now := time.Now()
	open.UpdatedAt = now.Add(-time.Hour)
	done.UpdatedAt = now.Add(-30 * time.Minute)
	doneAt := done.UpdatedAt
	done.DoneAt, done.Count, done.Read = &doneAt, source.GroupDoneCountMax, true
	done.Summary, done.Reason, done.TriagedBy = "Original summary", "Original reason", "model"
	title := done.Title

	candidates := groupCandidateIDs(h.Service.groupEvents("lark", "chat:F1", "", nil))
	if !slices.Contains(candidates, done.ID) {
		t.Fatalf("done direct-chat candidate %s is missing: %v", done.ID, candidates)
	}
	plan := source.RulePlan(candidates, source.Plan("", "m1060", "m1061").Worded("Structural title", "", "").Ranked(record.TierAction, "", false))
	h.Service.writeGroup(context.Background(), sourceOf(g), *g.batch, plan)

	if len(plan.Events()) != 1 || plan.Events()[0].Event() != done.ID {
		t.Fatalf("rewritten plan %+v", plan)
	}
	if len(g.appends) != 1 || g.appends[0].Event != done.ID ||
		!slices.Equal(g.appends[0].Messages, []string{"m1060", "m1061"}) {
		t.Fatalf("appends %+v", g.appends)
	}
	if !done.Open() || done.DoneBy != "" || done.Read || done.Title != title || done.Summary != "Original summary" ||
		done.Tier != record.TierAction || done.TriagedBy != "model" || done.Count != source.GroupDoneCountMax+2 || done.Last != "1061" {
		t.Fatalf("reopened event %+v", done)
	}
	kinds := chainKinds(done)
	if len(kinds) < 2 || kinds[0] != record.ChainReceived || kinds[1] != ChainReopened {
		t.Fatalf("chain %v", kinds)
	}
	if open.Count != 1 || open.Last != "1051" || len(h.Service.inbox.look().Items()) != 2 || h.Service.inbox.look().Items()["lark:F1:1060"] != nil {
		t.Fatalf("the fallback rewrite touched another event: open %+v, items %v", open, h.Service.inbox.look().Items())
	}
}

// The complete fallback path must offer and reopen a recent high-count direct-chat event. Against the pre-fix
// predicate this fails before the append: the done event is withheld from group.fallback and the remaining open event
// becomes joinDMFallback's target instead.
func TestInboxGroupDMFallbackReopensDoneAtAndAboveCountCap(t *testing.T) {
	for _, count := range []int{source.GroupDoneCountMax, source.GroupDoneCountMax + 25} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			g, h, open, done := groupDMJoinFixture(t, connector.GroupFallbackResult{New: []connector.GroupNew{{
				Key: "follow-up", Messages: []string{"m1060", "m1061"}, RuleTier: connector.TierAction,
			}}})
			now := time.Now()
			open.UpdatedAt = now.Add(-time.Hour)
			done.UpdatedAt = now.Add(-30 * time.Minute)
			doneAt := done.UpdatedAt
			done.DoneAt, done.DoneBy, done.Count, done.Read = &doneAt, "user", count, true

			h.collectInbox(context.Background(), roundPoll)
			h.waitGrouping()

			if len(g.fallbacks) != 1 {
				t.Fatalf("fallback calls = %d, want 1", len(g.fallbacks))
			}
			offered := false
			for _, event := range g.fallbacks[0].Events {
				offered = offered || event.ID == done.ID && event.Done
			}
			if !offered {
				t.Errorf("done direct-chat event %s was not offered to fallback: %+v", done.ID, g.fallbacks[0].Events)
			}
			if len(g.appends) != 1 || g.appends[0].Event != done.ID ||
				!slices.Equal(g.appends[0].Messages, []string{"m1060", "m1061"}) {
				t.Fatalf("appends = %+v, want both messages appended to %s", g.appends, done.ID)
			}
			if !done.Open() || done.DoneBy != "" || done.Read || done.Count != count+2 || done.Last != "1061" ||
				done.Tier != record.TierAction {
				t.Fatalf("reopened done event = %+v", done)
			}
			if open.Count != 1 || open.Last != "1051" || len(h.Service.inbox.look().Items()) != 2 || h.Service.inbox.look().Items()["lark:F1:1060"] != nil {
				t.Fatalf("fallback touched another event: open = %+v, items = %v", open, h.Service.inbox.look().Items())
			}
			if kinds := chainKinds(done); len(kinds) < 2 || kinds[0] != record.ChainReceived || kinds[1] != ChainReopened {
				t.Fatalf("done event chain = %v", kinds)
			}
		})
	}
}
