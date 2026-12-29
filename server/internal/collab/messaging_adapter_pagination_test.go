package collab_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/collab"
	"github.com/nwverse/persona/server/internal/collabwire"
)

type controllableStore struct {
	*collab.MemoryStore
	mu             sync.Mutex
	hiddenGroups   map[collabwire.GroupID]bool
	findMessageErr error
	updateMsgErr   error
}

func newControllableStore() *controllableStore {
	return &controllableStore{
		MemoryStore:  collab.NewMemoryStore(),
		hiddenGroups: map[collabwire.GroupID]bool{},
	}
}

func (s *controllableStore) hideGroup(id collabwire.GroupID) {
	s.mu.Lock()
	s.hiddenGroups[id] = true
	s.mu.Unlock()
}

func (s *controllableStore) ListGroups(ctx context.Context) ([]collabwire.Group, error) {
	groups, err := s.MemoryStore.ListGroups(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.hiddenGroups) == 0 {
		return groups, nil
	}
	out := make([]collabwire.Group, 0, len(groups))
	for _, g := range groups {
		if !s.hiddenGroups[g.ID] {
			out = append(out, g)
		}
	}
	return out, nil
}

func (s *controllableStore) FindMessageByID(ctx context.Context, msgID collabwire.GroupMessageID) (collabwire.GroupMessage, bool, error) {
	s.mu.Lock()
	err := s.findMessageErr
	s.mu.Unlock()
	if err != nil {
		return collabwire.GroupMessage{}, false, err
	}
	return s.MemoryStore.FindMessageByID(ctx, msgID)
}

func (s *controllableStore) UpdateMessage(ctx context.Context, m collabwire.GroupMessage) error {
	s.mu.Lock()
	err := s.updateMsgErr
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return s.MemoryStore.UpdateMessage(ctx, m)
}

func seedOwnedGroups(t testing.TB, eng *collab.Engine, clock *fakeClock, ids []string) {
	t.Helper()
	ctx := context.Background()
	for _, id := range ids {
		clock.Advance(time.Second)
		if _, _, err := eng.CreateGroupWithMembers(ctx, collabwire.CreateGroupRequest{
			ID:            collabwire.GroupID(id),
			Name:          "Group " + id,
			Visibility:    collabwire.GroupVisibilityPrivate,
			DefaultPolicy: collabwire.RunPolicy{Mode: collabwire.RunPolicyModeLinear},
		}, []collabwire.AddMemberRequest{{
			ParticipantID: "p_owner",
			DisplayName:   "Owner",
			Kind:          collabwire.ParticipantKindHuman,
			Role:          collabwire.GroupMemberRoleOwner,
		}}); err != nil {
			t.Fatalf("CreateGroupWithMembers(%s): %v", id, err)
		}
	}
}

