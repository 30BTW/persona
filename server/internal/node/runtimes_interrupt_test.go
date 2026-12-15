package node

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A person's Stop reaches the runtime as interactive, so it may acknowledge the cancel before the turn ends; the node
// reports that as state "cancelling". Automated callers keep the runtime's full settle wait and its settled answer.
func TestRuntimeInterruptInteractiveHintAndCancellingState(t *testing.T) {
	n, _ := runtimeNode(t)
	host := dialRuntime(t, n, map[string]any{
		"runtime": "toy", "name": "Toy", "launcher": "toy",
		"caps": map[string]any{"start": true, "send": true, "interrupt": true},
	})
	const id = "toy-interrupt-1"
	if err := host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{
		"session_id": id, "cwd": "/code", "status": proto.StatusWorking,
	}}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the runtime lists its session", func() bool {
		_, _, known := n.runtimes.belongs(id)
		return known
	})
	host.answer = func(string, json.RawMessage) (any, error) { return map[string]any{"ok": true}, nil }

	raw, err := nodeCall(t, n, "session.interrupt", map[string]any{"session_id": id, "interactive": true})
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out["ok"] != true || out["state"] != "cancelling" || out["settled"] != nil {
		t.Fatalf("interactive answer = %v, want ok and state cancelling without settled", out)
	}
	sent := host.got("session.interrupt")
	var params map[string]any
	if len(sent) != 1 {
		t.Fatalf("runtime interrupts = %d, want 1", len(sent))
	}
	if err := json.Unmarshal(sent[0], &params); err != nil {
		t.Fatal(err)
	}
	if params["interactive"] != true {
		t.Fatalf("runtime params = %v, want interactive true", params)
	}

	// The runtime ended the turn before answering: the node keeps its settled answer.
	host.answer = func(string, json.RawMessage) (any, error) { return map[string]any{"ok": true, "settled": true}, nil }
	raw, err = nodeCall(t, n, "session.interrupt", map[string]any{"session_id": id, "interactive": true})
	if err != nil {
		t.Fatal(err)
	}
	out = nil
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out["settled"] != true || out["state"] != nil {
		t.Fatalf("settled answer = %v, want only settled true", out)
	}

	// A programmatic caller sends no hint and keeps the full wait.
	if _, err := nodeCall(t, n, "session.interrupt", map[string]any{"session_id": id}); err != nil {
		t.Fatal(err)
	}
	sent = host.got("session.interrupt")
	params = nil
	if err := json.Unmarshal(sent[2], &params); err != nil {
		t.Fatal(err)
	}
	if _, set := params["interactive"]; set {
		t.Fatalf("programmatic runtime params = %v, want no interactive hint", params)
	}
}
