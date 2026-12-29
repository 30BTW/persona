package integration_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

// realGraphItem builds a fully populated InboxItem whose reference fields all point
// at distinct backing storage. It exercises the reflection kernel against the real
// root type graph (the subpackage test imports the root only from its external test
// package, so the production direction stays root -> inboxread).
func realGraphItem() record.InboxItem {
	at := time.Date(2026, 12, 17, 8, 0, 0, 0, time.UTC)
	return record.InboxItem{
		ID:           "item-1",
		Source:       "lark",
		Title:        "Title",
		Meta:         json.RawMessage(`{"n":1}`),
		ExternalPath: []assistantwire.ExternalRef{{}},
		MergedFrom:   []assistant.InboxMergeRef{{ID: "m1"}},
		Follow:       &assistant.InboxFollow{Who: "w", Next: "n", CheckAt: &at},
		Agent: &record.InboxAgent{
			State:          record.AgentDrafted,
			Lost:           []string{"sid"},
			StartedAt:      &at,
			SpawnedTodoIDs: []string{"todo-1"},
		},
		OwnerResponse:       &connectorwire.OwnerResponse{Kind: "reply", Position: "p"},
		ReplyContentSources: []string{"src-1"},
		Translations:        map[string]*assistant.InboxTranslation{"en": {Subject: "s", Text: "body"}},
		Chain:               []record.InboxChainEntry{{Kind: "received", Link: &record.InboxChainLink{SessionID: "s1"}}},
		SuggestionAttempts:  []*record.InboxSuggestionAttempt{{Mentions: []assistant.InboxMention{{Name: "m"}}, Proposal: &record.InboxSuggestion{Text: "z", Mentions: []assistant.InboxMention{{Name: "x"}}}}},
		ReplyPolicy:         &record.InboxReplyPolicySnapshot{Category: "c"},
	}
}

func TestCloneRealItemGraphIsIndependent(t *testing.T) {
	src := realGraphItem()
	cp := inboxread.Clone(src)

	cp.Meta[0] = '['
	if string(src.Meta) != `{"n":1}` {
		t.Fatalf("Meta shared: %s", src.Meta)
	}
	cp.Agent.Lost[0] = "changed"
	if src.Agent.Lost[0] != "sid" {
		t.Fatal("Agent.Lost shared")
	}
	cp.Agent.SpawnedTodoIDs[0] = "changed"
	if src.Agent.SpawnedTodoIDs[0] != "todo-1" {
		t.Fatal("Agent.SpawnedTodoIDs shared")
	}
	cp.Agent.StartedAt = nil
	if src.Agent.StartedAt == nil {
		t.Fatal("Agent.StartedAt pointer shared")
	}
	cp.OwnerResponse.Position = "changed"
	if src.OwnerResponse.Position != "p" {
		t.Fatal("OwnerResponse shared")
	}
	cp.ReplyContentSources[0] = "changed"
	if src.ReplyContentSources[0] != "src-1" {
		t.Fatal("ReplyContentSources shared")
	}
	cp.Translations["en"].Subject = "changed"
	if src.Translations["en"].Subject != "s" {
		t.Fatal("Translations shared")
	}
	cp.Chain[0].Link.SessionID = "changed"
	if src.Chain[0].Link.SessionID != "s1" {
		t.Fatal("Chain link shared")
	}
	cp.SuggestionAttempts[0].Proposal.Mentions[0].Name = "changed"
	if src.SuggestionAttempts[0].Proposal.Mentions[0].Name != "x" {
		t.Fatal("nested suggestion mentions shared")
	}
	cp.MergedFrom[0].ID = "changed"
	if src.MergedFrom[0].ID != "m1" {
		t.Fatal("MergedFrom shared")
	}
	cp.ExternalPath[0] = assistantwire.ExternalRef{}
	cp.Follow.CheckAt = nil
	if src.Follow.CheckAt.IsZero() {
		t.Fatal("Follow.CheckAt shared")
	}
}

func TestCloneRealItemGraphConcurrent(t *testing.T) {
	src := realGraphItem()
	const goroutines = 16
	const iterations = 200
	done := make(chan struct{}, goroutines)
	for g := 0; g < goroutines; g++ {
		go func() {
			defer func() { done <- struct{}{} }()
			for i := 0; i < iterations; i++ {
				cp := inboxread.Clone(src)
				cp.Chain[0].Link.SessionID = "write"
				cp.Translations["en"].Subject = "write"
				cp.SuggestionAttempts[0].Proposal.Text = "write"
				_ = cp.ID
			}
		}()
	}
	for g := 0; g < goroutines; g++ {
		<-done
	}
	// The source must be untouched after all concurrent clones and mutations.
	if src.Chain[0].Link.SessionID != "s1" ||
		src.Translations["en"].Subject != "s" || src.SuggestionAttempts[0].Proposal.Text != "z" {
		t.Fatal("concurrent clones mutated the source")
	}
}

