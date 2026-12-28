package startops

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const lateReceiptWait = time.Minute

type lateReceiptKey struct{}

// ConversationContext keeps the original start budget. Only a single-dispatch
// start can be settled automatically. A task opens an empty session first and
// its explicit retry can still have to send the instruction.
func ConversationContext(parent context.Context, task bool) (context.Context, context.CancelFunc) {
	if !task && assistantwire.WaitsForStartReceipt(parent) {
		parent = context.WithValue(parent, lateReceiptKey{}, true)
	}
	return context.WithTimeout(parent, DefaultExecTimeout)
}

// lateReceipt runs inside the original flight, before its single finish write.
// Only a bound dispatch can have an answer on the node. Ask about it while the
// node explicitly reports pending. Never claim again or submit another input.
func lateReceipt(ctx context.Context, st Store, id proto.StartOpID, caller, digest string, original Outcome, reconcile reconcileFunc) Outcome {
	check, cancel := context.WithTimeout(context.WithoutCancel(ctx), lateReceiptWait)
	defer cancel()
	op, err := st.AssistantStartOp(check, id)
	if err != nil || op == nil || !isUnfinished(*op) || op.OpID != id ||
		op.Caller != caller || op.Digest != digest || op.TargetMachineID == "" {
		return original
	}
	for delay := time.Second; check.Err() == nil; delay = min(2*delay, 8*time.Second) {
		out, ok := reconcile(check, op.TargetMachineID)
		if !ok {
			break
		}
		if out.disposition == dispositionDone {
			return out
		}
		if out.disposition != dispositionUnknown || out.status != 0 {
			break
		}
		select {
		case <-check.Done():
			return original
		case <-time.After(delay):
		}
	}
	return original
}
