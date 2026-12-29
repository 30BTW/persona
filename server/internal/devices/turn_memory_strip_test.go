package devices

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestForwardStripsSessionItemsMemoryInjectionsBeforeEventAndHub(t *testing.T) {
	hub := &fakeHost{}
	d := New(Options{Hub: hub, Store: newMemStore(), Logf: func(string, ...any) {}})
	var eventParams []json.RawMessage
	d.opts.Event = func(_, event string, params json.RawMessage) bool {
		if event == "session.items" {
			eventParams = append(eventParams, append(json.RawMessage(nil), params...))
		}
		return true
	}

	raw := json.RawMessage(`{"session_id":"s1","history":"h1","from_seq":0,"to_seq":1,"items":[{"id":"u1#0","seq":1,"role":"user","kind":"text","text":"stream msg","\u006demory_injections":[{"summary":"legacy stream summary","source":"local_kb"}]}],"turn_origin":{"complete":true,"opening":{"id":"u1#0","seq":1,"role":"user","kind":"text","text":"stream msg","memory_injections":[{"summary":"legacy origin summary","source":"extension"}]},"user_items":[{"id":"u1#0","seq":1,"role":"user","kind":"text","text":"stream msg","memory_injections":[{"summary":"legacy user summary","source":"project_shared"}]}],"brief_items":[{"id":"u1#0","seq":1,"role":"user","kind":"text","text":"stream msg","memory_injections":[{"summary":"legacy brief summary","source":"local_kb"}]}]}}`)
	d.forward("box-a", "session.items", raw)

	if len(eventParams) != 1 {
		t.Fatalf("Options.Event received %d session.items events, want 1", len(eventParams))
	}
	hub.mu.Lock()
	hubEvents := append([]json.RawMessage(nil), func() []json.RawMessage {
		out := make([]json.RawMessage, 0, len(hub.events))
		for _, ev := range hub.events {
			if ev.Event == "session.items" {
				out = append(out, ev.Params)
			}
		}
		return out
	}()...)
	hub.mu.Unlock()
	if len(hubEvents) != 1 {
		t.Fatalf("Hub received %d session.items events, want 1", len(hubEvents))
	}

	for name, payload := range map[string]json.RawMessage{"manager_event": eventParams[0], "hub_notify": hubEvents[0]} {
		s := string(payload)
		if strings.Contains(s, "memory_injections") || strings.Contains(s, "legacy ") {
			t.Fatalf("%s leaked memory_injections: %s", name, s)
		}
		if !strings.Contains(s, "stream msg") {
			t.Fatalf("%s altered message text: %s", name, s)
		}
	}
}

func TestForwardStripsSessionItemsMemoryInjectionsRapid(t *testing.T) {
	maxItems := 8
	if testing.Short() {
		maxItems = 4
	}
	sources := []proto.MemoryInjectionSource{
		proto.MemoryInjectionSourceLocalKB,
		proto.MemoryInjectionSourceExtension,
		proto.MemoryInjectionSourceProjectShared,
	}
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, maxItems).Draw(rt, "n")
		items := make([]proto.Item, 0, n)
		for i := range n {
			it := proto.Item{
				ID:   fmt.Sprintf("p-%d#0", i),
				Seq:  i + 1,
				Role: rapid.SampledFrom([]string{"user", "assistant"}).Draw(rt, fmt.Sprintf("role_%d", i)),
				Kind: proto.KindText,
				Text: fmt.Sprintf("line-%d", i),
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("dirty_%d", i)) {
				it.MemoryInjections = proto.TurnMemoryInjections{{
					Summary: fmt.Sprintf("secret-summary-%d", i),
					Source:  rapid.SampledFrom(sources).Draw(rt, fmt.Sprintf("src_%d", i)),
				}}
			}
			items = append(items, it)
		}
		payload := map[string]any{
			"session_id": "s-prop",
			"history":    "h1",
			"items":      items,
		}
		if rapid.Bool().Draw(rt, "with_turn_origin") {
			op := proto.Item{
				ID:   "op#0",
				Seq:  1,
				Role: "user",
				Kind: proto.KindText,
				Text: "origin-line",
			}
			if rapid.Bool().Draw(rt, "dirty_origin") {
				op.MemoryInjections = proto.TurnMemoryInjections{{Summary: "origin-secret", Source: proto.MemoryInjectionSourceLocalKB}}
			}
			payload["turn_origin"] = &proto.TurnOrigin{
				Complete:   true,
				Opening:    &op,
				UserItems:  []proto.Item{op},
				BriefItems: []proto.Item{op},
			}
		}
		raw, _ := json.Marshal(payload)

		hub := &fakeHost{}
		d := New(Options{Hub: hub, Store: newMemStore(), Logf: func(string, ...any) {}})
		var seenEvent json.RawMessage
		d.opts.Event = func(_, event string, params json.RawMessage) bool {
			if event == "session.items" {
				seenEvent = append(json.RawMessage(nil), params...)
			}
			return true
		}
		d.forward("box-prop", "session.items", json.RawMessage(raw))

		hub.mu.Lock()
		var seenHub json.RawMessage
		for _, ev := range hub.events {
			if ev.Event == "session.items" {
				seenHub = ev.Params
			}
		}
		hub.mu.Unlock()

		for target, got := range map[string]json.RawMessage{"event": seenEvent, "hub": seenHub} {
			var doc struct {
				Items      []proto.Item      `json:"items"`
				TurnOrigin *proto.TurnOrigin `json:"turn_origin"`
			}
			if err := json.Unmarshal(got, &doc); err != nil {
				rt.Fatalf("%s invalid JSON: %v", target, err)
			}
			if len(doc.Items) != len(items) {
				rt.Fatalf("%s items len = %d, want %d", target, len(doc.Items), len(items))
			}
			for i, it := range doc.Items {
				if len(it.MemoryInjections) != 0 || it.Text != items[i].Text {
					rt.Fatalf("%s item[%d] leaked capsule or altered text: %+v", target, i, it)
				}
			}
			if doc.TurnOrigin != nil {
				if doc.TurnOrigin.Opening != nil && len(doc.TurnOrigin.Opening.MemoryInjections) != 0 {
					rt.Fatalf("%s turn_origin.opening leaked capsule", target)
				}
				for i, it := range doc.TurnOrigin.UserItems {
					if len(it.MemoryInjections) != 0 {
						rt.Fatalf("%s turn_origin.user_items[%d] leaked capsule", target, i)
					}
				}
				for i, it := range doc.TurnOrigin.BriefItems {
					if len(it.MemoryInjections) != 0 {
						rt.Fatalf("%s turn_origin.brief_items[%d] leaked capsule", target, i)
					}
				}
			}
		}
	})
}
