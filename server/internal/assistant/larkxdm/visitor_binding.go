package larkxdm

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Only the dispatching manager can confirm a fresh runtime ID. A lost call or
// restart forgets the pending challenge, never the IDs already kept on disk.
type visitorBinding struct {
	machine, root, given, bound string
	request                     string
	known                       func(string) (bool, error)
}

func (s *Service) beginBinding(ctx context.Context, p map[string]any, agentStart bool, start *visitorBinding) error {
	// The origin of a new conversation is already noted under its given ID.
	// An Agent has no such origin and must not reuse a known session.
	known, err := start.known(start.given)
	if err != nil || known && agentStart {
		return ErrOwnershipUnavailable
	}
	dm := s.larkxDMBook()
	dm.mu.Lock()
	defer dm.mu.Unlock()
	if dm.load(ctx, s.host) != nil {
		return ErrOwnershipUnavailable
	}
	for _, r := range dm.records {
		if r != nil && r.SessionID == start.given {
			if !r.FullSession || r.Started || r.MachineID != start.machine || r.SessionID != start.root || r.RequestID == "" || agentStart {
				return ErrOwnershipUnavailable
			}
			start.request = r.RequestID
		}
	}
	if start.given == start.root && start.request == "" {
		return ErrOwnershipUnavailable
	}
	b := &s.starts
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.readOwners(s.host) != nil || b.load(ctx, s.host) != nil {
		return ErrOwnershipUnavailable
	}
	now := time.Now()
	if reserved, _ := b.isReservedLocked(now, start.given); reserved || b.isNoRetryLocked(start.given) || b.activeRawAliasLocked(start.given) != "" {
		return ErrOwnershipUnavailable
	}
	if b.book[start.given] != "" || b.ownerStartingOn(start.machine) {
		return unconfirmed("another start is using this session or has not answered yet")
	}
	if err := b.commitBooksLocked(ctx, s.host, start.root, start.given, now, []string{start.given}, true, "", ""); err != nil {
		return ErrOwnershipUnavailable
	}
	key := rand.Text()
	made(&b.pending)[key] = start
	p["visitor_bind"] = key
	return nil
}

// EndBinding runs on every return from the manager's call, including refusals
// after KeepStart but before the node was contacted.
func (s *Service) EndBinding(p map[string]any) {
	if key, _ := p["visitor_bind"].(string); key != "" {
		s.starts.mu.Lock()
		delete(s.starts.pending, key)
		s.starts.mu.Unlock()
	}
}

func (b *visitorStarts) ownerStartingOn(machine string) bool {
	for _, o := range b.Owners {
		if o.Machine == machine && time.Since(o.At) <= ownerStartingFor {
			return true
		}
	}
	return false
}

// BindVisitor is the node's reply to one outstanding challenge. The computer's
// lists can change while checking the snapshot. Check the books and the owner's
// starts together with the write, after the last lookup outside the lock.
func (s *Service) BindVisitor(ctx context.Context, machine string, raw json.RawMessage) (bool, error) {
	var q assistantwire.VisitorBinding
	if json.Unmarshal(raw, &q) != nil {
		return false, unconfirmed("invalid visitor binding")
	}
	id := string(q.RuntimeID)
	if !strings.HasPrefix(id, "agy-") || len(id) == 4 || len(id) > 128 || strings.ContainsAny(id, "/: \t\r\n") {
		return false, unconfirmed("invalid runtime session")
	}
	b := &s.starts
	b.mu.Lock()
	start := b.pending[q.Start]
	b.mu.Unlock()
	if start == nil || start.machine != machine {
		return false, unconfirmed("unknown visitor start")
	}
	if known, err := start.known(id); known || err != nil {
		return false, ErrOwnershipUnavailable
	}
	dm := s.larkxDMBook()
	dm.mu.Lock()
	defer dm.mu.Unlock()
	if dm.load(ctx, s.host) != nil {
		return false, ErrOwnershipUnavailable
	}
	var full *record
	for _, r := range dm.records {
		if r == nil {
			continue
		}
		if r.SessionID == id {
			return false, unconfirmed("session already known")
		}
		if start.request != "" && r.RequestID == start.request && r.FullSession && r.SessionID == start.given && !r.Started && r.MachineID == machine {
			full = r
		}
	}
	if start.request != "" && full == nil {
		return false, ErrOwnershipUnavailable
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pending[q.Start] != start || start.bound != "" || b.load(ctx, s.host) != nil || b.readOwners(s.host) != nil ||
		b.book[start.given] != start.root || b.book[id] != "" || time.Since(b.Given[id]) <= givenFor ||
		time.Since(b.Stopped[id]) <= givenFor || b.ownerStartingOn(machine) {
		return false, ErrOwnershipUnavailable
	}
	if err := b.keep(ctx, s.host, start.root, id); err != nil {
		return false, ErrOwnershipUnavailable
	}
	// Only the original conversation may answer the DM, never another start
	// in the same tree. Keep the isolation mark even if the DM write fails.
	if full != nil {
		full.SessionID = id
		if err := dm.save(ctx, s.host); err != nil {
			full.SessionID = start.given
			return false, ErrOwnershipUnavailable
		}
	}
	start.bound = id
	return true, nil
}

func (s *Service) boundAnswer(key, machine, root, given, id string) bool {
	b := &s.starts
	b.mu.Lock()
	defer b.mu.Unlock()
	start := b.pending[key]
	return id != "" && start != nil && start.machine == machine && start.root == root && start.given == given && start.bound == id
}
