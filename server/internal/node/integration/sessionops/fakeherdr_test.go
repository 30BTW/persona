package sessionops_test

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/proto"
)

// terminal is a herdr server whose one pane runs Codex on the thread.
type terminal struct {
	n *testNode

	mu    sync.Mutex
	gone  bool     // the pane is closed
	typed []string // each request that types into the pane or closes it, "method params", in order
}

const pane = "w1:p1"

// startTerminal starts herdr before the node is configured, and makes it the node's terminal engine.
func (n *testNode) startTerminal() *terminal {
	n.t.Helper()
	listener, err := herdr.Listen(filepath.Join(filepath.Dir(n.codexHome), "herdr.sock"))
	if err != nil {
		n.t.Fatal(err)
	}
	n.t.Cleanup(func() { _ = listener.Close() })
	n.writeHistory()
	h := &terminal{n: n}
	n.engine = "herdr"
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go h.serve(conn)
		}
	}()
	return h
}

// writeHistory leaves the thread's history file on this computer, which is how the node knows a thread no app-server has.
func (n *testNode) writeHistory() {
	n.t.Helper()
	now := time.Now()
	day := filepath.Join(n.codexHome, "sessions", now.Format("2006"), now.Format("01"), now.Format("02"))
	if err := os.MkdirAll(day, 0o700); err != nil {
		n.t.Fatal(err)
	}
	history, _ := json.Marshal(map[string]any{"timestamp": now.UTC(), "type": "session_meta", "payload": map[string]any{"id": thread, "cwd": n.codexHome}})
	if err := os.WriteFile(filepath.Join(day, "rollout-"+now.Format("2006-01-02T15-04-05")+"-"+thread+".jsonl"), append(history, '\n'), 0o600); err != nil {
		n.t.Fatal(err)
	}
}

func (h *terminal) serve(conn net.Conn) {
	defer conn.Close()
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		return
	}
	var asked struct {
		ID     string          `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if json.Unmarshal(line, &asked) != nil {
		return
	}
	answer, _ := json.Marshal(map[string]any{"id": asked.ID, "result": h.answer(asked.Method, asked.Params)})
	_, _ = conn.Write(append(answer, '\n'))
}

func (h *terminal) answer(method string, params json.RawMessage) any {
	h.mu.Lock()
	defer h.mu.Unlock()
	agent := map[string]any{"agent": "codex", "agent_status": proto.StatusIdle, "pane_id": pane, "tab_id": "w1:t1", "workspace_id": "w1",
		"cwd": h.n.codexHome, "agent_session": map[string]any{"kind": "id", "value": thread}}
	switch method {
	case "session.snapshot":
		agents := []any{agent}
		if h.gone {
			agents = []any{}
		}
		return map[string]any{"snapshot": map[string]any{"workspaces": []any{}, "tabs": []any{}, "panes": agents, "agents": agents}}
	case "agent.get":
		return map[string]any{"agent": agent}
	case "pane.read":
		return map[string]any{"read": map[string]any{"text": "\n› \n\n  gpt-5 high · ~/w\n"}}
	case "agent.prompt", "pane.send_text", "pane.send_input", "pane.send_keys", "tab.close", "pane.close":
		h.typed = append(h.typed, method+" "+string(params))
	}
	return map[string]any{}
}

func (h *terminal) got() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.typed)
}
