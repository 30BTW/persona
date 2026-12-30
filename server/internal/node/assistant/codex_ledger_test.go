package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

type ledgerInput struct{ bytes.Buffer }

func (*ledgerInput) Close() error { return nil }

func ledgerConn(stdin *ledgerInput) *CodexConn {
	p := NewProcess(agentexec.ProcessStart{Agent: "codex", Stdin: stdin}, agentexec.ProcessRun{}, modelswitch.Execution{}, nil)
	return NewCodexConn(p, agentexec.CodexLink{}, nil)
}

func TestCodexLedgerSettlesOnlyWrittenAnswers(t *testing.T) {
	stdin := &ledgerInput{}
	c, before := ledgerConn(stdin), time.Now()
	c.Receive(agentexec.CodexMessage{ID: agentexec.CodexRequestID(`"b"`), Method: "item/commandExecution/requestApproval"})
	c.Receive(agentexec.CodexMessage{ID: agentexec.CodexRequestID(`7`), Method: "item/fileChange/requestApproval"})

	// A request of the node's own with the same id is not an answer.
	if err := c.Send(map[string]any{"jsonrpc": "2.0", "id": 7, "method": "turn/start", "params": map[string]any{}}); err != nil {
		t.Fatal(err)
	}
	if got := len(c.Unanswered()); got != 2 {
		t.Fatalf("unanswered after a request = %d, want 2", got)
	}
	if err := c.Reply(json.RawMessage(`7`), map[string]any{"decision": "accept"}); err != nil {
		t.Fatal(err)
	}
	left := c.Unanswered()
	if len(left) != 1 || string(left[0].ID) != `"b"` || !left[0].ExpiresAt.After(before) {
		t.Fatalf("unanswered after the answer = %+v, want only \"b\" with its expiry", left)
	}
	if !strings.Contains(stdin.String(), `"result":{"decision":"accept"}`) {
		t.Fatalf("the answer was not written: %q", stdin.String())
	}
	left[0].ID[1] = 'x' // the caller's copy
	if got := c.Unanswered(); string(got[0].ID) != `"b"` {
		t.Fatalf("a caller changed the ledger: %s", got[0].ID)
	}
	c.ReplyError(json.RawMessage(`"b"`), -32601, "refused")
	if got := c.Unanswered(); len(got) != 0 {
		t.Fatalf("unanswered after the error answer = %+v, want none", got)
	}
}

func TestCodexLedgerEndsWithItsConnection(t *testing.T) {
	for name, end := range map[string]func(*CodexConn){"exit": (*CodexConn).Exited, "handover": (*CodexConn).HandedOver} {
		t.Run(name, func(t *testing.T) {
			c := ledgerConn(&ledgerInput{})
			t.Cleanup(c.Exited)
			ask := agentexec.CodexAsk{ID: agentexec.CodexRequestID(`1`), Method: "item/fileChange/requestApproval", ExpiresAt: time.Now().Add(time.Hour)}
			c.AskAgain(ask, func(context.Context) {}, func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			})
			if got := c.Unanswered(); len(got) != 1 || !got[0].ExpiresAt.Equal(ask.ExpiresAt) {
				t.Fatalf("unanswered = %+v, want the request with its original expiry", got)
			}
			end(c)
			c.Receive(agentexec.CodexMessage{ID: agentexec.CodexRequestID(`2`), Method: "item/fileChange/requestApproval"})
			if got := c.Unanswered(); len(got) != 0 {
				t.Fatalf("unanswered after the %s = %+v, want none", name, got)
			}
		})
	}
}

// What waits for an answer goes with its turn: the next node process does not put it to the user again, and a late answer
// is not written.
func TestAnEndedTurnTakesItsRequestsAlong(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stdin := &ledgerInput{}
		c := ledgerConn(stdin)
		replayed, put := make(chan struct{}), make(chan string, 2)
		for id, turn := range map[string]string{"1": "turn-1", "2": "turn-2"} {
			c.AskAgain(agentexec.CodexAsk{ID: agentexec.CodexRequestID(id), Method: turn, Params: agentexec.CodexPayload(`{"turnId":"` + turn + `"}`), ExpiresAt: time.Now().Add(time.Hour)},
				func(context.Context) { <-replayed }, func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
					put <- method
					<-ctx.Done()
					return nil, ctx.Err()
				})
		}
		synctest.Wait() // both hold their question back until the replay is through
		c.Receive(agentexec.CodexMessage{Method: "turn/completed", Params: agentexec.CodexPayload(`{"turn":{"id":"turn-1"}}`)})
		close(replayed)
		synctest.Wait()
		if first := <-put; first != "turn-2" || len(put) != 0 {
			t.Fatalf("asked first for %s, and %d more: want only the turn that goes on", first, len(put))
		}
		if err := c.Reply(json.RawMessage(`1`), "accept"); err != nil || stdin.Len() != 0 {
			t.Fatalf("a late answer was written: %q (%v)", stdin.String(), err)
		}
		if left := c.Unanswered(); len(left) != 1 || string(left[0].ID) != "2" {
			t.Fatalf("unanswered = %+v, want the one of the turn that goes on", left)
		}
		c.Exited()
	})
}

func TestCodexModelListsAreTheConnectionsOwn(t *testing.T) {
	c := ledgerConn(&ledgerInput{})
	given := map[string]agentexec.CodexModelEfforts{"m": {Levels: []string{"low", "high"}, Tiers: []proto.ServiceTier{{ID: "fast"}}}}
	c.ModelsListed(given)
	given["m"].Levels[0], given["m"].Tiers[0].ID = "x", "x"
	_, _, _, got, _ := c.Speed("m", "")
	_, _, _, tiers := c.SpeedChoice("", "m")
	if got.Levels[0] != "low" || got.Tiers[0].ID != "fast" || tiers[0].ID != "fast" {
		t.Fatalf("the giver changed the lists: %+v %+v", got, tiers)
	}
	got.Levels[0], got.Tiers[0].ID, tiers[0].ID = "x", "x", "x"
	if _, _, _, again, _ := c.Speed("m", ""); again.Levels[0] != "low" || again.Tiers[0].ID != "fast" {
		t.Fatalf("a caller changed the lists: %+v", again)
	}
}
