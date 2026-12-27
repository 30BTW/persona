package codexdaemon_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
)

// turnConn is a connection that has seen one turn, or whose app-server runs one it has not seen.
type turnConn struct {
	seen, runs string
	fails      error
	did        []string
}

func (c *turnConn) SeenTurn(string) string { return c.seen }

func (c *turnConn) ReadTurn(_ context.Context, thread string) string {
	c.did = append(c.did, "read "+thread)
	return c.runs
}

func (c *turnConn) Call(_ context.Context, method string, params, _ any) error {
	b, _ := json.Marshal(params)
	c.did = append(c.did, method+" "+string(b))
	return c.fails
}

func (c *turnConn) BeginTurn(context.Context, string, string) (codexdaemon.TurnSettings, error) {
	c.did = append(c.did, "begin")
	return codexdaemon.TurnSettings{}, nil
}

func TestTurnDriverInterrupt(t *testing.T) {
	refused := errors.New("no such turn")
	for _, c := range []struct {
		name string
		conn turnConn
		want agentexec.InterruptOutcome
		err  error
		did  []string
	}{
		{"a turn it saw begin", turnConn{seen: "t1", runs: "t2"}, agentexec.InterruptRequested, nil, []string{`turn/interrupt {"threadId":"a","turnId":"t1"}`}},
		{"a turn from before it joined", turnConn{runs: "t2"}, agentexec.InterruptRequested, nil, []string{"read a", `turn/interrupt {"threadId":"a","turnId":"t2"}`}},
		{"no turn", turnConn{}, 0, codexdaemon.ErrNoTurn, []string{"read a"}},
		{"refused", turnConn{seen: "t1", fails: refused}, 0, refused, []string{`turn/interrupt {"threadId":"a","turnId":"t1"}`}},
	} {
		got, err := codexdaemon.NewTurnDriver(&c.conn).Interrupt(t.Context(), agentexec.Binding{SessionID: "a"}, agentexec.InterruptRequest{Interactive: true, Source: "who", Reason: "why"})
		if got != c.want || err != c.err || !slices.Equal(c.conn.did, c.did) {
			t.Errorf("%s: outcome %v, error %v after %v; want %v, %v after %v", c.name, got, err, c.conn.did, c.want, c.err, c.did)
		}
	}
}