func TestListedReturnsDeepIndependentClone(t *testing.T) {
	at := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	doneAt := at.Add(time.Minute)
	src := record.InboxItem{
		ID:         "listed-1",
		Source:     "github",
		Kind:       "pr",
		Title:      "PR #1",
		UpdatedAt:  at,
		Last:       "m1",
		DoneAt:     &doneAt,
		DoneBy:     "user",
		Lark:       &assistant.InboxLark{FeedID: "oc_1", SenderID: "ou_1"},
		Parent:     &record.InboxParent{Kind: ledger.ParentInbox, ID: "parent-1", By: ledger.ParentByUser},
		MergedFrom: []assistant.InboxMergeRef{{ID: "m-1", Title: "merged"}},
		Follow:     &assistant.InboxFollow{Who: "alice", Next: "check", CheckAt: &at},
		Connector: &assistant.InboxConnector{
			Thread: "t-1",
			Tags:   []connector.Tag{{Key: connector.TagRepo, Name: "repo", Value: "nwverse/persona"}},
			OwnerPromise: &connectorwire.OwnerPromise{
				ChatID:    "oc_example_group",
				TopicID:   "omt_example_topic",
				RequestID: "om_example_request",
			},
		},
		Agent: &record.InboxAgent{
			State:   record.AgentDrafted,
			Draft:   "looks good",
			Changes: []assistant.DocChange{{Ref: "r1", Field: "status", Value: "done"}},
		},
		Suggestion: &record.InboxSuggestion{
			Version:      1,
			Kind:         record.SuggestReply,
			Text:         "reply",
			Conversation: &assistant.SessionRef{MachineID: "mac", SessionID: "sess-1"},
			Mentions:     []assistant.InboxMention{{Name: "bob", ID: "u1"}},
		},
		Chain: []record.InboxChainEntry{{
			ID:       "c1",
			At:       at,
			Kind:     record.ChainReceived,
			Text:     "received",
			Link:     &record.InboxChainLink{Type: assistant.LinkSession, SessionID: "sess-1"},
			Messages: []assistant.InboxChainMessage{{Sender: "alice", Text: "hello"}},
		}},
		Related:      []record.InboxRelated{{ID: "rel-1", Title: "Related", Source: "lark"}},
		Translations: map[string]*assistant.InboxTranslation{"en": {Subject: "Subj", Preview: "Prev", Of: "m1"}},
		Mail:         &record.InboxMail{AccountID: "acc", UIDs: []uint32{7, 9}},
		Moment:       &assistant.InboxMoment{Notices: []string{"n1"}},
		ExternalPath: []assistantwire.ExternalRef{{}},
	}

	got := src.Listed()

	if got.Connector == nil || got.Connector.OwnerPromise != nil {
		t.Fatalf("Listed() exposed Connector.OwnerPromise: %+v", got.Connector)
	}
	if src.Connector.OwnerPromise == nil || src.Connector.OwnerPromise.ChatID != "oc_example_group" ||
		src.Connector.OwnerPromise.TopicID != "omt_example_topic" || src.Connector.OwnerPromise.RequestID != "om_example_request" {
		t.Fatalf("Listed() mutated source Connector.OwnerPromise: %+v", src.Connector.OwnerPromise)
	}

	*got.DoneAt = doneAt.Add(time.Hour)
	got.Lark.FeedID = "MUTATED"
	got.Parent.ID = "MUTATED"
	got.MergedFrom[0].ID = "MUTATED"
	*got.Follow.CheckAt = at.Add(time.Hour)
	got.Connector.Tags[0].Value = "MUTATED"
	got.Agent.Changes[0].Value = "MUTATED"
	got.Suggestion.Conversation.SessionID = "MUTATED"
	got.Suggestion.Mentions[0].Name = "MUTATED"
	got.Chain[0].Link.SessionID = "MUTATED"
	got.Chain[0].Messages[0].Text = "MUTATED"
	got.Related[0].Title = "MUTATED"
	got.Translations["en"].Subject = "MUTATED"
	got.Mail.UIDs[0] = 999
	got.Moment.Notices[0] = "MUTATED"

	if !src.DoneAt.Equal(doneAt) {
		t.Fatalf("DoneAt leaked: %v", src.DoneAt)
	}
	if src.Lark.FeedID != "oc_1" {
		t.Fatalf("Lark leaked: %q", src.Lark.FeedID)
	}
	if src.Parent.ID != "parent-1" {
		t.Fatalf("Parent leaked: %q", src.Parent.ID)
	}
	if src.MergedFrom[0].ID != "m-1" {
		t.Fatalf("MergedFrom leaked: %q", src.MergedFrom[0].ID)
	}
	if !src.Follow.CheckAt.Equal(at) {
		t.Fatalf("Follow.CheckAt leaked: %v", src.Follow.CheckAt)
	}
	if src.Connector.Tags[0].Value != "nwverse/persona" {
		t.Fatalf("Connector.Tags leaked: %q", src.Connector.Tags[0].Value)
	}
	if src.Agent.Changes[0].Value != "done" {
		t.Fatalf("Agent.Changes leaked: %q", src.Agent.Changes[0].Value)
	}
	if src.Suggestion.Conversation.SessionID != "sess-1" || src.Suggestion.Mentions[0].Name != "bob" {
		t.Fatalf("Suggestion nested fields leaked: %+v", src.Suggestion)
	}
	if src.Chain[0].Link.SessionID != "sess-1" || src.Chain[0].Messages[0].Text != "hello" {
		t.Fatalf("Chain nested fields leaked: %+v", src.Chain[0])
	}
	if src.Related[0].Title != "Related" || src.Translations["en"].Subject != "Subj" ||
		src.Mail.UIDs[0] != 7 || src.Moment.Notices[0] != "n1" {
		t.Fatal("other listed nested fields leaked back to source")
	}
}
