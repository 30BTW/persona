package mcpserver

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/toolfold"
	"github.com/nwverse/persona/server/internal/wireids"
)

type sotaConnectionKey struct{}

var errSupersededCatalog = errors.New("MCP directory discovery was superseded")

// A connection owns one current directory and expansion. Manager revisions are opaque, so each read
// captures the local generation before dialing. An older read cannot replace a newer directory with a
// different revision. A short read retries; a watch resumes with the accepted cursor.
type sotaConnection struct {
	client  atomic.Pointer[assistantwire.SOTAClientBudget]
	mu      sync.Mutex
	base    toolSnapshot
	visible toolSnapshot
	binding uint64 // first generation of this resolved session and surface mode
}

func (s *sotaConnection) initializeBudget(name string, budget int) {
	client := assistantwire.CapabilityBudgetUnknown
	switch strings.ToLower(name) {
	case "antigravity", "antigravity-client":
		client = assistantwire.CapabilityBudgetAntigravity
	case "claude-code":
		client = assistantwire.CapabilityBudgetClaudeCode
	case "codex":
		client = assistantwire.CapabilityBudgetCodex
	}
	if budget == 0 && client == assistantwire.CapabilityBudgetClaudeCode {
		budget = 40_000
	}
	s.client.Store(&assistantwire.SOTAClientBudget{Client: client, BudgetBytes: toolfold.SOTADiscoveryBudget(max(0, min(budget, 128_000)))})
}

func (s *sotaConnection) clientBudget() *assistantwire.SOTAClientBudget {
	if s != nil {
		return s.client.Load()
	}
	return nil
}

func (s *sotaConnection) rememberAdvertisement(snapshot toolSnapshot) {
	client := s.client.Load()
	if client == nil {
		return
	}
	next := *client
	next.Advertised = nil
	if snapshot.SOTA != nil && snapshot.Session != "" && snapshot.Revision != "" {
		var used int
		for _, tool := range snapshot.Tools {
			used += definitionSize(tool)
		}
		next.Advertised = &assistantwire.SOTAClientAdvertisement{Session: wireids.SessionID(snapshot.Session), Revision: snapshot.Revision,
			UsedBytes: used, PromotedCount: len(snapshot.Promoted)}
	}
	s.client.CompareAndSwap(client, &next)
}

func sotaState(ctx context.Context) *sotaConnection {
	s, _ := ctx.Value(sotaConnectionKey{}).(*sotaConnection)
	return s
}

func (s *sotaConnection) budget() int {
	if client := s.clientBudget(); client != nil {
		return client.BudgetBytes
	}
	return 0
}

func (s *sotaConnection) current() toolSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.visible
}

func (s *sotaConnection) advertisedPromotions(ad toolSnapshot) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.base.Session == ad.Session && s.base.SOTA != nil && ad.Generation >= s.binding {
		return ad.Promoted
	}
	return nil
}

func (s *sotaConnection) beginDiscovery(previous toolSnapshot) (uint64, toolSnapshot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if previous.Revision != "" && previous.Generation == s.base.Generation {
		previous = s.base
	}
	return s.base.Generation, previous
}

func (s *sotaConnection) accept(generation uint64, next toolSnapshot) (toolSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	same := s.base.Generation != 0 && s.base.Revision == next.Revision && s.base.Session == next.Session &&
		(s.base.SOTA != nil) == (next.SOTA != nil)
	if generation != s.base.Generation {
		return toolSnapshot{}, errSupersededCatalog
	}
	next.Generation = s.base.Generation
	if !same {
		next.Generation++
	}
	if next.Session != s.base.Session || (next.SOTA != nil) != (s.base.SOTA != nil) {
		s.binding = next.Generation
	}
	var promotion []string
	if next.Session == s.base.Session && next.SOTA != nil {
		promotion = s.visible.Promoted
	}
	s.base = next
	s.visible = next
	if len(promotion) > 0 {
		s.visible = next.withPromotion(s.budget(), promotion)
	}
	return s.visible, nil
}

type sotaPromotion struct {
	source    toolSnapshot
	requested []string
	render    func([]string) map[string]any
}

// finishPromotion checks the directory under the same lock as discovery and commits only after its
// reply is sent. A stale search still returns its results for the compatibility envelope.
func (s *sotaConnection) finishPromotion(p sotaPromotion, send func(any) bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.base.SOTA == nil || p.source.Session != s.base.Session || p.source.Generation != s.base.Generation {
		send(p.render(nil))
		return false
	}
	next := s.base.withPromotion(s.budget(), p.requested)
	if !send(p.render(next.Promoted)) || slices.Equal(s.visible.Promoted, next.Promoted) {
		return false
	}
	s.visible = next
	return true
}
