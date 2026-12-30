package ledger

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func waitingConversation() *item {
	it := &item{ID: "a", Source: "chat", Title: "Example", Last: "1", Tier: record.TierAction,
		Agent: &record.InboxAgent{MachineID: "m", SessionID: "s", Of: "1", State: record.AgentRunning}, Handling: &assistantwire.InboxHandling{State: record.HandlingLooking}}
	it.Tell(record.InstructedNote("first"), true, time.Now())
	return it
}

func nextDelivery(t *testing.T, b *Book, it *item) *Delivery {
	t.Helper()
	d, err := b.NextDelivery(t.Context(), b.ref(it), assistantwire.InboxAgentConfig{Enabled: true}, nil, nil, func() {}, time.Now())
	if err != nil || d == nil {
		t.Fatalf("nothing to deliver: %v, %v", d, err)
	}
	return d
}

// What is told while a delivery is under way goes next time, whether the delivery succeeds or not.
func TestDeliveryKeepsWhatCameMeanwhile(t *testing.T) {
	for name, tc := range map[string]struct {
		end  DeliveryOutcome
		left []string
	}{"sent": {Delivered(), []string{"second"}}, "not sent": {NotDelivered(false), []string{"first", "second"}}} {
		t.Run(name, func(t *testing.T) {
			it := waitingConversation()
			b, _, _ := loaded(t, it)
			d := nextDelivery(t, b, it)
			if !d.Begin(t.Context(), 0, false) {
				t.Fatal("the delivery did not begin")
			}
			b.mu.Lock()
			it.Tell(record.InstructedNote("second"), true, time.Now())
			b.mu.Unlock()
			if d.End(t.Context(), tc.end, time.Now()) {
				t.Fatal("asked for another conversation")
			}
			var left []string
			for _, n := range it.Agent.Pending {
				left = append(left, n.Text)
			}
			if len(left) != len(tc.left) || left[0] != tc.left[0] || left[len(left)-1] != tc.left[len(tc.left)-1] || !it.Agent.Wake {
				t.Fatalf("left %v, wake %v; want %v and a wake", left, it.Agent.Wake, tc.left)
			}
		})
	}
}

// Notes prepared for an item that moved since are not sent, and stay queued.
func TestDeliveryDoesNotBeginOnceTheItemMoved(t *testing.T) {
	for name, move := range map[string]func(*item){
		"another conversation": func(it *item) { it.Agent.SessionID = "other" },
		"new message":          func(it *item) { it.Last = "2" },
		"filed":                func(it *item) { it.Done(time.Now(), "user") },
	} {
		t.Run(name, func(t *testing.T) {
			it := waitingConversation()
			b, _, _ := loaded(t, it)
			d := nextDelivery(t, b, it)
			b.mu.Lock()
			move(it)
			b.mu.Unlock()
			if d.Begin(t.Context(), 0, false) || it.Agent.ProcessingTurn != "" || len(it.Agent.Pending) != 1 {
				t.Fatalf("began, or lost the note: turn %q, pending %v", it.Agent.ProcessingTurn, it.Agent.Pending)
			}
		})
	}
}

// An Agent starts on its own only once that is stored: otherwise its suggestion comes back, and it can start later.
func TestAutoStartNeedsItsSave(t *testing.T) {
	now := time.Now()
	due := now.Add(-time.Minute)
	it := &item{ID: "a", Source: "chat", Title: "Example", Last: "1", Tier: record.TierAction, SuggestSeq: 1,
		Suggestion: &record.InboxSuggestion{Version: 1, Kind: record.SuggestAgent, Text: "Look into it", AutoStartAt: &due}}
	b, _, st := loaded(t, it)
	cfg := assistantwire.InboxAgentConfig{Enabled: true, AutoStartAgent: true}
	planned, _, _ := b.AutoStartsPlanned()
	if len(planned) != 1 {
		t.Fatalf("planned %v", planned)
	}
	st.put = func(context.Context, string, []byte) error { return errDown }
	if _, _, ok := b.BeginAutoStart(t.Context(), planned[0], cfg, ReplyRules{}, now, time.UTC); ok || it.Suggestion == nil || it.Suggestion.AutoStartAt == nil {
		t.Fatalf("started without its save, or lost the suggestion: %v, %+v", ok, it.Suggestion)
	}
	st.put = nil
	if _, _, ok := b.BeginAutoStart(t.Context(), planned[0], cfg, ReplyRules{}, now, time.UTC); !ok || it.Suggestion != nil {
		t.Fatalf("did not start once it could be stored: %v, %+v", ok, it.Suggestion)
	}
	if _, _, ok := b.BeginAutoStart(t.Context(), planned[0], cfg, ReplyRules{}, now, time.UTC); ok {
		t.Fatal("started twice")
	}
}

// NextDelivery distinguishes a removed item (ErrNoItem and the gone callback) from a same-id replacement (nil result,
// no gone callback); it must not deliver into the replacement.
func TestNextDeliveryDistinguishesGoneAndReplacement(t *testing.T) {
	for name, gone := range map[string]bool{"removed": true, "replaced": false} {
		t.Run(name, func(t *testing.T) {
			it := waitingConversation()
			b, _, _ := loaded(t, it)
			called := false
			onGone := func() { called = true }
			if gone {
				b.change(func() { delete(b.items, "a") })
			} else {
				replacement := *it
				replacement.Title = "two"
				b.change(func() { b.items["a"] = &replacement })
			}
			d, err := b.NextDelivery(t.Context(), b.ref(it), assistantwire.InboxAgentConfig{Enabled: true}, nil, nil, onGone, time.Now())
			if gone {
				if !errors.Is(err, ErrNoItem) || d != nil || !called {
					t.Fatalf("removed: d=%v err=%v gone=%v", d, err, called)
				}
				return
			}
			if err != nil || d != nil || called {
				t.Fatalf("replaced: d=%v err=%v gone=%v, want nil/nil/no gone", d, err, called)
			}
		})
	}
}
