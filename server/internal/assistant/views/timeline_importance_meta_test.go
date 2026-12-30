package views

import (
	"context"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// metaHistoryStore is the lightweight history store the highlight metadata fallback reads. It deliberately does not
// implement ConversationItemMeta, so the per-item fallback path is exercised, as the root memHistoryStore did.
type metaHistoryStore struct {
	mu      sync.Mutex
	history map[[2]string]string
	items   map[[2]string]map[string]logwire.Item
}

func newMetaHistoryStore() *metaHistoryStore {
	return &metaHistoryStore{
		history: map[[2]string]string{},
		items:   map[[2]string]map[string]logwire.Item{},
	}
}

func (s *metaHistoryStore) PutConversationPage(_ context.Context, p db.ConversationPage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := [2]string{p.MachineID, p.SessionID}
	if s.history[key] == "" {
		s.history[key] = p.History
		s.items[key] = map[string]logwire.Item{}
	}
	for _, item := range p.Items {
		s.items[key][item.ID] = logwire.Item{Item: item}
	}
	return nil
}

func (s *metaHistoryStore) ConversationHistory(_ context.Context, machine, sid string) (*db.ConversationHistory, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	history := s.history[[2]string{machine, sid}]
	if history == "" {
		return nil, nil
	}
	return &db.ConversationHistory{MachineID: machine, SessionID: sid, History: history}, nil
}

func (s *metaHistoryStore) ConversationItems(_ context.Context, _, _, _ string, _, _, _ int, _ bool) ([]logwire.Item, error) {
	return nil, nil
}

func (s *metaHistoryStore) ConversationItem(_ context.Context, machine, sid, history, itemID string) (*logwire.Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := [2]string{machine, sid}
	if s.history[key] != history {
		return nil, nil
	}
	row, ok := s.items[key][itemID]
	if !ok {
		return nil, nil
	}
	return &row, nil
}

var _ TimelineHistoryStore = (*metaHistoryStore)(nil)

func TestLogicalHighlightItemMetaProjectsFrozenSegment(t *testing.T) {
	const digest = "abcdef0123456789abcdef0123456789"
	const prefix = "segment:TwO:"
	end := 3
	conv := &db.LogicalConversation{Segments: []logwire.Segment{
		{ID: "one", Ordinal: 1, MachineID: "server", SessionID: "first", State: "retired"},
		{ID: "TwO", Ordinal: 2, MachineID: "server", SessionID: "second", State: "retired", Offset: 10, FrozenEnd: &end},
	}}
	st := newMetaHistoryStore()
	for sid, items := range map[string][]proto.Item{
		"first": {{ID: "line1#0", Role: "user", Kind: proto.KindText, Seq: 1, SourceFingerprint: digest}},
		"second": {
			{ID: "line1#0", Role: "user", Kind: proto.KindText, Seq: 1, SourceFingerprint: prefix + digest},
			{ID: "stable", Role: "user", Kind: proto.KindText, Seq: 2},
			{ID: "line3#0", Role: "user", Kind: proto.KindText, Seq: 3, SourceFingerprint: digest},
			{ID: "line4#0", Role: "user", Kind: proto.KindText, Seq: 4, SourceFingerprint: digest},
		},
	} {
		if err := st.PutConversationPage(t.Context(), db.ConversationPage{
			MachineID: "server", SessionID: sid, History: "history", Revision: 1, ThroughSeq: len(items), Tail: true, Items: items,
		}); err != nil {
			t.Fatal(err)
		}
	}
	inputs := []proto.UserInputPosition{{ID: "line1#0"}, {ID: prefix + "line1#0"}, {ID: prefix + "stable"}, {ID: prefix + "line3#0"}, {ID: prefix + "line4#0"}}
	got := (&Component{}).loadLogicalHighlightItemMeta(t.Context(), st, conv, inputs, nil)
	if len(got) != 4 || got["line1#0"].SourceFingerprint != digest || got[prefix+"line1#0"].SourceFingerprint != prefix+digest ||
		got[prefix+"stable"].Seq != 12 || got[prefix+"stable"].SourceFingerprint != "" ||
		got[prefix+"line3#0"].Seq != 13 || got[prefix+"line3#0"].SourceFingerprint != prefix+digest {
		t.Fatalf("incorrect projected highlight metadata or visible range: %+v", got)
	}
}
