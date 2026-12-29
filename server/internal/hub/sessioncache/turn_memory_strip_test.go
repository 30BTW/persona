package sessioncache

import (
	"encoding/json"
	"fmt"
	"net/url"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestSessionCacheStripsMemoryInjectionsAcrossPushStoreReadAndDecode(t *testing.T) {
	legacy := proto.TurnMemoryInjections{{Summary: "Old cached summary", Source: proto.MemoryInjectionSourceLocalKB}}
	var c Cache
	key := NewKey("box-a", "s1")
	sess := NewSession(true, false, false, 1)

	// 1. Live push frame into sessionCache must strip MemoryInjections before caching.
	from0, to2 := 0, 2
	pushed := []proto.Item{
		{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "push prompt", MemoryInjections: legacy},
		{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "push answer"},
	}
	c.ApplyPushFrame(key, sess, NewSpan("h1", &from0, &to2, nil), false, false, nil, pushed)

	for _, offline := range []bool{false, true} {
		page, ans := c.Answer(key, sess, QueryFrom(url.Values{"turns": {"1"}}), offline)
		if !ans.Served() {
			t.Fatalf("offline=%v expected cached answer, got %v", offline, ans)
		}
		for i, it := range page.Items() {
			if len(it.MemoryInjections) != 0 {
				t.Fatalf("offline=%v cached item[%d] leaked MemoryInjections: %+v", offline, i, it)
			}
		}
		if page.Items()[0].Text != "push prompt" {
			t.Fatalf("offline=%v altered cached text: %q", offline, page.Items()[0].Text)
		}
	}
	if len(pushed[0].MemoryInjections) != 1 {
		t.Fatal("ApplyPushFrame mutated caller slice")
	}

	// 2. Store (from a read) must also strip MemoryInjections.
	key2 := NewKey("box-a", "s2")
	to1 := 1
	c.Store(key2, sess, QueryFrom(url.Values{"turns": {"1"}}), Page{
		items: []proto.Item{{ID: "u2#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "stored prompt", MemoryInjections: legacy}},
		span:  NewSpan("h2", nil, &to1, nil),
	})
	page2, ans2 := c.Answer(key2, sess, QueryFrom(url.Values{"turns": {"1"}}), false)
	if !ans2.Served() || len(page2.Items()) != 1 || len(page2.Items()[0].MemoryInjections) != 0 || page2.Items()[0].Text != "stored prompt" {
		t.Fatalf("Store/Answer leaked capsule or altered item: ans=%v items=%+v", ans2, page2.Items())
	}

	// 3. Page.UnmarshalJSON (used by ReadItemsPage) strips MemoryInjections even for uncacheable reads.
	var decoded Page
	if err := json.Unmarshal([]byte(`{"items":[{"id":"u3#0","seq":1,"role":"user","kind":"text","text":"strict prompt","memory_injections":[{"summary":"leaked strict","source":"extension"}]}],"history":"h3","to_seq":1}`), &decoded); err != nil {
		t.Fatalf("UnmarshalJSON: %v", err)
	}
	if len(decoded.Items()) != 1 || len(decoded.Items()[0].MemoryInjections) != 0 || decoded.Items()[0].Text != "strict prompt" {
		t.Fatalf("UnmarshalJSON leaked capsule: %+v", decoded.Items())
	}
}

func TestSessionCacheStripsMemoryInjectionsRapid(t *testing.T) {
	maxItems := 10
	if testing.Short() {
		maxItems = 4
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
			it := proto.Item{
				ID:   fmt.Sprintf("c-%d#0", i),
				Seq:  i + 1,
				Role: rapid.SampledFrom([]string{"user", "assistant"}).Draw(rt, fmt.Sprintf("role_%d", i)),
				Kind: proto.KindText,
				Text: fmt.Sprintf("msg-%d", i),
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("dirty_%d", i)) {
				it.MemoryInjections = proto.TurnMemoryInjections{{
					Summary: fmt.Sprintf("legacy-%d", i),
					Source:  rapid.SampledFrom(sources).Draw(rt, fmt.Sprintf("src_%d", i)),
				}}
			}
			items = append(items, it)
		}
		var c Cache
		key := NewKey("box-r", "s-r")
		sess := NewSession(true, false, false, 1)
		from0, toN := 0, n
		c.ApplyPushFrame(key, sess, NewSpan("h-r", &from0, &toN, nil), false, false, nil, items)
		page, ans := c.Answer(key, sess, QueryFrom(url.Values{"limit": {"50"}}), rapid.Bool().Draw(rt, "offline"))
		if !ans.Served() {
			rt.Fatalf("expected cache hit, got %v", ans)
		}
		for i, it := range page.Items() {
			if len(it.MemoryInjections) != 0 {
				rt.Fatalf("cached item[%d] leaked MemoryInjections: %+v", i, it)
			}
			if it.Text != items[i].Text {
				rt.Fatalf("cached item[%d] altered text", i)
			}
		}
	})
}
