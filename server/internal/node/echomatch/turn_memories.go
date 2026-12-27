package echomatch

import (
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	turnMemoryTTL     = 2 * time.Hour
	turnMemoryMaxSize = 512
)

type turnMemoryEntry struct {
	items proto.TurnMemoryInjections
	at    time.Time
}

type turnKey struct {
	scope, client string
}

// TurnMemories holds delivered snapshots for one node, partitioned by echo scope.
type TurnMemories struct {
	mu      sync.Mutex
	entries map[turnKey]turnMemoryEntry
}

// Record publishes a delivered turn. An empty snapshot clears a previous delivery.
func (s *TurnMemories) Record(scope, clientMsgID string, mem proto.TurnMemoryInjections, now time.Time) {
	id := turnKey{scope, strings.TrimSpace(clientMsgID)}
	if id.scope == "" || id.client == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(mem) == 0 {
		delete(s.entries, id)
		return
	}
	if s.entries == nil {
		s.entries = make(map[turnKey]turnMemoryEntry)
	}
	s.entries[id] = turnMemoryEntry{items: mem.Clone(), at: now}
	s.pruneLocked(now)
}

func (s *TurnMemories) pruneLocked(now time.Time) {
	for k, v := range s.entries {
		if now.Sub(v.at) > turnMemoryTTL {
			delete(s.entries, k)
		}
	}
	for len(s.entries) > turnMemoryMaxSize {
		var oldestKey turnKey
		var oldestAt time.Time
		first := true
		for k, v := range s.entries {
			if first || v.at.Before(oldestAt) {
				oldestKey, oldestAt, first = k, v.at, false
			}
		}
		delete(s.entries, oldestKey)
	}
}

// Apply overlays only eligible user messages from the same runtime or transcript scope.
func (s *TurnMemories) Apply(scope string, items []proto.Item, now time.Time) []proto.Item {
	if scope == "" || len(items) == 0 {
		return items
	}
	var out map[string][]proto.TurnMemoryInjection
	s.mu.Lock()
	for _, it := range items {
		if !eligibleMemoryItem(it) || out[it.ClientMsgID] != nil {
			continue
		}
		key := turnKey{scope, it.ClientMsgID}
		e, ok := s.entries[key]
		if !ok {
			continue
		}
		if now.Sub(e.at) > turnMemoryTTL {
			delete(s.entries, key)
			continue
		}
		if out == nil {
			out = make(map[string][]proto.TurnMemoryInjection)
		}
		out[it.ClientMsgID] = e.items.Clone()
	}
	s.mu.Unlock()
	return ApplyMemoryInjections(items, out)
}

func eligibleMemoryItem(it proto.Item) bool {
	return it.Role == "user" && it.Kind == proto.KindText && it.ClientMsgID != "" && len(it.MemoryInjections) == 0 && !it.Withdrawn && it.Source == nil && it.Injected == nil
}
