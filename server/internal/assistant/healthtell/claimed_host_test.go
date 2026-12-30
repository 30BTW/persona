package healthtell

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/healthhost"
)

const draftCardResponse = `{"ok":true,"result":"drafted","draft":{"card_id":"card-1","version":1,"conversation_id":"conv-1","view":{"title":"Strength","sections":[]}}}`

type draftViewStore struct {
	views.ViewStore
	readErr       error
	createErr     error
	feedLookupErr error
	created       int
	row           *db.AssistantViewRow
	feed          db.FeedRow
}

func (s *draftViewStore) AssistantView(context.Context, string, string) (*db.AssistantViewRow, error) {
	if s.readErr != nil {
		return nil, s.readErr
	}
	if s.row == nil {
		return nil, db.ErrAssistantViewNotFound
	}
	return s.row, nil
}

func (s *draftViewStore) CreateAssistantView(_ context.Context, row db.AssistantViewRow, feed db.FeedRow) error {
	if s.createErr != nil {
		return s.createErr
	}
	s.created++
	s.row, s.feed = &row, feed
	return nil
}

func (s *draftViewStore) FeedByRef(context.Context, string, []string, int) ([]db.FeedRow, error) {
	if s.feedLookupErr != nil {
		return nil, s.feedLookupErr
	}
	return []db.FeedRow{s.feed}, nil
}

type draftViewWithFeedFailure struct {
	views.ViewStore
	err error
}

func (s draftViewWithFeedFailure) CreateAssistantViewWithFeed(context.Context, db.AssistantViewRow, *db.FeedRow) error {
	return s.err
}

type draftCausalFailure struct {
	views.ViewStore
	err error
}

func (s draftCausalFailure) NextFeedCausal(context.Context, string) (int64, int64, error) {
	return 0, 0, s.err
}

func draftToolFixture(t *testing.T, store views.ViewStore, body string) (*Component, *causalClaimHost, healthhost.ToolCall) {
	t.Helper()
	c, h, _ := newFake(t)
	source := &causalHealthSource{status: claimedHealthStatus(), body: body}
	host := &causalClaimHost{reportClaimHost: &reportClaimHost{fakeHost: h, transport: source}, viewStore: store}
	c.SetClaimHost(host)
	call := healthhost.ToolCall{Name: healthhost.StrengthTool, Machine: "mac", Session: "conv-1", Args: json.RawMessage(`{"action":"draft"}`)}
	return c, host, call
}

func TestClaimedDraftCardPersistenceFailure(t *testing.T) {
	storageErr := errors.New("simulated storage failure")
	tests := []struct {
		name  string
		body  string
		store views.ViewStore
		log   string
	}{
		{"missing card ID", strings.Replace(draftCardResponse, `"card_id":"card-1",`, "", 1), &draftViewStore{}, "missing"},
		{"missing view", strings.Replace(draftCardResponse, `,"view":{"title":"Strength","sections":[]}`, "", 1), &draftViewStore{}, "missing"},
		{"null view", strings.Replace(draftCardResponse, `{"title":"Strength","sections":[]}`, "null", 1), &draftViewStore{}, "missing"},
		{"wrong conversation", strings.Replace(draftCardResponse, "conv-1", "other-conv", 1), &draftViewStore{}, "conversation mismatch"},
		{"missing store", draftCardResponse, nil, "store"},
		{"read", draftCardResponse, &draftViewStore{readErr: storageErr}, "read: simulated storage failure"},
		{"causal anchor", draftCardResponse, draftCausalFailure{ViewStore: &draftViewStore{}, err: storageErr}, "causal anchor: simulated storage failure"},
		{"create", draftCardResponse, &draftViewStore{createErr: storageErr}, "create: simulated storage failure"},
		{"create with feed", draftCardResponse, draftViewWithFeedFailure{ViewStore: &draftViewStore{}, err: storageErr}, "create: simulated storage failure"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, host, call := draftToolFixture(t, tc.store, tc.body)
			result, err := c.Tool(t.Context(), call)
			if err == nil || result != "" {
				t.Fatalf("tool result = %q, err = %v, want an error and no success text", result, err)
			}
			if message := err.Error(); !strings.Contains(message, "confirmation card") ||
				!strings.Contains(message, "Open drafts") || strings.Contains(message, storageErr.Error()) {
				t.Fatalf("unexpected tool error %q", message)
			}
			if len(host.shown) != 0 {
				t.Fatalf("published a card after failed persistence: %+v", host.shown)
			}
			if logs := host.Logs(); len(logs) != 1 || !strings.Contains(logs[0], tc.log) {
				t.Fatalf("logs = %q, want %q", logs, tc.log)
			}
		})
	}
}

func TestClaimedDraftCardPersistsAndReplays(t *testing.T) {
	store := &draftViewStore{}
	c, host, call := draftToolFixture(t, store, draftCardResponse)
	if result, err := c.Tool(t.Context(), call); err != nil || result != "drafted" {
		t.Fatalf("first tool call = %q, %v", result, err)
	}
	if store.created != 1 || store.row.ID != "card-1" || store.row.Conversation != call.Session ||
		store.feed.Conversation != call.Session || store.feed.Ref != store.row.ID ||
		len(host.shown) != 1 || host.shown[0].ID != store.row.ID || host.shown[0].FeedID != store.feed.ID {
		t.Fatalf("created = %d, card = %+v, feed = %+v, shown = %+v", store.created, store.row, store.feed, host.shown)
	}

	// A feed lookup is optional once the primary view exists.
	store.feedLookupErr = errors.New("simulated feed lookup failure")
	if result, err := c.Tool(t.Context(), call); err != nil || result != "drafted" {
		t.Fatalf("replayed tool call = %q, %v", result, err)
	}
	if store.created != 1 || len(host.shown) != 2 || host.shown[1].ID != store.row.ID {
		t.Fatalf("replay created %d total cards and showed %+v", store.created, host.shown)
	}
}

func TestClaimedHealthToolWithoutDraftNeedsNoViewStore(t *testing.T) {
	c, host, call := draftToolFixture(t, nil, `{"ok":true,"result":"found"}`)
	call.Args = json.RawMessage(`{"action":"find"}`)
	if result, err := c.Tool(t.Context(), call); err != nil || result != "found" || len(host.shown) != 0 {
		t.Fatalf("tool result = %q, err = %v, shown = %+v", result, err, host.shown)
	}
}
