package ledger

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
)

// Session reads answer which items a coding Agent session is linked to. The machine identity comparison is the root's
// device fact, supplied through Machines; the item traversal and the ownership decision stay here.

// ItemHandled reports whether the named item is already dealt with and whether the inbox read that proves it
// succeeded. It loads the store first so a caller cannot judge from an unloaded book: a failed or pending read returns
// handled=false, read=false and the caller keeps the escalation. An empty key is not handled. A missing id after a
// successful read means the item is gone or was dealt with.
func (b *Book) ItemHandled(ctx context.Context, id string) (handled bool, read bool) {
	if id == "" {
		return false, false
	}
	if err := b.Ready(ctx); err != nil {
		return false, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	return it == nil || it.IsHandledForUrgency(), true
}

// HasAgentLink reports whether an open item carries an agent chain link to the exact machine/session.
func (b *Book) HasAgentLink(machine, sid string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, it := range b.items {
		if it.Open() {
			for _, e := range it.Chain {
				if e.Kind == record.ChainAgent && e.Link != nil && e.Link.SessionID == sid && e.Link.MachineID == machine {
					return true
				}
			}
		}
	}
	return false
}

// OpenAgentLinks returns the agent chain links on open items, as copies, for the root to compare against a core
// session reference through its adapter.
func (b *Book) OpenAgentLinks() []record.InboxChainLink {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []record.InboxChainLink
	for _, it := range b.items {
		if !it.Open() {
			continue
		}
		for _, e := range it.Chain {
			if e.Kind == record.ChainAgent && e.Link != nil && e.Link.Type == record.LinkSession {
				out = append(out, *e.Link)
			}
		}
	}
	return out
}

// SessionLinked reports whether (machine, session) is linked to any item, including chain entries and hand-offs. When
// assistant is true, the owner-only hand-off links are not considered.
func (b *Book) SessionLinked(machine, session string, assistant bool) bool {
	if session == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	same := func(m string) bool { return b.sameMachine(machine, m) }
	for _, it := range b.items {
		if it == nil {
			continue
		}
		if (it.Agent != nil && it.Agent.SessionID == session && same(it.Agent.MachineID)) ||
			(it.Handling != nil && it.Handling.SessionID == session && same(it.Handling.MachineID)) {
			return true
		}
		for _, e := range it.Chain {
			if (e.Kind == record.ChainAgent || e.Kind == record.ChainAgentStopped) && e.Link != nil &&
				e.Link.SessionID == session && same(e.Link.MachineID) {
				return true
			}
		}
		for _, ho := range it.Handoffs {
			if !assistant && ho.SessionID == session && same(ho.MachineID) {
				return true
			}
		}
	}
	return false
}

// HasAgentSession reports whether any item carries an Agent session with the id.
func (b *Book) HasAgentSession(session string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, it := range b.items {
		if it != nil && it.Agent != nil && it.Agent.SessionID == session {
			return true
		}
	}
	return false
}

// SessionOwnership summarizes how an OriginInbox session relates to the loaded items.
func (b *Book) SessionOwnership(machine, sid, ref string) (hasOpen, openLooking, openFailed, hasPendingHandoff, hasDetachedOrOld bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	same := func(m string) bool { return b.sameMachine(machine, m) }
	for _, it := range b.items {
		if it == nil {
			continue
		}
		var aSess, aMach, aState string
		var aWake, aLost bool
		if it.Agent != nil {
			aSess, aMach, aState, aWake, aLost = it.Agent.SessionID, it.Agent.MachineID, it.Agent.State, it.Agent.Wake, it.Agent.FoundGone(sid)
		}
		var hSess, hMach, hState string
		if it.Handling != nil {
			hSess, hMach, hState = it.Handling.SessionID, it.Handling.MachineID, it.Handling.State
		}
		o, l, f, p, d := inboxreconcile.ItemSessionOwnership(it.ID, it.Open(), it.Agent != nil, aSess, aMach, aState, aWake, aLost,
			it.Handling != nil, hSess, hMach, hState, it.Handoffs, sid, ref, same)
		hasOpen, openLooking, openFailed, hasPendingHandoff, hasDetachedOrOld = hasOpen || o, openLooking || l, openFailed || f, hasPendingHandoff || p, hasDetachedOrOld || d
	}
	if !hasOpen && !hasPendingHandoff && ref != "" && b.items[ref] == nil {
		hasDetachedOrOld = true
	}
	return hasOpen, openLooking, openFailed, hasPendingHandoff, hasDetachedOrOld
}
