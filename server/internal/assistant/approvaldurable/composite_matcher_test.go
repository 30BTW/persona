package approvaldurable

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
)

type matcherTestFacts struct {
	activeTodo string
	active     map[string]bool
	advance    func()
}

func (f matcherTestFacts) ActiveTodoOf(machine, session string) string {
	if f.advance != nil {
		f.advance()
	}
	if f.activeTodo == "" {
		return ""
	}
	return f.activeTodo
}

func (f matcherTestFacts) CompositeTask(todoID, machine, session string) (found, cancelled, reviewCancelled, bound, active bool) {
	if f.active != nil {
		active = f.active[session]
	} else {
		active = true
	}
	return true, false, false, true, active
}

func (f matcherTestFacts) SameMachine(a, b string) bool { return a == b }

func matcherGrant(now time.Time) oneShotGrant {
	g := testGrant("cos_scope", "exact text", now)
	g.TodoID = "td_1"
	g.HubMachine = "box"
	g.OriginSession = "origin"
	g.SupervisorSession = "supervisor"
	return g
}

func newExpiredCompositeMatcher() CompositeMatcher {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	current := now
	var book CompositeOneShotBook
	book.SetClock(func() time.Time { return current })
	book.issue(matcherGrant(now), now)
	facts := matcherTestFacts{activeTodo: "td_1", advance: func() {
		current = now.Add(CompositeOneShotTTL + time.Second)
	}}
	return NewCompositeMatcher(&book, facts)
}

func TestCompositeMatcherTaskReadBeforeClock(t *testing.T) {
	t.Run("probe", func(t *testing.T) {
		matcher := newExpiredCompositeMatcher()
		if matcher.Probe("box", "s1", "larkcli", "bot", testChatTarget, "exact text") {
			t.Fatal("probe matched after task read advanced the clock past expiry")
		}
	})
	t.Run("consume", func(t *testing.T) {
		matcher := newExpiredCompositeMatcher()
		var send OutboundApproval
		if matcher.ConsumeComposite("box", "s1", "larkcli", "bot", testChatTarget, "exact text", &send) {
			t.Fatal("consume matched after task read advanced the clock past expiry")
		}
		if send.ID != "" || send.Kind != "" {
			t.Fatalf("expired match mutated send: %+v", send)
		}
	})
}

func TestCompositeMatcherInactiveSessionDoesNotRevokeTodo(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	var book CompositeOneShotBook
	book.SetClock(func() time.Time { return now })
	book.issue(matcherGrant(now), now)
	facts := matcherTestFacts{
		activeTodo: "td_1",
		active:     map[string]bool{"s1": false, "s2": true},
	}
	matcher := NewCompositeMatcher(&book, facts)

	if matcher.Probe("box", "s1", "larkcli", "bot", testChatTarget, "exact text") {
		t.Fatal("inactive session probe should not match")
	}
	var send OutboundApproval
	if !matcher.ConsumeComposite("box", "s2", "larkcli", "bot", testChatTarget, "exact text", &send) {
		t.Fatal("another active session should still consume the grant")
	}
	if send.ID != "cos_scope" || send.Kind != outboundvoice.KindCompositeOneShot {
		t.Fatalf("send = %+v", send)
	}
}
