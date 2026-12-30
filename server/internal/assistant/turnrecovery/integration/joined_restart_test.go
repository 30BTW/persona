package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// joinedHub is a recoveryHub whose stopped conversation has a record.
type joinedHub struct {
	*recoveryHub
	items []proto.Item
	lists atomic.Int32 // how often a process looked at the conversations
}

func (h *joinedHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case assistant.DeviceSessionsList:
		h.lists.Add(1)
	case "assistant.execution":
		return json.Marshal(proto.AssistantExecution{State: proto.ExecutionStopped, Source: "native"})
	case assistant.DeviceSessionItems:
		return json.Marshal(map[string]any{"items": h.items, "history": "h1"})
	}
	return h.recoveryHub.DeviceCall(ctx, call)
}

func (h *joinedHub) sendCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.sends)
}

// A message that joined a turn which a passing error then ended is continued once: by the automatic "Continue" of the
// failed turn, not by the restart recovery beside it, and not by nobody (#41397).
func TestJoinedMessageOfABrokenTurnIsContinuedOnceAcrossRestarts(t *testing.T) {
	const words = "stream error: stream ID 7; INTERNAL_ERROR; received from peer"
	for _, tc := range []struct {
		name string
		live bool // the hub saw the turn end before it stopped
	}{{name: "the hub saw the turn end", live: true}, {name: "the hub was down when the turn ended"}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := os.Getenv(dbtest.Env)
			if base == "" {
				t.Skip(dbtest.Env + " not set")
			}
			ctx := t.Context()
			url, drop, err := dbtest.Own(ctx, base)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(drop)
			database, sql, _ := pooltest.OpenObserved(t, url)
			st := repositorystore.New(database)
			seedConfig(t, st, "", true, nil)

			now := time.Now().UTC().Truncate(time.Second)
			sent, failed := now.Add(-4*time.Minute), now.Add(-2*time.Minute)
			hub := &joinedHub{recoveryHub: newRecoveryHub(nil), items: []proto.Item{
				{ID: "u0#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "check the build", ClientMsgID: "first", TS: sent.Add(-time.Minute)},
				{ID: "a0#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "API Error: " + words, IsError: true, TS: failed},
				{ID: "u1#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "and the tests", ClientMsgID: "joined", Queued: true, TS: sent},
			}}
			hub.setSessions("box", proto.Session{MachineID: "box", SessionID: "s1", Title: "s1", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle,
				Launcher: "agy", Agent: "agy", Model: "gemini-pro", TurnError: words, TurnErrorKind: proto.TurnErrorTransient, UpdatedAt: failed})
			if err := database.AdoptConversation(ctx, "box", "s1", "segment-1", "agy", "h1"); err != nil {
				t.Fatal(err)
			}

			// ledger is what the turn ledger says of the joined message, due when the automatic continue is planned.
			ledger := func() (state string) {
				_ = sql.QueryRow(ctx, "SELECT state FROM conversation_turn_executions WHERE client_msg_id='joined'").Scan(&state)
				return state
			}
			due := func() (planned bool) {
				_ = sql.QueryRow(ctx, "SELECT wake_at IS NOT NULL FROM session_work WHERE session_id='s1'").Scan(&planned)
				return planned
			}
			exec := func(q string, args ...any) {
				if _, err := sql.Exec(ctx, q, args...); err != nil {
					t.Fatal(err)
				}
			}
			// run is one hub process: started does something once it runs, and it stops when done.
			run := func(what string, started func(*assistant.Service), done func() bool) {
				svc := newService(t, hub, st)
				if started != nil {
					started(svc)
				}
				serve, stop := context.WithCancel(ctx)
				stopped := make(chan struct{})
				go func() { defer close(stopped); svc.Run(serve) }()
				look, end := time.NewTicker(20*time.Millisecond), time.NewTimer(8*time.Second)
				defer look.Stop()
				defer end.Stop()
				ok := done()
				for late := false; !ok && !late; ok = done() {
					select {
					case <-look.C:
					case <-end.C:
						late = true
					}
				}
				stop()
				<-stopped
				if !ok {
					t.Fatalf("%s: the ledger keeps the message %q, a continue is planned: %v, %d went out: %v", what, ledger(), due(), hub.sendCount(), hub.takeSends())
				}
			}
			settled := func() bool { return ledger() == db.TurnNeedsManual && due() && hub.sendCount() == 0 }

			record := func() {
				if err := database.RecordOwnerTurnInput(ctx, "box", "s1", "joined", 1, nil, nil, nil); err != nil {
					t.Fatal(err)
				}
			}
			if tc.live {
				run("the turn ends", func(svc *assistant.Service) {
					record()
					go svc.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: "s1"})
				}, settled)
			} else {
				record()
			}
			exec("UPDATE conversation_turn_executions SET created_at=$1, updated_at=$1", sent)

			run("the first restart", nil, settled)
			exec("UPDATE session_work SET wake_at = now() - interval '1 second'")
			run("the second restart", nil, func() bool { return hub.sendCount() > 0 && !due() })
			before, quiet := hub.lists.Load(), time.Time{}
			run("the third restart", nil, func() bool {
				if quiet.IsZero() && hub.lists.Load() > before {
					quiet = time.Now().Add(300 * time.Millisecond) // it has started its scan
				}
				return !quiet.IsZero() && time.Now().After(quiet)
			})
			if sends := hub.takeSends(); len(sends) != 1 || !strings.Contains(fmt.Sprint(sends[0]["text"]), "auto-continue") || ledger() != db.TurnNeedsManual {
				t.Errorf("%d messages went out: %v, and the ledger keeps the message %q; want one Continue", len(sends), sends, ledger())
			}
		})
	}
}
