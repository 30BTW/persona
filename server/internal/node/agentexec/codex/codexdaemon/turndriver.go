package codexdaemon

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ErrNoTurn refuses an interrupt of a thread that runs no turn. Nothing was sent.
var ErrNoTurn error = &rpc.Error{Code: "codex_read_only", Message: "没有可停止的已观察轮次", Data: json.RawMessage(`{"delivered":"none"}`)} // i18n-ignore

// TurnConn is what a TurnDriver needs of its app-server connection.
type TurnConn interface {
	// SeenTurn is the turn the connection saw begin in thread and has not seen end, "" when there is none.
	SeenTurn(thread string) string
	// ReadTurn asks the app-server which turn runs in thread, "" when none does or it does not answer.
	ReadTurn(ctx context.Context, thread string) string
	// BeginTurn marks thread as starting a turn of Persona's, and returns what the turn takes along. ctx is the
	// sender's: a plan it carries is checked a last time together with the mark, and an error leaves the thread unmarked.
	// The turn is asked for right after.
	BeginTurn(ctx context.Context, session, thread string) (TurnSettings, error)
	// Call sends one request. Its error is the app-server's or the connection's own.
	Call(ctx context.Context, method string, params, reply any) error
}

// TurnDriver sends to the threads of one app-server connection and stops their turns. The connection holds it for as
// long as it lives. It takes no lock. A binding's session is the thread's id on the app-server.
type TurnDriver struct{ conn TurnConn }

var _ agentexec.Interrupter = TurnDriver{}

// NewTurnDriver builds the driver of conn.
func NewTurnDriver(conn TurnConn) TurnDriver { return TurnDriver{conn: conn} }

// Interrupt implements agentexec.Interrupter. Codex answers that it took the request, not that the turn ended.
func (d TurnDriver) Interrupt(ctx context.Context, b agentexec.Binding, _ agentexec.InterruptRequest) (agentexec.InterruptOutcome, error) {
	params := struct {
		ThreadID string `json:"threadId"`
		TurnID   string `json:"turnId"`
	}{ThreadID: string(b.SessionID)}
	if params.TurnID = d.conn.SeenTurn(params.ThreadID); params.TurnID == "" {
		params.TurnID = d.conn.ReadTurn(ctx, params.ThreadID) // one that already ran when Persona joined
	}
	if params.TurnID == "" {
		return 0, ErrNoTurn
	}
	if err := d.conn.Call(ctx, "turn/interrupt", params, nil); err != nil {
		return 0, err
	}
	return agentexec.InterruptRequested, nil
}

// StopSoon interrupts the turn of a thread that is about to be quit, within 2 seconds, and gives the turn half a second
// to end. It reports whether the app-server took the interrupt.
func (d TurnDriver) StopSoon(ctx context.Context, thread string) bool {
	limited, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, err := d.Interrupt(limited, agentexec.SessionBinding(thread), agentexec.InterruptRequest{}); err != nil {
		return false
	}
	for deadline := time.Now().Add(500 * time.Millisecond); time.Now().Before(deadline) && ctx.Err() == nil; {
		if d.conn.SeenTurn(thread) == "" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	return true
}
