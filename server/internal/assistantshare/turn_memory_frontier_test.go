package assistantshare_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantshare"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func legacyShareLedger(items []proto.Item, raw []json.RawMessage) []assistantshare.LedgerItem {
	out := make([]assistantshare.LedgerItem, 0, len(items))
	for i, it := range items {
		out = append(out, assistantshare.NewLedgerItem(it.ID, it.Seq, 0, true, len(raw[i]), raw[i], it))
	}
	return out
}

func shareInputForItems(items []assistantshare.LedgerItem) assistantshare.ConversationInput {
	return assistantshare.NewConversationInput("m1", "conv-memory").
		WithOrigin("user").
		WithLogicalState(1, 0, false, false, true).
		WithSegments(assistantshare.NewSegmentInput(1, "seg-1", "m1", "phys-1", "hist-1", 0, len(items), nil, true, items))
}

func TestProjectLegacyFrontierWithMemoryInjections(t *testing.T) {
	legacy := proto.TurnMemoryInjections{{
		Summary: "legacy projection summary",
		Source:  proto.MemoryInjectionSourceLocalKB,
	}}
	items := []proto.Item{
		{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Keep share question", ClientMsgID: "cid-1", MemoryInjections: legacy},
		{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Keep share answer", MemoryInjections: legacy},
	}
	raw := make([]json.RawMessage, len(items))
	for i, it := range items {
		encoded, err := json.Marshal(it)
		if err != nil {
			t.Fatalf("marshal legacy item: %v", err)
		}
		raw[i] = encoded
	}
	first := assistantshare.Project(shareInputForItems(legacyShareLedger(items, raw)), nil)
	if !first.Complete() || len(first.Messages()) != 2 {
		t.Fatalf("first projection = complete %v reason %q messages %d", first.Complete(), first.Reason(), len(first.Messages()))
	}
	frontierJSON, err := json.Marshal(first.Frontier())
	if err != nil {
		t.Fatalf("marshal frontier: %v", err)
	}
	var stored assistantshare.Frontier
	if err := json.Unmarshal(frontierJSON, &stored); err != nil {
		t.Fatalf("unmarshal frontier: %v", err)
	}
	sanitized := make([]proto.Item, len(items))
	for i, it := range items {
		it.MemoryInjections = nil
		sanitized[i] = it
	}
	second := assistantshare.Project(shareInputForItems(legacyShareLedger(sanitized, raw)), &stored)
	if !second.Complete() || second.Reason() != "" {
		t.Fatalf("second projection = complete %v reason %q, want complete", second.Complete(), second.Reason())
	}
	if len(second.Messages()) != len(first.Messages()) {
		t.Fatalf("second messages = %d, want %d", len(second.Messages()), len(first.Messages()))
	}
	for i, m := range second.Messages() {
		if m.Identity != first.Messages()[i].Identity || m.Message.Text != first.Messages()[i].Message.Text {
			t.Fatalf("message[%d] = %+v, want %+v", i, m, first.Messages()[i])
		}
	}
	nextFrontierJSON, err := json.Marshal(second.Frontier())
	if err != nil {
		t.Fatalf("marshal next frontier: %v", err)
	}
	if string(frontierJSON) != string(nextFrontierJSON) {
		t.Fatalf("frontier changed across item sanitization: %s -> %s", frontierJSON, nextFrontierJSON)
	}
	rawMessages, err := json.Marshal(second.Messages())
	if err != nil {
		t.Fatalf("marshal messages: %v", err)
	}
	if strings.Contains(string(rawMessages), "memory_injections") || strings.Contains(string(rawMessages), "legacy projection summary") {
		t.Fatalf("share projection leaked legacy capsule: %s", rawMessages)
	}
}

func TestProjectLegacyFrontierWithMemoryInjectionsRapid(t *testing.T) {
	maxItems := 6
	minRuns := 20
	if testing.Short() {
		maxItems = 3
		minRuns = 4
	}
	runs, dirtySeen, tamperSeen := 0, 0, 0
	rapid.Check(t, func(rt *rapid.T) {
		runs++
		n := rapid.IntRange(1, maxItems).Draw(rt, "n")
		items := make([]proto.Item, 0, n)
		raw := make([]json.RawMessage, 0, n)
		for i := range n {
			it := proto.Item{
				ID:   fmt.Sprintf("i-%d#0", i),
				Seq:  i + 1,
				Role: rapid.SampledFrom([]string{"user", "assistant"}).Draw(rt, fmt.Sprintf("role_%d", i)),
				Kind: proto.KindText,
				Text: fmt.Sprintf("keep share text %d", i),
			}
			dirty := rapid.Bool().Draw(rt, fmt.Sprintf("dirty_%d", i)) || (i == 0 && runs%2 == 1)
			if dirty {
				it.MemoryInjections = proto.TurnMemoryInjections{{
					Summary: fmt.Sprintf("legacy summary %d", i),
					Source:  proto.MemoryInjectionSourceLocalKB,
				}}
				dirtySeen++
			}
			items = append(items, it)
			encoded, err := json.Marshal(it)
			if err != nil {
				rt.Fatalf("marshal legacy item: %v", err)
			}
			raw = append(raw, encoded)
		}
		first := assistantshare.Project(shareInputForItems(legacyShareLedger(items, raw)), nil)
		if !first.Complete() {
			rt.Fatalf("first projection failed: %q", first.Reason())
		}
		frontierJSON, err := json.Marshal(first.Frontier())
		if err != nil {
			rt.Fatalf("marshal frontier: %v", err)
		}
		var stored assistantshare.Frontier
		if err := json.Unmarshal(frontierJSON, &stored); err != nil {
			rt.Fatalf("unmarshal frontier: %v", err)
		}
		sanitized := make([]proto.Item, 0, n)
		for _, it := range items {
			it.MemoryInjections = nil
			sanitized = append(sanitized, it)
		}
		if runs%2 == 0 {
			tamperSeen++
			tamperedRaw := append([]json.RawMessage(nil), raw...)
			changed := sanitized[0]
			changed.Text = "tampered share text"
			encoded, err := json.Marshal(changed)
			if err != nil {
				rt.Fatalf("marshal tampered item: %v", err)
			}
			tamperedRaw[0] = encoded
			res := assistantshare.Project(shareInputForItems(legacyShareLedger(sanitized, tamperedRaw)), &stored)
			if res.Complete() || res.Reason() != assistantshare.ReasonSourceChanged {
				rt.Fatalf("tampered projection = (complete %v, reason %q), want source_changed", res.Complete(), res.Reason())
			}
			return
		}
		second := assistantshare.Project(shareInputForItems(legacyShareLedger(sanitized, raw)), &stored)
		if !second.Complete() {
			rt.Fatalf("second projection failed: %q", second.Reason())
		}
		nextFrontierJSON, err := json.Marshal(second.Frontier())
		if err != nil {
			rt.Fatalf("marshal next frontier: %v", err)
		}
		if string(frontierJSON) != string(nextFrontierJSON) {
			rt.Fatalf("frontier changed across item sanitization: %s -> %s", frontierJSON, nextFrontierJSON)
		}
		rawMessages, err := json.Marshal(second.Messages())
		if err != nil {
			rt.Fatalf("marshal messages: %v", err)
		}
		if strings.Contains(string(rawMessages), "memory_injections") || strings.Contains(string(rawMessages), "legacy summary") {
			rt.Fatalf("share projection leaked legacy capsule: %s", rawMessages)
		}
	})
	if runs < minRuns {
		t.Fatalf("property ran %d times, want at least %d", runs, minRuns)
	}
	if dirtySeen == 0 {
		t.Fatal("property never drew a legacy memory capsule")
	}
	if tamperSeen == 0 {
		t.Fatal("property never drew a tampered payload")
	}
}
