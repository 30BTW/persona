package logicalhistory

import (
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestReplyMarkBookCapsUnsettledConversations(t *testing.T) {
	var book replyMarkBook
	for i := range replyMarkRounds + 64 {
		key := [2]string{"server", fmt.Sprintf("working-%d", i)}
		book.take(key, "h1", nil, 1, []proto.Item{
			markInput(fmt.Sprintf("u-%d", i), proto.SourceConversation),
		})
	}
	book.mu.Lock()
	n := len(book.rounds)
	book.mu.Unlock()
	if n > replyMarkRounds {
		t.Fatalf("replyMarkBook grew unbounded for non-idle conversations: len=%d, cap=%d", n, replyMarkRounds)
	}
}

func TestReplyMarkBookPreservesDistinctEmptyIDItems(t *testing.T) {
	var book replyMarkBook
	key := [2]string{"server", "main"}
	// Push an automated prompt, an assistant reply, and two distinct synthetic/system items with empty IDs.
	u1 := markInput("u1", proto.SourceConversation)
	u1.Seq = 1
	a1 := markText("a1", "Final answer.")
	a1.Seq = 2
	// First empty-ID item is a regular system note; second is the closing turn_duration record.
	note := proto.Item{Seq: 3, Role: "system", Kind: proto.KindText, Text: "meta"}
	closeRec := proto.Item{Seq: 4, Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{DurationMS: 5, Source: "test"}}
	book.take(key, "h1", nil, 3, []proto.Item{u1, a1, note})
	book.take(key, "h1", nil, 4, []proto.Item{closeRec})
	book.mu.Lock()
	got := len(book.rounds[key].items)
	book.mu.Unlock()
	if got != 4 {
		t.Fatalf("empty-ID items collided in replyMarkBook: len(items)=%d, want 4", got)
	}
	// An empty-ID assistant reply cannot be merged in place by id and must not trigger repeated rest pushes.
	anonKey := [2]string{"server", "anon"}
	u2 := markInput("u2", proto.SourceConversation)
	u2.Seq = 1
	anonReply := proto.Item{Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Unidentified reply."}
	marked, _, _ := book.take(anonKey, "h1", nil, 2, []proto.Item{u2, anonReply})
	if len(marked) != 0 {
		t.Fatalf("empty-ID reply was unexpectedly marked during take: %+v", marked)
	}
	if push, _, _ := book.rest(anonKey, true); push != nil {
		t.Fatalf("empty-ID reply triggered a rest push: %+v", push)
	}
}

func TestReplyMarksSuppressionDoesNotPoisonSentState(t *testing.T) {
	lab := newMarkLab(t, true)
	lab.folds = false
	lab.push(markInput("u1", proto.SourceConversation), markText("a1", "Settled while folding off."))
	toldBefore := len(lab.hub.events)
	// Session goes idle while folding is temporarily off (or Supervises transiently fails).
	lab.c.settleReplyMarks("server", []proto.Session{{SessionID: "main", Status: proto.StatusIdle}})
	if len(lab.hub.events) != toldBefore {
		t.Fatalf("sent settling push while folding off: %d vs %d", len(lab.hub.events), toldBefore)
	}
	// Folding is now enabled; the next idle settlement must still mark the reply instead of having poisoned r.sent.
	lab.folds = true
	lab.c.settleReplyMarks("server", []proto.Session{{SessionID: "main", Status: proto.StatusIdle}})
	if len(lab.hub.events) != toldBefore+1 {
		t.Fatalf("suppressed settlement permanently poisoned r.sent: events=%d, want %d", len(lab.hub.events), toldBefore+1)
	}
	lab.wantMarks("Settled while folding off.")
}

func TestRapidReplyMarkBookStateMachine(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var book replyMarkBook
		histories := []string{"h1", "h2"}
		steps := rapid.IntRange(1, 120).Draw(rt, "steps")
		maxThrough := map[[3]string]int{}

		for step := range steps {
			convIdx := rapid.IntRange(0, replyMarkRounds+20).Draw(rt, fmt.Sprintf("conv_%d", step))
			key := [2]string{"server", fmt.Sprintf("s-%d", convIdx)}
			hist := histories[rapid.IntRange(0, len(histories)-1).Draw(rt, fmt.Sprintf("hist_%d", step))]
			op := rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("op_%d", step))

			switch op {
			case 0, 1:
				seq := rapid.IntRange(1, 500).Draw(rt, fmt.Sprintf("seq_%d", step))
				var items []proto.Item
				kind := rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("kind_%d", step))
				switch kind {
				case 0:
					it := markInput(fmt.Sprintf("u-%d", step), proto.SourceConversation)
					it.Seq = seq
					items = []proto.Item{it}
				case 1:
					it := markText(fmt.Sprintf("a-%d", step), "reply")
					it.Seq = seq
					items = []proto.Item{it}
				case 2:
					it := markClose(fmt.Sprintf("d-%d", step))
					it.Seq = seq
					items = []proto.Item{it}
				default:
					items = []proto.Item{{Seq: seq, Role: "system", Kind: proto.KindText, Text: "anon"}}
				}
				to := seq + rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("to_%d", step))
				_, newlySent, _ := book.take(key, hist, nil, to, items)
				if rapid.Bool().Draw(rt, fmt.Sprintf("suppress_%d", step)) {
					book.unmark(key, hist, newlySent)
				}
				hk := [3]string{key[0], key[1], hist}
				if to > maxThrough[hk] {
					maxThrough[hk] = to
				}
			case 2:
				to := rapid.IntRange(1, 600).Draw(rt, fmt.Sprintf("adv_%d", step))
				book.advance(key, hist, to)
			case 3:
				idle := rapid.Bool().Draw(rt, fmt.Sprintf("idle_%d", step))
				push, pushHist, newlySent := book.rest(key, idle)
				if push != nil && rapid.Bool().Draw(rt, fmt.Sprintf("suppress_rest_%d", step)) {
					book.unmark(key, pushHist, newlySent)
				}
			}

			book.mu.Lock()
			if len(book.rounds) > replyMarkRounds {
				n := len(book.rounds)
				book.mu.Unlock()
				rt.Fatalf("replyMarkBook exceeded cap: %d > %d", n, replyMarkRounds)
			}
			for rk, r := range book.rounds {
				if len(r.items) > replyMarkItems {
					n := len(r.items)
					book.mu.Unlock()
					rt.Fatalf("round %v exceeded item cap: %d > %d", rk, n, replyMarkItems)
				}
				for i := 1; i < len(r.items); i++ {
					if r.items[i].Seq < r.items[i-1].Seq {
						book.mu.Unlock()
						rt.Fatalf("round %v items out of order: %d < %d", rk, r.items[i].Seq, r.items[i-1].Seq)
					}
				}
			}
			book.mu.Unlock()
		}
	})
}
