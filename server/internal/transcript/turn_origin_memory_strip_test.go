package transcript

import (
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestExtractTurnOriginStripsMemoryInjections(t *testing.T) {
	legacy := proto.TurnMemoryInjections{{Summary: "Old cached summary", Source: proto.MemoryInjectionSourceLocalKB}}

	cases := []struct {
		name  string
		items []proto.Item
	}{
		{
			name: "normal_user_opening_and_queued",
			items: []proto.Item{
				{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "start turn", ClientMsgID: "c1", MemoryInjections: legacy},
				{ID: "q1#0", Seq: 2, Role: "user", Kind: proto.KindText, Text: "follow up", Queued: true, MemoryInjections: legacy},
				{ID: "a1#0", Seq: 3, Role: "assistant", Kind: proto.KindText, Text: "done"},
			},
		},
		{
			name: "trailing_wake_after_user",
			items: []proto.Item{
				{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "earlier", MemoryInjections: legacy},
				{ID: "w1#0", Seq: 2, Role: "user", Kind: proto.KindText, Text: "wake notice", Wake: true, MemoryInjections: legacy},
				{ID: "q2#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "queued note", Queued: true, MemoryInjections: legacy},
			},
		},
		{
			name: "wake_only_turn",
			items: []proto.Item{
				{ID: "w1#0", Seq: 1, Role: "system", Kind: proto.KindNotice, Text: "scheduled", Wake: true, MemoryInjections: legacy},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			orig := ExtractTurnOrigin(tc.items, true)
			if orig == nil || !orig.Complete || orig.Opening == nil {
				t.Fatalf("ExtractTurnOrigin = %+v, want complete", orig)
			}
			if len(orig.Opening.MemoryInjections) != 0 {
				t.Fatalf("Opening leaked MemoryInjections: %+v", orig.Opening.MemoryInjections)
			}
			for i, it := range orig.UserItems {
				if len(it.MemoryInjections) != 0 {
					t.Fatalf("UserItems[%d] leaked MemoryInjections: %+v", i, it.MemoryInjections)
				}
			}
			for i, it := range orig.BriefItems {
				if len(it.MemoryInjections) != 0 {
					t.Fatalf("BriefItems[%d] leaked MemoryInjections: %+v", i, it.MemoryInjections)
				}
			}
			if len(tc.items[0].MemoryInjections) != 1 {
				t.Fatal("ExtractTurnOrigin mutated caller input slice")
			}
		})
	}
}

func TestExtractTurnOriginStripsMemoryInjectionsRapid(t *testing.T) {
	maxItems := 12
	if testing.Short() {
		maxItems = 5
	}
	sources := []proto.MemoryInjectionSource{
		proto.MemoryInjectionSourceLocalKB,
		proto.MemoryInjectionSourceExtension,
		proto.MemoryInjectionSourceProjectShared,
	}
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, maxItems).Draw(rt, "n")
		items := make([]proto.Item, 0, n)
		for i := range n {
			role := rapid.SampledFrom([]string{"user", "assistant", "system"}).Draw(rt, fmt.Sprintf("role_%d", i))
			it := proto.Item{
				ID:     fmt.Sprintf("m-%d#0", i),
				Seq:    i + 1,
				Role:   role,
				Kind:   proto.KindText,
				Text:   fmt.Sprintf("msg-%d", i),
				Queued: rapid.Bool().Draw(rt, fmt.Sprintf("queued_%d", i)),
				Wake:   rapid.Bool().Draw(rt, fmt.Sprintf("wake_%d", i)),
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("dirty_%d", i)) {
				it.MemoryInjections = proto.TurnMemoryInjections{{
					Summary: fmt.Sprintf("legacy-%d", i),
					Source:  rapid.SampledFrom(sources).Draw(rt, fmt.Sprintf("src_%d", i)),
				}}
			}
			items = append(items, it)
		}
		orig := ExtractTurnOrigin(items, rapid.Bool().Draw(rt, "reached_start"))
		if orig == nil {
			return
		}
		if orig.Opening != nil && len(orig.Opening.MemoryInjections) != 0 {
			rt.Fatalf("Opening leaked MemoryInjections: %+v", orig.Opening.MemoryInjections)
		}
		for i, it := range orig.UserItems {
			if len(it.MemoryInjections) != 0 {
				rt.Fatalf("UserItems[%d] leaked MemoryInjections: %+v", i, it.MemoryInjections)
			}
		}
		for i, it := range orig.BriefItems {
			if len(it.MemoryInjections) != 0 {
				rt.Fatalf("BriefItems[%d] leaked MemoryInjections: %+v", i, it.MemoryInjections)
			}
		}
	})
}
