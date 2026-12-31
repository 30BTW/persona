package sessionops_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The lines written into an Agent's session reach the manager while its last node.configure takes them: not under a
// full configuration that leaves them out, and again after a partial one that names them.
func TestOwnerLinesFollowTheManagersConfiguration(t *testing.T) {
	eachMode(t, func(t *testing.T, n *testNode) {
		home := filepath.Dir(n.codexHome)
		state, _ := json.Marshal(map[string]any{"since": time.Now().Add(-time.Hour)})
		if err := os.WriteFile(filepath.Join(filepath.Dir(n.socket), "owner-lines.json"), state, 0o600); err != nil {
			t.Fatal(err)
		}
		in := &claudeInbox{transcript: filepath.Join(home, ".claude", "projects", "-w", outsideID+".jsonl")}
		if err := os.MkdirAll(filepath.Dir(in.transcript), 0o700); err != nil {
			t.Fatal(err)
		}
		// say writes a command, which is sent without a search for its sender, and the reply the list shows after it.
		say := func(reply string) {
			now := time.Now().UTC().Format(time.RFC3339Nano)
			in.write(t, map[string]any{"type": "user", "uuid": "u-" + reply, "timestamp": now, "cwd": home, "sessionId": outsideID,
				"message": map[string]any{"role": "user", "content": "/note " + reply}})
			in.write(t, map[string]any{"type": "assistant", "uuid": "a-" + reply, "timestamp": now, "cwd": home, "sessionId": outsideID,
				"message": map[string]any{"role": "assistant", "stop_reason": "end_turn", "content": []any{map[string]any{"type": "text", "text": reply}}}})
			n.untilRow("the reply "+reply, outsideID, func(s proto.Session) bool { return s.LastText == reply })
		}
		var batches atomic.Int32
		n.mu.Lock()
		n.asked = func(method string) {
			if method == assistantwire.MethodOwnerLines {
				batches.Add(1)
			}
		}
		n.mu.Unlock()
		takes := []string{assistantwire.ManagerFeatureOwnerLines}

		n.must("node.configure", map[string]any{"manager_features": takes})
		runClaude(t, home, nil)
		say("one")
		n.until("the first line", func() bool { return batches.Load() > 0 })

		n.must("node.configure", map[string]any{"engine": "none", "machine_id": "box"})
		before := batches.Load()
		for _, reply := range []string{"two", "three"} { // each shown by a poll of its own, which would feed the report
			say(reply)
		}
		if got := batches.Load(); got != before {
			t.Fatalf("%d batches went to a manager that takes none", got-before)
		}

		n.must("node.configure", map[string]any{"manager_features": takes})
		say("four")
		n.until("the lines again", func() bool { return batches.Load() > before })
	})
}

// sessions.senders goes through the method table to the transcripts under the node's own home, and keeps what it read
// under the node's directory; a request that names no line is refused.
func TestSendersThroughTheMethodTable(t *testing.T) {
	eachMode(t, func(t *testing.T, n *testNode) {
		if got := n.call(proto.MethodSessionsSenders, map[string]any{"lines": []any{}}); got.result != "" {
			t.Errorf("an empty request was answered: %+v", got)
		}
		at := time.Now().UTC().Truncate(time.Second)
		words := "Lane report: the queue drains on reconnect, tested twice."
		call, _ := json.Marshal(map[string]any{"type": "assistant", "timestamp": at.Add(-20 * time.Second), "cwd": "/w",
			"message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "t1", "name": "Bash",
				"input": map[string]any{"command": "herdr pane run w1:p4 '" + words + "'"}}}}})
		lane := filepath.Join(filepath.Dir(n.codexHome), ".claude", "projects", "-p", "lane.jsonl")
		if err := os.MkdirAll(filepath.Dir(lane), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(lane, append(call, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		q, ok := proto.SenderQueryFor("line-1", at, "receiver", "w1:p4", words)
		if !ok {
			t.Fatal("no query for a full line")
		}
		got := n.call(proto.MethodSessionsSenders, proto.SendersRequest{Lines: []proto.SenderQuery{q}})
		var res proto.SendersResult
		if err := json.Unmarshal([]byte(got.result), &res); err != nil {
			t.Fatalf("%+v: %v", got, err)
		}
		want := proto.SenderMatch{Key: "line-1", Session: "lane", Tool: "Bash", Pane: "w1:p4", DelayMS: 20000}
		if !res.Stats.Complete || len(res.Senders) != 1 || res.Senders[0] != want {
			t.Errorf("answer %+v, want %+v from a complete search", res, want)
		}
		if strings.Contains(got.result, "drains") {
			t.Errorf("the answer carries a transcript's words: %s", got.result)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(n.socket), "cache", "senders.json")); err != nil {
			t.Errorf("what was read is not kept: %v", err)
		}
	})
}
