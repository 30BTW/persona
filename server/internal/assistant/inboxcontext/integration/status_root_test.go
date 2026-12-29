package integration_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
)

func TestInboxStatus(t *testing.T) {
	done := time.Now()
	cases := []struct {
		name string
		it   record.InboxItem
		want string
	}{
		{"untriaged", record.InboxItem{}, assistant.StatusAction},
		{"fyi", record.InboxItem{Tier: record.TierFYI}, assistant.StatusFYI},
		{"noise", record.InboxItem{Tier: assistant.TierNoise, Handling: &assistant.InboxHandling{State: record.HandlingLooking}}, record.StatusNoise},
		{"looking", record.InboxItem{Tier: record.TierAction, Handling: &assistant.InboxHandling{State: record.HandlingLooking}}, assistant.StatusWorking},
		{"urgent looking", record.InboxItem{Tier: record.TierAction, Urgent: true, Handling: &assistant.InboxHandling{State: record.HandlingLooking}}, assistant.StatusAction},
		{"agent", record.InboxItem{Tier: record.TierAction, Handling: &assistant.InboxHandling{State: record.HandlingAgent}}, assistant.StatusWorking},
		{"waiting", record.InboxItem{Tier: record.TierAction, Urgent: true, Handling: &assistant.InboxHandling{State: record.HandlingWaiting}}, assistant.StatusWorking},
		{"urgent supervisor follow", record.InboxItem{Tier: record.TierAction, Urgent: true, Last: "one", ExternalRouteOf: "one", ExternalAsked: "event", Handling: &assistant.InboxHandling{State: record.HandlingWaiting}}, assistant.StatusAction},
		{"failed", record.InboxItem{Tier: record.TierAction, Handling: &assistant.InboxHandling{State: assistant.HandlingFailed}}, assistant.StatusAction},
		{"suggestion", record.InboxItem{Tier: record.TierAction, Handling: &assistant.InboxHandling{State: record.HandlingDone}, Suggestion: &record.InboxSuggestion{Kind: record.SuggestReply}}, assistant.StatusAction},
		{"conclusion", record.InboxItem{Tier: record.TierFYI, Handling: &assistant.InboxHandling{State: record.HandlingDone}, Suggestion: &record.InboxSuggestion{Kind: assistant.SuggestConclusion}}, assistant.StatusFYI},
		{"done", record.InboxItem{Tier: record.TierAction, DoneAt: &done}, ""},
	}
	for _, c := range cases {
		handlingState := ""
		hasHandling := c.it.Handling != nil
		if hasHandling {
			handlingState = c.it.Handling.State
		}
		open := c.it.DoneAt == nil && c.it.MergedInto == ""
		externalReview := c.it.Last != "" && c.it.ExternalRouteOf == c.it.Last && c.it.ExternalAsked != ""
		urgent := c.it.Urgent && (handlingState != record.HandlingWaiting || externalReview)
		hasSuggestion := c.it.Suggestion != nil
		suggestionKind := ""
		if hasSuggestion {
			suggestionKind = c.it.Suggestion.Kind
		}
		got := inboxcontext.ItemStatus(open, c.it.Tier, hasSuggestion, suggestionKind, hasHandling, handlingState, urgent)
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
