package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestAgentWaitWakeRefusedThenConfirmed(t *testing.T) {
	for _, outcome := range []string{"hit", "timeout"} {
		t.Run(outcome, func(t *testing.T) {
			b := platformtest.NewBase(t)
			target := proto.Session{MachineID: "box", SessionID: "worker", Status: proto.StatusDone}
			id, text := "wait-until:original", "wait ended: "+outcome
			blocked, queued, delivered := true, false, false
			var ids []string
			b.HandleCalls(func(_ context.Context, machine, method string, params any) (any, error) {
				p := params.(map[string]any)
				if machine != "box" || p["session_id"] != "worker" {
					t.Fatalf("wrong target: %s %v", machine, p)
				}
				switch method {
				case "session.items":
					items := []proto.Item{{Role: "user", ClientMsgID: "another-message"}}
					if queued {
						items = append(items, proto.Item{Role: "user", ClientMsgID: id, Queued: true})
					}
					if delivered {
						items = append(items, proto.Item{Role: "user", ClientMsgID: id})
					}
					return map[string]any{"items": items}, nil
				case "session.send":
					if p["text"] != text {
						t.Fatalf("wake changed: %v", p)
					}
					ids = append(ids, p["client_msg_id"].(string))
					if blocked {
						return nil, &rpc.Error{Code: "dialog_open", Message: "picker", Data: json.RawMessage(`{"delivered":"none","dialog":"Approaching rate limits"}`)}
					}
					queued = true
					return map[string]any{"ok": true, "queued": true}, nil
				default:
					t.Fatalf("unexpected call: %s", method)
				}
				return nil, nil
			})
			for i := 0; i < 2; i++ {
				err := SendAgentWaitWake(t.Context(), b, target, id, text, i > 0)
				var re *rpc.Error
				if !errors.As(err, &re) || re.Code != "dialog_open" {
					t.Fatalf("lost refusal: %v", err)
				}
			}
			blocked = false
			if SendAgentWaitWake(t.Context(), b, target, id, text, true) == nil {
				t.Fatal("queued is not delivered")
			}
			if SendAgentWaitWake(t.Context(), b, target, id, text, true) == nil || len(ids) != 3 {
				t.Fatal("resent a queued wake")
			}
			delivered = true
			for i := 0; i < 2; i++ {
				if err := SendAgentWaitWake(t.Context(), b, target, id, text, true); err != nil {
					t.Fatal(err)
				}
			}
			if !slices.Equal(ids, []string{id, id, id}) {
				t.Fatalf("changed IDs or repeated delivery: %v", ids)
			}
		})
	}
}