func TestMessagingAdapterConversationsPaginationResilience(t *testing.T) {
	t.Run("deleted cursor group advances to older groups instead of restarting from index 0", func(t *testing.T) {
		ctx := context.Background()
		clock := newFakeClock()
		store := newControllableStore()
		eng := collab.NewEngine(store, collab.WithClock(clock.Now))
		// Created oldest -> newest so sorted order (UpdatedAt DESC) is [g4, g3, g2, g1].
		seedOwnedGroups(t, eng, clock, []string{"g1", "g2", "g3", "g4"})
		adapter := collab.NewMessagingAdapter(eng, collab.WithOwnerParticipant("p_owner", "Owner"))

		p1, err := adapter.Conversations(ctx, ext.MessagingConversationsRequest{Limit: 2})
		if err != nil {
			t.Fatalf("page 1: %v", err)
		}
		if got := convIDs(p1.Conversations); !slices.Equal(got, []string{"g4", "g3"}) || p1.NextCursor == "" {
			t.Fatalf("page 1 = (%v, cursor=%q), want ([g4 g3], non-empty)", got, p1.NextCursor)
		}

		// The cursor boundary group disappears before page 2 is fetched.
		store.hideGroup("g3")

		p2, err := adapter.Conversations(ctx, ext.MessagingConversationsRequest{Limit: 2, Cursor: p1.NextCursor})
		if err != nil {
			t.Fatalf("page 2: %v", err)
		}
		if got := convIDs(p2.Conversations); !slices.Equal(got, []string{"g2", "g1"}) || p2.NextCursor != "" {
			t.Fatalf("page 2 after cursor removal = (%v, next=%q), want ([g2 g1], empty)", got, p2.NextCursor)
		}
	})

	t.Run("concurrent activity moving cursor group to top does not duplicate earlier groups or loop", func(t *testing.T) {
		ctx := context.Background()
		clock := newFakeClock()
		store := newControllableStore()
		eng := collab.NewEngine(store, collab.WithClock(clock.Now))
		// Sorted order: [g3, g2, g1].
		seedOwnedGroups(t, eng, clock, []string{"g1", "g2", "g3"})
		adapter := collab.NewMessagingAdapter(eng, collab.WithOwnerParticipant("p_owner", "Owner"))

		p1, err := adapter.Conversations(ctx, ext.MessagingConversationsRequest{Limit: 1})
		if err != nil {
			t.Fatalf("page 1: %v", err)
		}
		if got := convIDs(p1.Conversations); !slices.Equal(got, []string{"g3"}) || p1.NextCursor == "" {
			t.Fatalf("page 1 = (%v, cursor=%q), want ([g3], non-empty)", got, p1.NextCursor)
		}

		p2, err := adapter.Conversations(ctx, ext.MessagingConversationsRequest{Limit: 1, Cursor: p1.NextCursor})
		if err != nil {
			t.Fatalf("page 2: %v", err)
		}
		if got := convIDs(p2.Conversations); !slices.Equal(got, []string{"g2"}) || p2.NextCursor == "" {
			t.Fatalf("page 2 = (%v, cursor=%q), want ([g2], non-empty)", got, p2.NextCursor)
		}

		// New activity in g2 moves it ahead of g3.
		clock.Advance(10 * time.Second)
		if _, err := eng.PostMessage(ctx, collabwire.PostMessageRequest{
			GroupID:  "g2",
			SenderID: "p_owner",
			Text:     "hello",
		}); err != nil {
			t.Fatalf("PostMessage(g2): %v", err)
		}

		p3, err := adapter.Conversations(ctx, ext.MessagingConversationsRequest{Limit: 1, Cursor: p2.NextCursor})
		if err != nil {
			t.Fatalf("page 3: %v", err)
		}
		if got := convIDs(p3.Conversations); !slices.Equal(got, []string{"g1"}) || p3.NextCursor != "" {
			t.Fatalf("page 3 after cursor group bumped = (%v, next=%q), want ([g1], empty)", got, p3.NextCursor)
		}
	})

	t.Run("unknown legacy cursor returns empty page instead of restarting from index 0", func(t *testing.T) {
		ctx := context.Background()
		clock := newFakeClock()
		store := newControllableStore()
		eng := collab.NewEngine(store, collab.WithClock(clock.Now))
		seedOwnedGroups(t, eng, clock, []string{"g1", "g2"})
		adapter := collab.NewMessagingAdapter(eng, collab.WithOwnerParticipant("p_owner", "Owner"))

		p, err := adapter.Conversations(ctx, ext.MessagingConversationsRequest{Limit: 1, Cursor: "grp_removed"})
		if err != nil {
			t.Fatalf("Conversations with stale legacy cursor: %v", err)
		}
		if len(p.Conversations) != 0 || p.NextCursor != "" {
			t.Fatalf("got (%v, next=%q), want empty terminal page", convIDs(p.Conversations), p.NextCursor)
		}
	})
}

