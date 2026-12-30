//go:build !node_shard || node_agy

package node

import (
	"context"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/proto"
)

// withAgyBrainOpen stands in for the agy processes' open brain directories (agypresence.go, #23231).
func withAgyBrainOpen(t *testing.T, open map[string][]int, ok bool) {
	t.Helper()
	old := agyBrainOpen
	agyBrainOpen = func(context.Context) (map[string][]int, bool) { return open, ok }
	panebind.InvalidateBrainCache()
	t.Cleanup(func() { agyBrainOpen = old; panebind.InvalidateBrainCache() })
}

// agyTerminalNode is a node whose companion lists agyTestID and would fail any call that reached it (no peer), with
// agy's data in a directory of its own where no presence lock exists.
func agyTerminalNode(t *testing.T) (*Node, string) {
	t.Helper()
	n, _, _ := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", t.TempDir())
	row := "agy-" + agyTestID
	n.runtimes = newRuntimeRegistry()
	companion := n.runtimes.add(nil)
	readyAs(companion, agyAgent, "")
	n.runtimes.setSessions(companion, []proto.Session{{SessionID: row, Agent: agyAgent, Status: proto.StatusIdle}})
	return n, row
}

// agy 1.5.24 with no lock on a conversation a terminal has open: a message is refused with the way to reach it, and
// never goes to the companion's agy acp, which would fork it (#23231).
func TestAgyTerminalWithoutLockRefusesNotForks(t *testing.T) {
	n, row := agyTerminalNode(t)
	withAgyBrainOpen(t, map[string][]int{agyTestID: {5555}}, true)
	for _, method := range []string{"session.send", proto.MethodSessionSendUnseen, "session.interrupt"} {
		_, err := request(t, n, method, map[string]any{"session_id": row, "text": "hi", "client_msg_id": "c-" + method})
		if code, _ := refusalOf(t, err); code != codeAgyInTerminal {
			t.Fatalf("%s: %v, want %s", method, err, codeAgyInTerminal)
		}
	}
	// Nor through a route the manager leased to the companion, nor as a side chat (its native fork loads it).
	route := proto.SessionRouteRef{Kind: proto.SessionRouteRuntime, ID: runtimeRouteID(agyAgent, row)}
	_, err := request(t, n, "session.send", map[string]any{"session_id": row, "text": "hi", "client_msg_id": "c-route", "route": route})
	if code, _ := refusalOf(t, err); code != codeAgyInTerminal {
		t.Fatalf("routed send: %v, want %s", err, codeAgyInTerminal)
	}
	_, err = request(t, n, "session.fork", map[string]any{"session_id": row, "text": "aside?", "side": true, "client_msg_id": "c-side"})
	if code, _ := refusalOf(t, err); code != codeAgyInTerminal {
		t.Fatalf("side chat: %v, want %s", err, codeAgyInTerminal)
	}
}

// The same agy, started through persona-node agy, takes the message in its one conversation; a second agy with the
// conversation open as well leaves it refused, since which one shows it cannot be told.
func TestAgyTerminalWithoutLockTakesTheMessage(t *testing.T) {
	n, row := agyTerminalNode(t)
	calls := fakeAgyTerminal(t, "tok-1", http.StatusOK) // pid 4242 has agyTestID open, with a token
	withAgyBrainOpen(t, map[string][]int{agyTestID: {4242}}, true)
	_, strictErr := request(t, n, "session.send", map[string]any{"session_id": row, "text": "strict", "compact_if_full": true, "require_idle_compact": true})
	requireAgyNotSent(t, strictErr)
	if _, err := request(t, n, "session.send", map[string]any{"session_id": row, "text": "从手机来的", "client_msg_id": "c1", "compact_if_full": true}); err != nil {
		t.Fatalf("send: %v", err)
	}
	if got := calls(); len(got) != 1 || got[0].path != agyLSService+"SendUserCascadeMessage" {
		t.Fatalf("the language server was asked %+v", got)
	}
	withAgyBrainOpen(t, map[string][]int{agyTestID: {4242, 5555}}, true)
	n.agyOutside = agyOutsideCache{} // the list's last scan
	if n.agyOutsideReachable(agyTestID) {
		t.Fatal("listed sendable while a second agy has it open")
	}
	_, err := request(t, n, "session.send", map[string]any{"session_id": row, "text": "again", "client_msg_id": "c2"})
	if code, _ := refusalOf(t, err); code != codeAgyInTerminal {
		t.Fatalf("two agy with it open: %v", err)
	}
	if got := calls(); len(got) != 1 {
		t.Fatalf("sent with two agy open: %+v", got)
	}
}

// A held message the manager sends again reaches a terminal agy with a token as the companion's rows answer it:
// unconfirmed when its line was not seen, never sent a second time.
func TestAgyOutsideSendUnseen(t *testing.T) {
	n, row := agyTerminalNode(t)
	calls := fakeAgyTerminal(t, "tok-1", http.StatusOK)
	withAgyBrainOpen(t, map[string][]int{agyTestID: {4242}}, true)
	_, err := request(t, n, proto.MethodSessionSendUnseen, map[string]any{"session_id": row, "text": "held", "client_msg_id": "h1"})
	if code, _ := refusalOf(t, err); code != proto.CodeEchoUnconfirmed {
		t.Fatalf("send_unseen: %v, want %s", err, proto.CodeEchoUnconfirmed)
	}
	if got := calls(); len(got) != 0 {
		t.Fatalf("send_unseen sent %+v", got)
	}
}
