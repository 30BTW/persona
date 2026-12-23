//go:build !windows

package planstarttest_test

import (
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestPiVisitorAssistantStart(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	cwd := filepath.Join(h.dir, "assistant")
	const id = "01a10000-0000-7000-8000-0000000000e1"
	sent := make(chan string, 4)
	connect := func(name string, companion bool) *rpc.Peer {
		t.Helper()
		conn, err := net.DialTimeout("unix", filepath.Join(h.sockDir, "r.sock"), 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		peer := rpc.New(name, conn)
		peer.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
			switch method {
			case "session.start":
				return map[string]any{"session": proto.Session{SessionID: id, Cwd: cwd, Status: proto.StatusOffline}}, nil
			case "session.send":
				sent <- string(raw)
			}
			return map[string]bool{"ok": true}, nil
		}
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		go func() { _ = peer.Serve(ctx, conn) }()
		hello := map[string]any{"runtime": name, "agent": "pi", "name": "Pi Web", "version": "1.0.0", "protocol": 1,
			"caps": map[string]bool{"assistant": true, "send": true, "start": companion, "standing_memory": true, "supervision_policy": true}}
		if companion {
			hello["launcher"] = "pi-web"
			hello["launchers"] = []map[string]string{{"name": "pi-web", "agent": "pi"}}
		}
		if err := peer.Call(ctx, "runtime.hello", hello, nil); err != nil {
			t.Fatal(err)
		}
		return peer
	}
	connect("pi-files", true)
	p := map[string]any{"launcher": "pi-web", "visitor": true, "cwd": cwd, "new_session_id": "01a10000-0000-7000-8000-0000000000e2"}
	raw, err := h.call("assistant.send", p)
	if err != nil || !strings.Contains(string(raw), id) || len(sent) != 0 {
		t.Fatalf("prepare: %s %v", raw, err)
	}
	if st := string(h.state(id)); !strings.Contains(st, `"visitor":true`) || !strings.Contains(st, `"runtime_assistant":true`) {
		t.Fatalf("visitor assistant not persisted before the first turn: %s", st)
	}
	if _, err := h.call("session.send", map[string]any{"session_id": id, "visitor": true, "text": "first question", "client_msg_id": "first"}); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 {
		t.Fatalf("got %d sends", len(sent))
	}
	if turn := <-sent; !strings.Contains(turn, "first question") || strings.Contains(turn, "memory_dir") {
		t.Fatalf("first turn: %s", turn)
	}
	// A second connection that has not taken ownership cannot use the
	// prepared ID as an anonymous caller, even for non-assistant tools.
	other := connect("pi-web", false)
	var res proto.ToolResult
	if err := other.Call(t.Context(), "mcp.call", map[string]any{"name": "phone_contacts", "session_id": id}, &res); err != nil || !res.IsError {
		t.Fatalf("unowned Pi caller: %v %v", res, err)
	}
}
