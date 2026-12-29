package handovertest

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// CodexHandoverWire is one JSON-RPC line the fake app-server read from the node, in the order it read them.
type CodexHandoverWire struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Result json.RawMessage `json:"result"`
}

// CodexHandoverWires is every line the fake app-server read so far.
func CodexHandoverWires(dir string) []CodexHandoverWire {
	b, _ := os.ReadFile(filepath.Join(dir, "in.jsonl"))
	var out []CodexHandoverWire
	for _, line := range bytes.Split(b, []byte("\n")) {
		var w CodexHandoverWire
		if json.Unmarshal(line, &w) == nil {
			out = append(out, w)
		}
	}
	return out
}

// CodexHandoverAnswers is how many answers to the app-server's own request id the node wrote.
func CodexHandoverAnswers(dir, id string) int {
	count := 0
	for _, w := range CodexHandoverWires(dir) {
		if w.Method == "" && string(w.ID) == id {
			count++
		}
	}
	return count
}

// FakeCodexHandoverAppServer is the program TestCodexRunnerHandoverAcrossNodes runs as `codex app-server`, not a
// test: it logs every line the node writes, answers the handshake, thread/start and turn/start, and after turn/start
// starts the turn and asks a command approval of its own (id "ask-1"), completing the turn once that is answered.
func FakeCodexHandoverAppServer(exitNodeTest func(int)) {
	dir, thread := os.Getenv("PERSONA_FAKE_CODEX_HANDOVER"), os.Getenv("PERSONA_FAKE_CODEX_HANDOVER_THREAD")
	if dir == "" || thread == "" {
		return
	}
	// Visitor handover tests need the read-only thread attestation and a
	// sequence of the three approval requests a visitor conversation can hit.
	visitorAsks := os.Getenv("PERSONA_FAKE_CODEX_VISITOR_ASKS") == "1"
	in, err := os.OpenFile(filepath.Join(dir, "in.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		exitNodeTest(2)
	}
	// Synthetic persistent queue for Send-now handover tests; delete fails once
	// per process so the first removal can be uncertain and a retry succeeds.
	var queue []map[string]any
	if raw := os.Getenv("PERSONA_FAKE_CODEX_QUEUE"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &queue); err != nil {
			exitNodeTest(2)
		}
	}
	deleteAttempts := 0
	say := func(m map[string]any) {
		m["jsonrpc"] = "2.0"
		b, _ := json.Marshal(m)
		_, _ = os.Stdout.Write(append(b, '\n'))
	}
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		line := append([]byte(nil), sc.Bytes()...)
		_, _ = in.Write(append(append([]byte(nil), line...), '\n'))
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(line, &m) != nil || len(m.ID) == 0 {
			continue // a notification of the node's
		}
		if m.Method == "" { // the node answering a request of ours
			if visitorAsks {
				switch string(m.ID) {
				case `"ask-1"`:
					say(map[string]any{"id": "ask-2", "method": "item/fileChange/requestApproval", "params": map[string]any{
						"threadId": thread, "turnId": "turn-1", "itemId": "item-2", "cwd": ".",
						"grantRoot": "", "filePaths": []string{"visitor-edit.txt"}}})
				case `"ask-2"`:
					say(map[string]any{"id": "ask-3", "method": "item/permissions/requestApproval", "params": map[string]any{
						"threadId": thread, "turnId": "turn-1", "itemId": "item-3",
						"permissions": map[string]any{"network": true}}})
				case `"ask-3"`:
					say(map[string]any{"method": "turn/completed", "params": map[string]any{
						"threadId": thread, "turn": map[string]any{"id": "turn-1", "status": "completed"}}})
				}
				continue
			}
			if string(m.ID) == `"ask-1"` {
				say(map[string]any{"method": "turn/completed", "params": map[string]any{
					"threadId": thread, "turn": map[string]any{"id": "turn-1", "status": "completed"}}})
			}
			continue
		}
		result := map[string]any{"data": []any{map[string]any{"name": "persona", "tools": map[string]any{"kb_search": 1, "kb_get": 1, "decisions_query": 1}}}}
		switch m.Method {
		case "thread/start":
			result["thread"] = map[string]any{"id": thread}
			if visitorAsks {
				// The visitor policy attests a read-only thread and names no inherited MCP server.
				result["approvalPolicy"] = "never"
				result["sandbox"] = map[string]any{"type": "readOnly"}
			}
		case "config/read":
			result = map[string]any{"config": map[string]any{"mcp_servers": map[string]any{"persona": map[string]any{}}}}
		case "turn/start":
			result["turn"] = map[string]any{"id": "turn-1", "status": "inProgress"}
		case "thread/queue/list":
			result["data"] = queue
		case "thread/queue/delete":
			var p struct {
				ID string `json:"queuedSubmissionId"`
			}
			_ = json.Unmarshal(m.Params, &p)
			deleteAttempts++
			if deleteAttempts == 1 {
				say(map[string]any{"id": m.ID, "error": map[string]any{"code": -32000, "message": "connection closed before delete"}})
				continue
			}
			for i, e := range queue {
				if e["id"] == p.ID {
					queue = append(queue[:i], queue[i+1:]...)
					break
				}
			}
			result["deleted"] = true
		case "turn/steer":
			result["turnId"] = "turn-1"
		case "persona/test/visitor-asks":
			// Only the node that took the visitor conversation over triggers
			// the chain of approval requests.
			say(map[string]any{"id": "ask-1", "method": "item/commandExecution/requestApproval", "params": map[string]any{
				"threadId": thread, "turnId": "turn-2", "itemId": "item-1", "command": "touch handed-over"}})
		}
		say(map[string]any{"id": m.ID, "result": result})
		if m.Method == "turn/start" && !visitorAsks {
			say(map[string]any{"method": "turn/started", "params": map[string]any{
				"threadId": thread, "turn": map[string]any{"id": "turn-1", "status": "inProgress"}}})
			say(map[string]any{"method": "item/agentMessage/delta", "params": map[string]any{
				"threadId": thread, "turnId": "turn-1", "itemId": "reply", "delta": "parent text"}})
			say(map[string]any{"id": "ask-1", "method": "item/commandExecution/requestApproval", "params": map[string]any{
				"threadId": thread, "turnId": "turn-1", "itemId": "item-1", "command": "touch handed-over"}})
		}
	}
	exitNodeTest(0)
}

