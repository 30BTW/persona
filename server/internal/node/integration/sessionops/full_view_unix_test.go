//go:build !windows

package sessionops_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"syscall"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A full herdr view goes in through the node's own connection: the manager opens it on an agent's session, moves its
// focus by that session, is told the session of the pane that takes the focus, and no client outlives the connection.
func TestFullHerdrViewFollowsTheNodesSessions(t *testing.T) {
	n := startNodeWithPrep(t, nil, nil, func(data string) {
		home := filepath.Dir(data)
		script := `#!/bin/sh
case "$1 $2" in
"session list") printf '{"sessions":[{"name":"lab","default":true,"socket_path":"` + filepath.Join(home, "herdr.sock") + `"}]}' ;;
"session attach") echo "pid $$"; exec /bin/sleep 600 ;;
esac
`
		bin := filepath.Join(home, ".local", "bin") // first on the PATH a node gives itself
		if err := os.MkdirAll(bin, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bin, "herdr"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	})
	h := n.listenTerminal()
	h.configureClaude(claudeID, proto.StatusIdle, n.codexHome)
	h.showFocus("w1:p2")
	n.configure()
	n.untilRow("the agent in its pane", claudeID, func(s proto.Session) bool { return s.PaneID == pane })

	open := map[string]any{"client_id": "view", "session_id": claudeID, "focus": true, "cols": 90, "rows": 28}
	if got := n.call("herdr.client.open", open); got.result != `{"cols":90,"rows":28}` {
		t.Fatalf("open: %+v", got)
	}
	if got := h.focused(); !slices.Equal(got, []string{pane}) {
		t.Fatalf("herdr was asked to focus %v before the client opened", got)
	}
	var pid int
	n.until("the client's output", func() bool {
		pid = clientPID(t, n.events("herdr.client.data"))
		return pid != 0
	})

	if err := n.hub.Notify("herdr.client.focus", map[string]any{"client_id": "view", "session_id": claudeID}); err != nil {
		t.Fatal(err)
	}
	n.until("the focus the view asked for", func() bool { return slices.Equal(h.focused(), []string{pane, pane}) })

	// The first focus read is only the baseline, so it goes back and forth until one change is told.
	looks := 0
	n.until("the agent's pane taking the focus", func() bool {
		h.showFocus([]string{pane, "w1:p2"}[looks/10%2])
		looks++
		return slices.ContainsFunc(n.events("herdr.focus.changed"), func(params string) bool {
			var p struct {
				Pane    string `json:"pane_id"`
				Session string `json:"session_id"`
			}
			return json.Unmarshal([]byte(params), &p) == nil && p.Pane == pane && p.Session == claudeID
		})
	})

	n.hangUp()
	<-n.ended
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("the client outlived the connection: %v", err)
	}
}

// clientPID is the pid the fake client says first, 0 before it did.
func clientPID(t *testing.T, sent []string) int {
	t.Helper()
	var drawn []byte
	for _, params := range sent {
		var p struct {
			Data []byte `json:"data"`
		}
		if err := json.Unmarshal([]byte(params), &p); err != nil {
			t.Fatal(err)
		}
		drawn = append(drawn, p.Data...)
	}
	m := regexp.MustCompile(`pid (\d+)\r?\n`).FindSubmatch(drawn)
	if m == nil {
		return 0
	}
	pid, _ := strconv.Atoi(string(m[1]))
	return pid
}
