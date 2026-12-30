package devices

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

func callNodeTestDevices(t *testing.T, answer func(method string, params json.RawMessage) (any, error)) *Devices {
	t.Helper()
	h := newTestDevices(t)
	ctx, cancel := context.WithCancel(context.Background())
	h2nR, h2nW := io.Pipe()
	n2hR, n2hW := io.Pipe()
	hubSide, nodeSide := rpc.New("h", h2nW), rpc.New("n", n2hW)
	nodeSide.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		return answer(method, params)
	}
	go func() { _ = hubSide.Serve(ctx, n2hR) }()
	go func() { _ = nodeSide.Serve(ctx, h2nR) }()
	t.Cleanup(func() { cancel(); _ = h2nW.Close(); _ = n2hW.Close() })
	m := newMachine(h, MachineConfig{ID: "box", Name: "box"})
	m.peer, m.online = hubSide, true
	m.info = proto.NodeInfo{OS: "linux", Version: "test", Protocol: nodeproto.Version, Capabilities: nodeproto.Announced}
	h.addEntry(m)
	return h
}

func TestCallNodeStripsSessionReadMemoryInjections(t *testing.T) {
	legacySummary := "legacy callnode summary"
	itemsPayload := json.RawMessage(`{"history":"h1","items":[{"id":"u1#0","seq":1,"role":"user","kind":"text","text":"keep read body","memory_injections":[{"summary":"legacy callnode summary","source":"local_kb"}]}],"turn_origin":{"complete":true,"opening":{"id":"u1#0","seq":1,"role":"user","kind":"text","text":"keep read body","memory_injections":[{"summary":"legacy callnode summary","source":"extension"}]},"user_items":[{"id":"u1#0","seq":1,"role":"user","kind":"text","text":"keep read body","memory_injections":[{"summary":"legacy callnode summary","source":"project_shared"}]}],"brief_items":[{"id":"u1#0","seq":1,"role":"user","kind":"text","text":"keep read body","memory_injections":[{"summary":"legacy callnode summary","source":"local_kb"}]}]}}`)
	itemPayload := json.RawMessage(`{"id":"u1#0","seq":1,"role":"user","kind":"text","text":"keep read body","memory_injections":[{"summary":"legacy callnode summary","source":"local_kb"}]}`)
	subtreePayload := json.RawMessage(`{"items":[{"id":"u1#0","seq":1,"role":"user","kind":"text","text":"keep read body","memory_injections":[{"summary":"legacy callnode summary","source":"local_kb"}]}],"partial":false}`)
	h := callNodeTestDevices(t, func(method string, _ json.RawMessage) (any, error) {
		switch method {
		case assistantwire.DeviceSessionItems, proto.MethodSessionItemsWindow:
			return itemsPayload, nil
		case assistantwire.DeviceSessionItem:
			return itemPayload, nil
		case assistantwire.DeviceSessionBranchSubtree:
			return subtreePayload, nil
		case "session.send":
			return json.RawMessage(`{"ok":true,"text":"memory_injections stays for writes"}`), nil
		default:
			return json.RawMessage(`{}`), nil
		}
	})
	cases := []struct {
		method string
		params string
	}{
		{assistantwire.DeviceSessionItems, `{"session_id":"s1","limit":10}`},
		{proto.MethodSessionItemsWindow, `{"session_id":"s1","from_seq":1,"to_seq":1}`},
		{assistantwire.DeviceSessionItem, `{"session_id":"s1","item_id":"u1#0"}`},
		{assistantwire.DeviceSessionBranchSubtree, `{"session_id":"s1","root_uuid":"root"}`},
	}
	for _, tc := range cases {
		out, err := h.CallNode(t.Context(), "box", tc.method, json.RawMessage(tc.params))
		if err != nil {
			t.Fatalf("CallNode %s: %v", tc.method, err)
		}
		text := string(out)
		if strings.Contains(text, "memory_injections") || strings.Contains(text, legacySummary) {
			t.Fatalf("CallNode %s leaked legacy capsule: %s", tc.method, text)
		}
		if !strings.Contains(text, "keep read body") {
			t.Fatalf("CallNode %s altered message text: %s", tc.method, text)
		}
	}
	out, err := h.CallNode(t.Context(), "box", "session.send", json.RawMessage(`{"session_id":"s1","text":"hello"}`))
	if err != nil {
		t.Fatalf("CallNode session.send: %v", err)
	}
	if !strings.Contains(string(out), "memory_injections stays for writes") {
		t.Fatalf("CallNode changed a non-read answer: %s", out)
	}
}

