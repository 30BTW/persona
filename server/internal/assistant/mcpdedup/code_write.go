package mcpdedup

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type codeWriteKey struct{}

type codeWrite struct {
	flight *flight
	opID   string
	hash   string
}

func (r Request) ValidCodeWrite() bool {
	_, err := hex.DecodeString(r.codeWriteHash)
	return len(r.codeWriteHash) == 16 && err == nil && strings.TrimSpace(r.opID) != "" &&
		r.assistant && !r.guest && !r.visibilityUnattributed && r.sessionID != ""
}

// RunCodeWrite serializes Code Mode operations in the manager. The script may
// return an approval receipt while the original tool still owns its operation.
func (d *Deduper) RunCodeWrite(ctx, lifetime context.Context, machine string, req Request, run func(context.Context) Outcome) Outcome {
	w, ok := ctx.Value(codeWriteKey{}).(codeWrite)
	if !ok {
		return run(ctx)
	}
	if req.name == "owner_action_prepare" {
		var status struct {
			PlanID string `json:"plan_id"`
		}
		if json.Unmarshal(req.args, &status) == nil && status.PlanID != "" {
			return run(ctx)
		}
	}
	if !d.codeWrite.CompareAndSwap(false, true) {
		return Done(proto.ErrorResult("write_in_progress", "Another Code Mode write is still in progress.", 0))
	}
	defer d.codeWrite.Store(false)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(lifetime, cancel)
	defer stop()
	if lifetime.Err() != nil {
		return Uncertain(proto.ToolResult{}, lifetime.Err())
	}
	d.logf("code mode write script=%s op=%s caller=%s/%s tool=%s", w.hash, w.opID, machine, req.SessionID(), req.Name())
	out := run(ctx)
	// A Code Mode write remains spent after any terminal result. In particular,
	// unanswered and nominal transport failures must never release this op_id.
	out.retryable = false
	return out
}

func CodeWriteHash(ctx context.Context) string {
	w, _ := ctx.Value(codeWriteKey{}).(codeWrite)
	return w.hash
}

// StartCodeApproval checks card admission before any card can be published.
// After a receipt has been sent, the original operation can finish with that
// answer, but needs a fresh explicit call to request a different approval.
func StartCodeApproval(ctx context.Context) error {
	w, ok := ctx.Value(codeWriteKey{}).(codeWrite)
	if !ok {
		return nil
	}
	w.flight.mu.Lock()
	defer w.flight.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if w.flight.approvalStarted {
		return errors.New("the Code Mode write requires an additional approval; execution stopped")
	}
	w.flight.approvalStarted = true
	return nil
}

// ReportCodeApproval runs only once the original card has been registered and
// announced. Waiters can now leave while the normal tool owns the same card.
func ReportCodeApproval(ctx context.Context, ix proto.Interaction) {
	w, ok := ctx.Value(codeWriteKey{}).(codeWrite)
	if !ok {
		return
	}
	w.flight.mu.Lock()
	defer w.flight.mu.Unlock()
	if ctx.Err() != nil || w.flight.receipt.PendingApproval != nil {
		return
	}
	res := proto.TextResult("Approval is pending.", false)
	res.PendingApproval = &proto.MCPApprovalReceipt{
		ApprovalID: wireids.InteractionID(ix.ID), OpID: proto.MCPCallOpID(w.opID), PlanID: proto.OwnerActionBatchID(ix.ApprovalBatchID),
	}
	w.flight.receipt = res
	close(w.flight.approval)
}
