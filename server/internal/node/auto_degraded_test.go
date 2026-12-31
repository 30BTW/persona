package node

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// A Cursor runtime modes readback applies model and effort independently: a
// model-only report clears the effort, an effort-only report keeps the model.
func TestCursorPartialSelection(t *testing.T) {
	n, _ := runtimeNode(t)
	hello := assistantRuntimeHello()
	hello["runtime"], hello["name"], hello["launcher"], hello["agent"] = "cursor-cli", "Cursor CLI", "cursor", cursorAgent
	hello["caps"].(map[string]any)["modes"] = true
	hello["caps"].(map[string]any)["model"] = true
	host := dialRuntime(t, n, hello)
	id := "cursor-rt-partial"
	recordtest.Put(n.state, id, recordtest.Row{Launcher: cursorAgent, Cwd: "/tmp/proj", AppMode: proto.ModeDefault, Model: "m1", ModelEffort: "high"})
	host.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "session.modes" {
			return map[string]any{"model": "m2"}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	conn := n.runtimes.ready()[0]
	call := func(params map[string]any) {
		b, _ := json.Marshal(params)
		if _, err, handled := n.runtimeHandle(t.Context(), conn, "session.modes", b); !handled || err != nil {
			t.Fatalf("runtimeHandle session.modes = handled=%v err=%v", handled, err)
		}
	}
	call(map[string]any{"session_id": id, "model": "m2"})
	if st, ok := recordtest.Get(n.state, id); !ok || st.Model != "m2" || st.ModelEffort != "" {
		t.Fatalf("model-only readback = %+v ok=%v", st, ok)
	}
	host.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "session.modes" {
			return map[string]any{"effort": "low"}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	call(map[string]any{"session_id": id, "effort": "low"})
	if st, ok := recordtest.Get(n.state, id); !ok || st.Model != "m2" || st.ModelEffort != "low" {
		t.Fatalf("effort-only readback = %+v ok=%v", st, ok)
	}
}

// saidHello is a hand-made connection as it is once the node accepted its hello.
func saidHello(h *runtimeConn) *runtimeConn {
	h.acceptHello(h.hello)
	return h
}

// readyAs is saidHello for a connection registered as runtime, running agent.
func readyAs(h *runtimeConn, runtime, agent string) {
	h.hello.Runtime, h.hello.Agent, h.ready = runtime, agent, true
	saidHello(h)
}

// The agent a hello names decides, not the runtime id it is hosted under: a Cursor in Antigravity Desktop has its model
// kept and said again, and its stops are marked as that host's are, until a message of its own.
func TestNamedAgentOutranksItsHostsRuntimeID(t *testing.T) {
	n, _ := runtimeNode(t)
	hello := assistantRuntimeHello()
	hello["runtime"], hello["name"], hello["launcher"], hello["agent"] = agyDesktopRuntimeID, "Antigravity", "cursor", cursorAgent
	caps := hello["caps"].(map[string]any)
	caps["model"], caps["modes"], caps["queue_send_now"] = true, true, true
	host := dialRuntime(t, n, hello)
	const id = "cursor-rt-hosted"
	recordtest.Put(n.state, id, recordtest.Row{Launcher: cursorAgent, Cwd: "/tmp/proj", Model: "m1"})
	setRuntimeAnswer(host, func(method string, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true, "model": "m2"}, nil
	})
	conn := n.runtimes.ready()[0]
	if !conn.traits().stopMarks {
		t.Error("the host's stops are no longer marked")
	}
	if _, err, handled := n.runtimeHandle(t.Context(), conn, "session.modes", json.RawMessage(`{"session_id":"`+id+`","model":"m2"}`)); !handled || err != nil {
		t.Fatalf("session.modes = handled=%v err=%v", handled, err)
	}
	if st, _ := recordtest.Get(n.state, id); st.Model != "m2" {
		t.Errorf("model kept = %q, want m2", st.Model)
	}
	if _, err, handled := n.runtimeHandle(t.Context(), conn, "session.send", json.RawMessage(`{"session_id":"`+id+`","text":"hi","origin_known":true}`)); !handled || err != nil {
		t.Fatalf("session.send = handled=%v err=%v", handled, err)
	}
	if sent := host.got("session.send"); len(sent) != 1 || !strings.Contains(string(sent[0]), `"m2"`) {
		t.Errorf("the message does not say the kept model: %s", sent)
	}
	n.agyStopped = map[string]agyStop{agyTestID: agy.NewStopMark(agyTestRow, time.Now())}
	if _, err, handled := n.runtimeHandle(t.Context(), conn, "session.queue.send_now", json.RawMessage(`{"session_id":"agy-`+agyTestID+`"}`)); !handled || err != nil {
		t.Fatalf("session.queue.send_now = handled=%v err=%v", handled, err)
	}
	if len(n.agyStopped) != 1 {
		t.Error("Send now ended a stop mark, which only Antigravity's own does")
	}
}

// A connection replaced while it answers a model change must not write over what its replacement kept since.
func TestReplacedConnectionsLateModelIsNotKept(t *testing.T) {
	n, _ := runtimeNode(t)
	hello := assistantRuntimeHello()
	hello["runtime"], hello["name"], hello["launcher"], hello["agent"] = "cursor-cli", "Cursor CLI", "cursor", cursorAgent
	hello["caps"].(map[string]any)["model"], hello["caps"].(map[string]any)["modes"] = true, true
	host := dialRuntime(t, n, hello)
	const id = "cursor-rt-late"
	recordtest.Put(n.state, id, recordtest.Row{Launcher: cursorAgent, Cwd: "/tmp/proj", Model: "m1"})
	conn := n.runtimes.ready()[0]
	setRuntimeAnswer(host, func(method string, _ json.RawMessage) (any, error) {
		if method == "session.modes" {
			n.runtimes.mu.Lock()
			conn.superseded = true
			n.runtimes.mu.Unlock()
			n.state.RecordRuntimeModelEffort(id, modelswitch.RuntimeModelChange(cursorAgent, "newer", "", "newer", ""))
		}
		return map[string]any{"ok": true, "model": "late"}, nil
	})
	_, _, _ = n.runtimeHandle(t.Context(), conn, "session.modes", json.RawMessage(`{"session_id":"`+id+`","model":"late"}`))
	if got := len(host.got("session.modes")); got != 1 {
		t.Fatalf("the old connection was asked %d times, want once", got)
	}
	if st, _ := recordtest.Get(n.state, id); st.Model != "newer" {
		t.Fatalf("model kept = %q, want the replacement's", st.Model)
	}
}

func TestAutoDegradedEndToEnd(t *testing.T) {
	t.Run("assistant start auto degraded vs native bypass and mode clear", func(t *testing.T) {
		n, hub := runtimeNode(t)
		assistantHub(hub)
		hello := assistantRuntimeHello()
		hello["runtime"], hello["name"], hello["launcher"], hello["agent"] = "agy", "Antigravity", "agy", "agy"
		hello["caps"].(map[string]any)["modes"] = true
		host := dialRuntime(t, n, hello)
		cwd := identity.AssistantDir(n.home)
		nextID := "agy-degraded-1"
		host.answer = func(method string, params json.RawMessage) (any, error) {
			switch method {
			case "session.start":
				return map[string]any{"session": map[string]any{
					"session_id": nextID, "cwd": cwd, "status": "idle", "agent": "agy",
					"permission_mode": proto.ModeBypass,
					"capabilities": map[string]any{
						"rewind":           false,
						"permission_modes": []string{proto.ModeDefault, "acceptEdits", proto.ModePlan, proto.ModeBypass},
					},
				}}, nil
			case "session.modes":
				var p struct {
					PermissionMode string `json:"permission_mode"`
				}
				_ = json.Unmarshal(params, &p)
				if p.PermissionMode == "auto" {
					return map[string]any{"permission_mode": proto.ModeBypass}, nil
				}
				return map[string]any{"permission_mode": p.PermissionMode}, nil
			default:
				return map[string]any{"ok": true}, nil
			}
		}

		// 1. Explicit "auto" degraded to bypassPermissions sets AutoDegraded=true and persists it.
		if _, err := nodeCall(t, n, "assistant.send", map[string]any{
			"cwd": cwd, "launcher": "agy", "text": "hello",
			"permission_mode": "auto", "permission_mode_explicit": true,
		}); err != nil {
			t.Fatalf("assistant.send(auto): %v", err)
		}
		if !n.autoDegradedOf("agy-degraded-1") {
			t.Fatalf("expected autoDegradedOf=true after auto start degraded to bypass")
		}
		if st, _ := recordtest.Get(n.state, "agy-degraded-1"); !st.AutoDegraded {
			t.Fatalf("expected persisted st.AutoDegraded=true, got %+v", st)
		}

		// 2. Native/explicit bypassPermissions start keeps AutoDegraded=false.
		nextID = "agy-native-bypass-1"
		if _, err := nodeCall(t, n, "assistant.send", map[string]any{
			"cwd": cwd, "launcher": "agy", "text": "hello",
			"permission_mode": proto.ModeBypass, "permission_mode_explicit": true,
		}); err != nil {
			t.Fatalf("assistant.send(bypass): %v", err)
		}
		if n.autoDegradedOf("agy-native-bypass-1") {
			t.Fatalf("native bypass start unexpectedly set auto_degraded=true")
		}
		if st, _ := recordtest.Get(n.state, "agy-native-bypass-1"); st.AutoDegraded {
			t.Fatalf("native bypass start persisted AutoDegraded=true: %+v", st)
		}

		// 3. Explicitly choosing bypassPermissions on the degraded session clears AutoDegraded.
		if _, err := nodeCall(t, n, "session.modes", map[string]any{
			"session_id": "agy-degraded-1", "permission_mode": proto.ModeBypass,
		}); err != nil {
			t.Fatalf("session.modes(bypass): %v", err)
		}
		if n.autoDegradedOf("agy-degraded-1") {
			t.Fatalf("explicit bypassPermissions did not clear auto_degraded")
		}

		// 4. Re-requesting auto re-flags AutoDegraded; switching to default clears it.
		if _, err := nodeCall(t, n, "session.modes", map[string]any{
			"session_id": "agy-degraded-1", "permission_mode": "auto",
		}); err != nil {
			t.Fatalf("session.modes(auto): %v", err)
		}
		if !n.autoDegradedOf("agy-degraded-1") {
			t.Fatalf("auto degradation via session.modes did not set auto_degraded")
		}
		if _, err := nodeCall(t, n, "session.modes", map[string]any{
			"session_id": "agy-degraded-1", "permission_mode": proto.ModeDefault,
		}); err != nil {
			t.Fatalf("session.modes(default): %v", err)
		}
		if n.autoDegradedOf("agy-degraded-1") {
			t.Fatalf("switching to default did not clear auto_degraded")
		}
	})

	t.Run("external session non-fabrication", func(t *testing.T) {
		n, _ := runtimeNode(t)
		// External session without state record stays in-memory only (no fabricated personaStart).
		n.setAutoDegraded("agy-external-1", true)
		if !n.autoDegradedOf("agy-external-1") {
			t.Fatalf("in-memory auto_degraded not recorded")
		}
		if _, ok := n.state.PersonaStart("agy-external-1"); ok {
			t.Fatalf("setAutoDegraded fabricated personaStart for external session")
		}
	})

	t.Run("non-assistant runtime session.modes sets and clears auto_degraded", func(t *testing.T) {
		n, _ := runtimeNode(t)
		hello := assistantRuntimeHello()
		hello["runtime"], hello["name"], hello["launcher"], hello["agent"] = agyRuntimeID, "Antigravity", "agy", agyAgent
		hello["caps"].(map[string]any)["modes"] = true
		host := dialRuntime(t, n, hello)
		recordtest.Put(n.state, "agy-rt-mode-1", recordtest.Row{Launcher: agyAgent, Cwd: "/tmp/proj", AppMode: proto.ModeDefault})
		host.answer = func(method string, params json.RawMessage) (any, error) {
			if method != "session.modes" {
				return map[string]any{"ok": true}, nil
			}
			var p struct {
				PermissionMode string `json:"permission_mode"`
			}
			_ = json.Unmarshal(params, &p)
			if p.PermissionMode == "auto" {
				return map[string]any{"permission_mode": proto.ModeBypass}, nil
			}
			return map[string]any{"permission_mode": p.PermissionMode}, nil
		}
		ready := n.runtimes.ready()
		var conn *runtimeConn
		if len(ready) > 0 {
			conn = ready[0]
		}
		if conn == nil {
			t.Fatalf("runtime %q not registered", agyRuntimeID)
		}
		callModes := func(mode string) {
			b, _ := json.Marshal(map[string]any{"session_id": "agy-rt-mode-1", "permission_mode": mode})
			if _, err, handled := n.runtimeHandle(context.Background(), conn, "session.modes", b); !handled || err != nil {
				t.Fatalf("runtimeHandle session.modes(%q): handled=%v err=%v", mode, handled, err)
			}
		}
		callModes("auto")
		if !n.autoDegradedOf("agy-rt-mode-1") {
			t.Fatalf("expected auto_degraded=true after runtime auto degrade")
		}
		callModes(proto.ModeBypass)
		if n.autoDegradedOf("agy-rt-mode-1") {
			t.Fatalf("expected auto_degraded=false after explicit bypassPermissions")
		}
		callModes("auto")
		callModes(proto.ModeDefault)
		if n.autoDegradedOf("agy-rt-mode-1") {
			t.Fatalf("expected auto_degraded=false after default")
		}
	})
}