func TestCallNodeStripSessionReadMemoryInjectionsRapid(t *testing.T) {
	maxItems := 6
	minRuns := 20
	if testing.Short() {
		maxItems = 3
		minRuns = 4
	}
	var response json.RawMessage
	h := callNodeTestDevices(t, func(_ string, _ json.RawMessage) (any, error) {
		return response, nil
	})
	methods := []string{
		assistantwire.DeviceSessionItems,
		proto.MethodSessionItemsWindow,
		assistantwire.DeviceSessionBranchSubtree,
	}
	runs, dirtySeen := 0, 0
	rapid.Check(t, func(rt *rapid.T) {
		runs++
		method := rapid.SampledFrom(methods).Draw(rt, "method")
		n := rapid.IntRange(1, maxItems).Draw(rt, "n")
		items := make([]proto.Item, 0, n)
		for i := range n {
			it := proto.Item{
				ID:   fmt.Sprintf("i-%d#0", i),
				Seq:  i + 1,
				Role: rapid.SampledFrom([]string{"user", "assistant"}).Draw(rt, fmt.Sprintf("role_%d", i)),
				Kind: proto.KindText,
				Text: fmt.Sprintf("keep text %d", i),
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("dirty_%d", i)) {
				it.MemoryInjections = proto.TurnMemoryInjections{{
					Summary: fmt.Sprintf("legacy summary %d", i),
					Source:  proto.MemoryInjectionSourceLocalKB,
				}}
				dirtySeen++
			}
			items = append(items, it)
		}
		payload := map[string]any{"history": "h1", "items": items}
		if method != assistantwire.DeviceSessionBranchSubtree {
			op := proto.Item{ID: "op#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "origin text"}
			if rapid.Bool().Draw(rt, "dirty_origin") {
				op.MemoryInjections = proto.TurnMemoryInjections{{Summary: "legacy origin summary", Source: proto.MemoryInjectionSourceExtension}}
				dirtySeen++
			}
			payload["turn_origin"] = &proto.TurnOrigin{Complete: true, Opening: &op, UserItems: []proto.Item{op}, BriefItems: []proto.Item{op}}
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			rt.Fatalf("marshal: %v", err)
		}
		response = raw
		out, err := h.CallNode(t.Context(), "box", method, json.RawMessage(`{"session_id":"s1","root_uuid":"root"}`))
		if err != nil {
			rt.Fatalf("CallNode %s: %v", method, err)
		}
		if strings.Contains(string(out), "memory_injections") || strings.Contains(string(out), "legacy ") {
			rt.Fatalf("CallNode %s leaked legacy capsule: %s", method, out)
		}
		var doc struct {
			Items      []proto.Item      `json:"items"`
			TurnOrigin *proto.TurnOrigin `json:"turn_origin"`
		}
		if err := json.Unmarshal(out, &doc); err != nil {
			rt.Fatalf("decode %s answer: %v", method, err)
		}
		if len(doc.Items) != len(items) {
			rt.Fatalf("items len = %d, want %d", len(doc.Items), len(items))
		}
		for i, it := range doc.Items {
			if len(it.MemoryInjections) != 0 || it.Text != items[i].Text || it.Role != items[i].Role {
				rt.Fatalf("item[%d] = %+v, want stripped copy of %+v", i, it, items[i])
			}
		}
		if doc.TurnOrigin != nil {
			if doc.TurnOrigin.Opening != nil && (len(doc.TurnOrigin.Opening.MemoryInjections) != 0 || doc.TurnOrigin.Opening.Text != "origin text") {
				rt.Fatalf("turn_origin opening = %+v", doc.TurnOrigin.Opening)
			}
			for i, it := range doc.TurnOrigin.UserItems {
				if len(it.MemoryInjections) != 0 {
					rt.Fatalf("turn_origin user_items[%d] leaked capsule", i)
				}
			}
			for i, it := range doc.TurnOrigin.BriefItems {
				if len(it.MemoryInjections) != 0 {
					rt.Fatalf("turn_origin brief_items[%d] leaked capsule", i)
				}
			}
		}
	})
	if runs < minRuns {
		t.Fatalf("property ran %d times, want at least %d", runs, minRuns)
	}
	if dirtySeen == 0 {
		t.Fatal("property never drew a legacy memory capsule")
	}
}
