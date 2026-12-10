package uiplacementshttp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/saved"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ConversationHeader carries the registered optional conversation actions.
const ConversationHeader assistantwire.UIPlacementRegionID = "core/conversation.header"

// ConversationTasks is the stable ID shared with the Web header.
const ConversationTasks assistantwire.UIPlacementID = "core/conversation.tasks"

const conversationFind assistantwire.UIPlacementID = "core/conversation.find"
const conversationTopics assistantwire.UIPlacementID = "core/conversation.topics"

const conversationTerminal assistantwire.UIPlacementID = "core/conversation.terminal"

const privateComposer assistantwire.UIPlacementRegionID = "core/composer.saved-prompts"

func publicRecommendation() assistantwire.UIPlacementRecommendation {
	return recommendation([]assistantwire.UIPlacementBucket{
		{
			Scope: "global", RegionID: ConversationHeader,
			Entries: []assistantwire.UIPlacementEntry{
				{ID: ConversationTasks, Binding: &assistantwire.UIPlacementBinding{Hosts: []string{"web"}},
					Visibility: assistantwire.UIPlacementVisibilityPinned},
				{ID: conversationTopics, Binding: &assistantwire.UIPlacementBinding{Hosts: []string{"harmony"}},
					Visibility: assistantwire.UIPlacementVisibilityMore},
				{ID: conversationFind, Binding: &assistantwire.UIPlacementBinding{Hosts: []string{"android"}},
					Visibility: assistantwire.UIPlacementVisibilityMore},
				// Apple already ships this action. The accepted legacy baseline stays frozen and the native
				// affordance supplies its default until the owner adopts the binding.
				{ID: conversationTerminal, Binding: &assistantwire.UIPlacementBinding{Hosts: []string{"ios", "macos"}},
					Visibility: assistantwire.UIPlacementVisibilityMore},
			},
		},
		{
			Scope: "compact", RegionID: ConversationHeader,
			Entries: []assistantwire.UIPlacementEntry{{ID: ConversationTasks, Visibility: assistantwire.UIPlacementVisibilityMore}},
		},
		{
			Scope: "macos:regular", RegionID: ConversationHeader,
			Entries: []assistantwire.UIPlacementEntry{{ID: conversationTerminal, Visibility: assistantwire.UIPlacementVisibilityPinned}},
		},
	})
}

func privateRecommendation(ctx context.Context, store Store) (assistantwire.UIPlacementRecommendation, error) {
	ids, err := saved.PromptIDs(ctx, store)
	if err != nil {
		return assistantwire.UIPlacementRecommendation{}, err
	}
	entries := make([]assistantwire.UIPlacementEntry, len(ids))
	for i, id := range ids {
		// The namespace gives the composer one fixed action for the referenced prompt.
		entries[i] = assistantwire.UIPlacementEntry{
			ID:         assistantwire.UIPlacementID("saved-prompt/fill_draft/" + id),
			Binding:    &assistantwire.UIPlacementBinding{Hosts: []string{"web"}},
			Visibility: assistantwire.UIPlacementVisibilityMore,
		}
	}
	return recommendation([]assistantwire.UIPlacementBucket{{Scope: "global", RegionID: privateComposer, Entries: entries}}), nil
}

func recommendation(baseline []assistantwire.UIPlacementBucket) assistantwire.UIPlacementRecommendation {
	rec := assistantwire.UIPlacementRecommendation{Baseline: baseline}
	encoded, _ := json.Marshal(rec)
	digest := sha256.Sum256(encoded)
	rec.Digest = hex.EncodeToString(digest[:])
	return rec
}
