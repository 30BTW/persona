package mcpdedup

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodeWriteApprovalReceiptKeepsOneFlight(t *testing.T) {
	d := New()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	req := NewRequest("session", "op-1", "task_update", json.RawMessage(`{"id":"todo_1","notes":"updated"}`)).WithAssistant(true)
	req.codeWriteHash = "1234567890abcdef"
	approve := make(chan struct{})
	advanced := make(chan error, 1)
	run := func(ctx context.Context) Outcome {
		return d.RunCodeWrite(ctx, t.Context(), "machine", req, func(ctx context.Context) Outcome {
			if err := StartCodeApproval(ctx); err != nil {
				return Uncertain(proto.ToolResult{}, err)
			}
			ReportCodeApproval(ctx, proto.Interaction{ID: "ix_one"})
			select {
			case <-approve:
				advanced <- StartCodeApproval(ctx)
				return Done(proto.TextResult("updated", false))
			case <-ctx.Done():
				return Uncertain(proto.ToolResult{}, ctx.Err())
			}
		})
	}
	first, err := d.Do(ctx, nil, "machine", req, run)
	if err != nil || first.PendingApproval == nil || first.PendingApproval.ApprovalID != "ix_one" || string(first.PendingApproval.OpID) != req.opID {
		t.Fatalf("first receipt = %+v, err=%v", first, err)
	}
	replay, err := d.Do(ctx, nil, "machine", req, func(context.Context) Outcome {
		panic("replay must not execute")
	})
	if err != nil || replay.PendingApproval == nil || *replay.PendingApproval != *first.PendingApproval {
		t.Fatalf("replay = %+v, err=%v", replay, err)
	}
	second := req
	second.opID = "op-2"
	refused, err := d.Do(ctx, nil, "machine", second, func(ctx context.Context) Outcome {
		return d.RunCodeWrite(ctx, t.Context(), "machine", second, func(context.Context) Outcome {
			panic("concurrent write must not execute")
		})
	})
	if err != nil || refused.ErrorKind != "write_in_progress" {
		t.Fatalf("concurrent write = %+v, err=%v", refused, err)
	}
	close(approve)
	select {
	case err := <-advanced:
		if err == nil {
			t.Fatal("a second approval passed admission")
		}
	case <-ctx.Done():
		t.Fatal("the original operation stopped when the tool caller returned")
	}
	waitUntil(t, "final MCP receipt", func() bool {
		res, err := d.Do(ctx, nil, "machine", req, func(context.Context) Outcome { panic("write re-executed") })
		return err == nil && res.PendingApproval == nil && len(res.Content) == 1 && res.Content[0].Text == "updated"
	})
}
