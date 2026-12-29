package sessionops_test

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// Only Claude Code says that Esc stops nothing while it rests. Codex and the TRAE CLI get the Esc also then, whether the
// manager names their pane or not.
func TestInterruptOtherAgentsAtRestPressesEsc(t *testing.T) {
	const traex = "d4444444-3333-4444-5555-777777777777"
	for _, c := range []struct {
		name, id string
		start    func(n *testNode) *terminal
	}{
		{"Codex", thread, (*testNode).startTerminal},
		{"TRAE CLI", traex, func(n *testNode) *terminal {
			h := n.listenTerminal()
			h.configureTraex(traex)
			return h
		}},
	} {
		for _, route := range []map[string]any{nil, claudeRoute()} {
			name := c.name
			if route != nil {
				name += ", the pane named"
			}
			t.Run(name, func(t *testing.T) {
				n := startNode(t, nil)
				h := c.start(n)
				n.configure()
				n.untilRow("the agent in its pane", c.id, func(row proto.Session) bool { return row.PaneID == pane })
				read(t, n.ask("session.interrupt", c.id, route), reply{result: `{"ok":true}`})
				want := []string{`pane.send_keys {"keys":["esc"],"pane_id":"` + pane + `"}`}
				if got := h.got(); !slices.Equal(got, want) {
					t.Errorf("the pane got %v, want %v", got, want)
				}
			})
		}
	}
}

// The answer for a Claude at rest, byte for byte, with and without its pane named.
func TestInterruptClaudeAtRestAnswer(t *testing.T) {
	for name, route := range map[string]map[string]any{"no route": nil, "its pane": claudeRoute()} {
		t.Run(name, func(t *testing.T) {
			n, h, cwd := claudeTerminal(t, proto.StatusIdle)
			writeClaudeTranscript(t, os.Getenv("HOME"), cwd, claudeID, finishedClaudeLines(cwd)...)
			read(t, n.ask("session.interrupt", claudeID, route), reply{result: `{"not_running":true,"ok":true,"settled":true}`})
			if got := h.got(); len(got) != 0 {
				t.Errorf("the pane got %v", got)
			}
		})
	}
}

// Stop does not wait for a message on its way in: the Esc goes in while the host still has the prompt.
func TestInterruptTerminalDoesNotWaitForASend(t *testing.T) {
	n, h, cwd := claudeTerminal(t, proto.StatusWorking)
	writeClaudeTranscript(t, os.Getenv("HOME"), cwd, claudeID, claudeProgressLines(cwd)...)
	h.setError("agent.prompt", "internal", "enough") // the send ends with the prompt
	stopped := make(chan reply, 1)
	h.setBeforeAnswer(func(method string, _ json.RawMessage) {
		if method == "agent.prompt" {
			select {
			case stopped <- n.ask("session.interrupt", claudeID, nil):
			default:
			}
		}
	})
	_ = n.ask(send, claudeID, message("m-1"))
	select {
	case have := <-stopped:
		read(t, have, reply{result: `{"ok":true}`})
	default:
		t.Fatal("the message never reached the host")
	}
}
