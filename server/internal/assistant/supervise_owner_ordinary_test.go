//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestOwnerResultOrdinaryTurnDelivery(t *testing.T) {
	for _, name := range []string{"visible", "conversation source", "input before result", "reason", "note",
		"no reply", "empty reply", "stale reply", "narration", "queued input", "other conversation", "Agent resumed", "owner check"} {
		t.Run(name, func(t *testing.T) {
			s, f, todo, at := ownerDeliveryTask(t, nil)
			input := ownerDeliveryInput(at.Add(time.Second), false)
			items := ownerDeliveryReply(input, input.TS.Add(time.Second))
			fields := map[string]any{"verdict": reviewAccepted}
			accepted, notice := false, false
			switch name {
			case "visible":
				accepted = true
			case "conversation source":
				items[0].Source = &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: todo.Origin}
				accepted = true
			case "input before result":
				items[0].TS = at.Add(-time.Second)
				accepted = true
			case "reason", "note":
				items = items[:1] // Delivery is the notice committed with acceptance in this open ordinary turn.
				fields[name] = investigationAnswer
				accepted, notice = true, true
			case "no reply":
				items = items[:1]
			case "empty reply":
				items[1].Text = "  "
			case "stale reply":
				items = ownerDeliveryReply(ownerDeliveryInput(at.Add(-2*time.Second), false), at.Add(-time.Second))
			case "narration":
				items[1].Narration = true
			case "queued input":
				items[0].Queued = true
			case "other conversation":
				items[0].Source = &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "other"}
				fields["reason"] = investigationAnswer
			case "Agent resumed":
				s.taskWorking(t.Context(), "box", "s1", startRow{})
			case "owner check":
				if _, err := s.runTool(t.Context(), "server", todo.Origin, "task_review", reviewRaw(t, todo.ID, map[string]any{
					"verdict": reviewAccepted, "user_check": true, "note": investigationAnswer,
				})); err != nil {
					t.Fatal(err)
				}
			}
			ownerDeliveryHistory(f, todo.Origin, items...)
			_, err := s.runTool(t.Context(), "server", todo.Origin, "task_review", reviewRaw(t, todo.ID, fields))
			if name == "owner check" {
				if !errors.Is(err, errOwnerResultNeedsReview) || todoNow(s, todo.ID).DoneAt != nil {
					t.Fatalf("visible ordinary reply bypassed the pending owner check: %v", err)
				}
				return
			}
			if !accepted {
				assertOwnerResultRefused(t, s, todo.ID, err)
				return
			}
			if err != nil {
				t.Fatalf("ordinary turn must deliver the result: %v", err)
			}
			assertOwnerResultClosed(t, s, todo.ID, assistantwire.TodoPhaseDone)
			if notice {
				assertOwnerResultNotice(t, s, todo, at)
			}
		})
	}
}