func CheckCodexAnswers(t *testing.T, wire string, nextID int64, pingServer func() error) {
	for _, w := range CodexHandoverWires(wire) {
		if w.Method == "" && string(w.ID) == `"ask-1"` && !bytes.Contains(w.Result, []byte(`"accept"`)) {
			t.Fatalf("B's answer = %s, want accept", w.Result)
		}
	}

	// B's own requests are numbered above every id A used.
	if err := pingServer(); err != nil {
		t.Fatal(err)
	}
	seen := map[int64]bool{}
	var ping int64
	for _, w := range CodexHandoverWires(wire) {
		var id int64
		if w.Method == "" || json.Unmarshal(w.ID, &id) != nil {
			continue
		}
		if seen[id] {
			t.Fatalf("request id %d reached the app-server twice", id)
		}
		seen[id] = true
		if w.Method == "persona/test/ping" {
			ping = id
		}
	}
	if ping <= nextID {
		t.Fatalf("B numbered its request %d, not above the %d A used", ping, nextID)
	}
	if n := CodexHandoverAnswers(wire, `"ask-1"`); n != 1 {
		t.Fatalf("the approval was answered %d times", n)
	}
}

func CheckCodexBefore(t *testing.T, wire string, nextID int64) {
	before := CodexHandoverWires(wire)
	var usedByA int64
	for _, w := range before {
		var id int64
		if w.Method != "" && json.Unmarshal(w.ID, &id) == nil {
			usedByA = max(usedByA, id)
		}
	}
	if usedByA == 0 || usedByA > nextID {
		t.Fatalf("A used request ids up to %d, handed over next id %d", usedByA, nextID)
	}
	if n := CodexHandoverAnswers(wire, `"ask-1"`); n != 0 {
		t.Fatalf("A answered the approval %d times before the handover", n)
	}

}

func CheckVisitorAnswers(t *testing.T, wire string) {
	// The fake asks command (ask-1), file change (ask-2) and permission
	// escalation (ask-3) in order; each must be answered with a refusal.
	answers := map[string]json.RawMessage{}
	for _, w := range CodexHandoverWires(wire) {
		if w.Method == "" && len(w.Result) > 0 {
			answers[string(w.ID)] = w.Result
		}
	}
	for id, want := range map[string]string{
		`"ask-1"`: `"decision":"decline"`,
		`"ask-2"`: `"decision":"decline"`,
	} {
		result, ok := answers[id]
		if !ok {
			t.Fatalf("B did not answer %s", id)
		}
		if !bytes.Contains(result, []byte(want)) {
			t.Fatalf("B answered %s with %s, want %s", id, result, want)
		}
	}
	perm, ok := answers[`"ask-3"`]
	if !ok {
		t.Fatal("B did not answer ask-3")
	}
	var permReply struct {
		Permissions map[string]any `json:"permissions"`
	}
	if err := json.Unmarshal(perm, &permReply); err != nil || permReply.Permissions == nil || len(permReply.Permissions) != 0 {
		t.Fatalf("B answered the permission request with %s, want an empty grant", perm)
	}
}

func InstallCodex(t *testing.T, codexHandoverTestThread string, shellQuote func(string) string, visitor bool) string {
	wire := t.TempDir()
	t.Setenv("PERSONA_FAKE_CODEX_HANDOVER", wire)
	t.Setenv("PERSONA_FAKE_CODEX_HANDOVER_THREAD", codexHandoverTestThread)
	if visitor {
		t.Setenv("PERSONA_FAKE_CODEX_VISITOR_ASKS", "1")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nexec " + shellQuote(exe) + " -test.run='^TestFakeCodexHandoverAppServer$'\n"
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), "bin", "codex"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return wire
}