func TestMessagingAdapterReactionsErrorStatusCodes(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock()
	store := newControllableStore()
	eng := collab.NewEngine(store, collab.WithClock(clock.Now))
	seedOwnedGroups(t, eng, clock, []string{"g1"})

	res, err := eng.PostMessage(ctx, collabwire.PostMessageRequest{
		GroupID:  "g1",
		SenderID: "p_owner",
		Text:     "hello",
	})
	if err != nil {
		t.Fatalf("PostMessage: %v", err)
	}

	adapter := collab.NewMessagingAdapter(eng, collab.WithOwnerParticipant("p_owner", "Owner"))
	mux := http.NewServeMux()
	mux.Handle("/api/v1/messaging/collab/", adapter.Handler())
	srv := httptest.NewServer(mux)
	defer srv.Close()

	postReaction := func(body string) int {
		req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/messaging/collab/messages/"+string(res.Message.ID)+"/reactions", bytes.NewBufferString(body))
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatalf("do request: %v", err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}

	t.Run("FindMessageByID store error returns 502 instead of 404", func(t *testing.T) {
		store.mu.Lock()
		store.findMessageErr = errors.New("sqlite busy")
		store.mu.Unlock()
		defer func() {
			store.mu.Lock()
			store.findMessageErr = nil
			store.mu.Unlock()
		}()

		if got := postReaction(`{"key":"thumbsup"}`); got != http.StatusBadGateway {
			t.Fatalf("status = %d, want %d", got, http.StatusBadGateway)
		}
	})

	t.Run("ToggleReaction store error returns 502 instead of 400", func(t *testing.T) {
		store.mu.Lock()
		store.updateMsgErr = errors.New("disk i/o error")
		store.mu.Unlock()
		defer func() {
			store.mu.Lock()
			store.updateMsgErr = nil
			store.mu.Unlock()
		}()

		if got := postReaction(`{"key":"thumbsup"}`); got != http.StatusBadGateway {
			t.Fatalf("status = %d, want %d", got, http.StatusBadGateway)
		}
	})

	t.Run("empty reaction key still returns 400", func(t *testing.T) {
		if got := postReaction(`{"key":"   "}`); got != http.StatusBadRequest {
			t.Fatalf("status = %d, want %d", got, http.StatusBadRequest)
		}
	})
}

func TestMessagingAdapterConversationsPaginationProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ctx := context.Background()
		clock := newFakeClock()
		store := newControllableStore()
		eng := collab.NewEngine(store, collab.WithClock(clock.Now))

		nGroups := rapid.IntRange(1, 10).Draw(rt, "nGroups")
		limit := rapid.IntRange(1, 4).Draw(rt, "limit")
		allIDs := make([]string, nGroups)
		for i := range nGroups {
			id := fmt.Sprintf("grp_%02d", i)
			allIDs[i] = id
			// Allow equal timestamps to exercise tie-breaking by GroupID.
			if rapid.Bool().Draw(rt, fmt.Sprintf("advance_%d", i)) {
				clock.Advance(time.Second)
			}
			if _, _, err := eng.CreateGroupWithMembers(ctx, collabwire.CreateGroupRequest{
				ID:            collabwire.GroupID(id),
				Name:          "Group " + id,
				Visibility:    collabwire.GroupVisibilityPrivate,
				DefaultPolicy: collabwire.RunPolicy{Mode: collabwire.RunPolicyModeLinear},
			}, []collabwire.AddMemberRequest{{
				ParticipantID: "p_owner",
				DisplayName:   "Owner",
				Kind:          collabwire.ParticipantKindHuman,
				Role:          collabwire.GroupMemberRoleOwner,
			}}); err != nil {
				rt.Fatalf("CreateGroupWithMembers(%s): %v", id, err)
			}
		}

		adapter := collab.NewMessagingAdapter(eng, collab.WithOwnerParticipant("p_owner", "Owner"))
		seen := map[string]bool{}
		mutated := map[string]bool{}
		cursor := ""
		maxPages := nGroups + 2

		for pageNum := 0; ; pageNum++ {
			if pageNum > maxPages {
				rt.Fatalf("pagination did not terminate after %d pages (nGroups=%d limit=%d)", pageNum, nGroups, limit)
			}
			page, err := adapter.Conversations(ctx, ext.MessagingConversationsRequest{
				Limit:  limit,
				Cursor: cursor,
			})
			if err != nil {
				rt.Fatalf("page %d: %v", pageNum, err)
			}
			raw, err := json.Marshal(page)
			if err != nil {
				rt.Fatalf("marshal page: %v", err)
			}
			if err := wire.ValidateJSON("MessagingConversationPage", raw); err != nil {
				rt.Fatalf("schema violation on page %d: %v", pageNum, err)
			}
			if page.NextCursor != "" && url.QueryEscape(page.NextCursor) != page.NextCursor {
				rt.Fatalf("NextCursor %q is not query-safe without escaping", page.NextCursor)
			}
			for _, c := range page.Conversations {
				if seen[c.ID] {
					rt.Fatalf("duplicate conversation %q returned across pages (cursor=%q)", c.ID, cursor)
				}
				seen[c.ID] = true
			}
			if page.NextCursor == "" {
				break
			}
			cursor = page.NextCursor

			// Between pages, randomly mutate the last returned group (or another group):
			// either hide it or bump its UpdatedAt forward.
			switch rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("mut_%d", pageNum)) {
			case 1:
				target := page.Conversations[len(page.Conversations)-1].ID
				store.hideGroup(collabwire.GroupID(target))
				mutated[target] = true
			case 2:
				target := allIDs[rapid.IntRange(0, nGroups-1).Draw(rt, fmt.Sprintf("bumpIdx_%d", pageNum))]
				clock.Advance(5 * time.Second)
				if _, err := eng.PostMessage(ctx, collabwire.PostMessageRequest{
					GroupID:  collabwire.GroupID(target),
					SenderID: "p_owner",
					Text:     "update",
				}); err != nil {
					rt.Fatalf("PostMessage(%s): %v", target, err)
				}
				mutated[target] = true
			}
		}

		for _, id := range allIDs {
			if !mutated[id] && !seen[id] {
				rt.Fatalf("unmutated group %q was skipped during pagination", id)
			}
		}
	})
}

func convIDs(convs []wire.MessagingConversation) []string {
	out := make([]string, len(convs))
	for i, c := range convs {
		out[i] = c.ID
	}
	return out
}
