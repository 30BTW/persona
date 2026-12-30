package approvaldurable

import (
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
)

// CompositeFacts is the root task/session projection needed by composite one-shot matching.
type CompositeFacts interface {
	ActiveTodoOf(machine, session string) string
	CompositeTask(todoID, machine, session string) (found, cancelled, reviewCancelled, bound, active bool)
	SameMachine(a, b string) bool
}

// CompositeMatcher binds the one-shot book to root task facts.
type CompositeMatcher struct {
	book  *CompositeOneShotBook
	facts CompositeFacts
}

// NewCompositeMatcher constructs a matcher without initializing the book.
func NewCompositeMatcher(book *CompositeOneShotBook, facts CompositeFacts) CompositeMatcher {
	return CompositeMatcher{book: book, facts: facts}
}

func (m CompositeMatcher) scope(machine, session string) TodoScope {
	activeTodo := m.facts.ActiveTodoOf(machine, session)
	return func(todoID, hubMachine, origin, supervisor string) (active, inScope bool) {
		found, cancelled, reviewCancelled, bound, taskActive := m.facts.CompositeTask(todoID, machine, session)
		if !found || cancelled || reviewCancelled {
			return false, false
		}
		if activeTodo == "" {
			owner := session == supervisor || session == origin
			return true, owner && (hubMachine == "" || m.facts.SameMachine(machine, hubMachine))
		}
		if activeTodo != todoID {
			return true, false
		}
		if !bound {
			return true, true
		}
		return true, taskActive
	}
}

// Probe reports whether a grant matches without consuming it or mutating the approval.
func (m CompositeMatcher) Probe(machine, session, channel, identity, target, payloadHash string) bool {
	if session == "" {
		return false
	}
	scope := m.scope(machine, session)
	_, ok := m.book.MatchScoped(m.book.Now(), channel, identity, target, payloadHash, scope, false)
	return ok
}

// ConsumeComposite atomically consumes the matching grant and writes its decision fields.
func (m CompositeMatcher) ConsumeComposite(machine, session, channel, identity, target, payloadHash string, send *OutboundApproval) bool {
	if session == "" {
		return false
	}
	scope := m.scope(machine, session)
	grant, ok := m.book.MatchScoped(m.book.Now(), channel, identity, target, payloadHash, scope, true)
	if ok && send != nil {
		send.ID = grant.ID
		send.Decision = grant.DecisionID
		send.Todo = grant.TodoID
		send.Kind = outboundvoice.KindCompositeOneShot
	}
	return ok
}
