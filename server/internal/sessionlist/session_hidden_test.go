package sessionlist

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// SessionHidden rows stay out of default paged lists, counts, and searches,
// and appear only when IncludeHidden is explicitly requested (without archiving).
func TestSessionHiddenExcludedByDefaultAndIncludedOnOptIn(t *testing.T) {
	var index Index
	now := time.Now().UTC()
	normal := proto.Session{MachineID: "box", SessionID: "s-normal", Agent: "claude", Title: "Normal chat", State: proto.StateIdle, UpdatedAt: now}
	hidden := proto.Session{MachineID: "box", SessionID: "s-hidden", Agent: "claude", Title: "Private chat", State: proto.StateNeedsYou, UpdatedAt: now}
	hidden.SetSessionHidden(true)

	encode := func(s *proto.Session) Item {
		raw, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		return IndexedRow(s.MachineID, ListID(s.MachineID, s.SessionID), s, false, "assistant", "", "", proto.SessionChildren{}, raw, Item{})
	}
	index.Replace("box", []Item{encode(&normal), encode(&hidden)})

	// Default read omits s-hidden from both rows and counts.
	def := mustQuery(t, &index, Options{Limit: 50})
	if def.Total != 1 || len(def.Sessions) != 1 {
		t.Fatalf("default page = total:%d len:%d, want 1", def.Total, len(def.Sessions))
	}
	counts, err := index.Counts(Options{})
	if err != nil || counts.Total != 1 || counts.State[proto.StateNeedsYou] != 0 {
		t.Fatalf("default counts = %+v err=%v", counts, err)
	}

	// Default search also omits s-hidden.
	sctx := &SearchContext{
		Document: func(i Item) (SearchDocument, error) {
			var s proto.Session
			if raw, ok := i.Full.(json.RawMessage); ok {
				_ = json.Unmarshal(raw, &s)
			}
			return SearchDocument{Title: s.Title, State: s.State}, nil
		},
		MachineNames: map[string]string{"box": "Box"},
		Pinned:       map[string]bool{},
		Errors:       map[string]bool{},
		Now:          now,
	}
	searched := mustQuery(t, &index, Options{Limit: 50, Search: "Private", SearchContext: sctx})
	if searched.Total != 0 || len(searched.Sessions) != 0 {
		t.Fatalf("default search returned hidden session: %+v", searched)
	}
	revealedSearch := mustQuery(t, &index, Options{Limit: 50, Search: "Private", SearchContext: sctx, IncludeHidden: true})
	if revealedSearch.Total != 1 || len(revealedSearch.Sessions) != 1 {
		t.Fatalf("include_hidden search = total:%d len:%d, want 1", revealedSearch.Total, len(revealedSearch.Sessions))
	}

	// Explicit IncludeHidden returns both s-normal and s-hidden.
	revealed := mustQuery(t, &index, Options{Limit: 50, IncludeHidden: true})
	if revealed.Total != 2 || len(revealed.Sessions) != 2 {
		t.Fatalf("include_hidden page = total:%d len:%d, want 2", revealed.Total, len(revealed.Sessions))
	}
	revCounts, err := index.Counts(Options{IncludeHidden: true})
	if err != nil || revCounts.Total != 2 || revCounts.State[proto.StateNeedsYou] != 1 {
		t.Fatalf("include_hidden counts = %+v err=%v", revCounts, err)
	}
}
