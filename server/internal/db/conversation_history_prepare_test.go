package db

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestPrepareConversationPageRows(t *testing.T) {
	t.Run("empty page", func(t *testing.T) {
		rows, hasCompact, err := prepareConversationPageRows(ConversationPage{
			MachineID:  "m1",
			SessionID:  "s1",
			History:    "gen-1",
			FromSeq:    0,
			ThroughSeq: 0,
			Tail:       true,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(rows) != 0 || hasCompact {
			t.Fatalf("got rows=%d hasCompact=%v, want 0 false", len(rows), hasCompact)
		}
	})

	t.Run("positions and compact pre-marshaling", func(t *testing.T) {
		items := []proto.Item{
			{ID: "i1", Seq: 2, Role: "user", Kind: proto.KindText, Text: "hello"},
			{ID: "i2", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "world"},
			{ID: "i3", Seq: 3, Role: "system", Kind: proto.KindNotice, Compact: &proto.Compact{Trigger: "auto"}},
		}
		rows, hasCompact, err := prepareConversationPageRows(ConversationPage{
			MachineID:  "m1",
			SessionID:  "s1",
			History:    "gen-1",
			FromSeq:    1,
			ThroughSeq: 3,
			Items:      items,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !hasCompact {
			t.Fatal("expected hasCompact=true when page contains a compact item")
		}
		if len(rows) != 3 {
			t.Fatalf("got %d prepared rows, want 3", len(rows))
		}
		wantPos := []int{0, 1, 0}
		for i, row := range rows {
			if row.id != items[i].ID || row.seq != items[i].Seq || row.position != wantPos[i] {
				t.Fatalf("row[%d] = {id:%q seq:%d pos:%d}, want {id:%q seq:%d pos:%d}",
					i, row.id, row.seq, row.position, items[i].ID, items[i].Seq, wantPos[i])
			}
			if !row.complete {
				t.Fatalf("row[%d] unexpectedly marked incomplete", i)
			}
			var decoded proto.Item
			if err := json.Unmarshal(row.payload, &decoded); err != nil {
				t.Fatalf("row[%d] invalid JSON payload: %v", i, err)
			}
			if decoded.ID != items[i].ID || decoded.Seq != items[i].Seq || decoded.Text != items[i].Text {
				t.Fatalf("row[%d] decoded = %+v, want %+v", i, decoded, items[i])
			}
		}
	})

	t.Run("rejects invalid bounds and folded or out-of-range items", func(t *testing.T) {
		cases := []struct {
			name string
			page ConversationPage
		}{
			{
				name: "missing machine",
				page: ConversationPage{SessionID: "s1", History: "h", FromSeq: 0, ThroughSeq: 1},
			},
			{
				name: "history too long",
				page: ConversationPage{MachineID: "m1", SessionID: "s1", History: strings.Repeat("x", 513), FromSeq: 0, ThroughSeq: 1},
			},
			{
				name: "through before from",
				page: ConversationPage{MachineID: "m1", SessionID: "s1", History: "h", FromSeq: 5, ThroughSeq: 4},
			},
			{
				name: "item seq below range",
				page: ConversationPage{
					MachineID: "m1", SessionID: "s1", History: "h", FromSeq: 2, ThroughSeq: 4,
					Items: []proto.Item{{ID: "i1", Seq: 2, Role: "user", Kind: proto.KindText, Text: "x"}},
				},
			},
			{
				name: "item seq above range",
				page: ConversationPage{
					MachineID: "m1", SessionID: "s1", History: "h", FromSeq: 0, ThroughSeq: 2,
					Items: []proto.Item{{ID: "i1", Seq: 3, Role: "user", Kind: proto.KindText, Text: "x"}},
				},
			},
			{
				name: "folded item",
				page: ConversationPage{
					MachineID: "m1", SessionID: "s1", History: "h", FromSeq: 0, ThroughSeq: 2,
					Items: []proto.Item{{ID: "i1", Seq: 1, Role: "assistant", Kind: proto.KindText, Fold: &proto.Fold{Items: 1}}},
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if _, _, err := prepareConversationPageRows(tc.page); err == nil {
					t.Fatalf("expected error for %s", tc.name)
				}
			})
		}
	})
}
