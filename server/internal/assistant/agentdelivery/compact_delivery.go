package agentdelivery

import (
	"cmp"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

const compactFailureCap = 128

// ParseCompactDeliveryEvent decodes a node's session.compact_delivery payload.
func ParseCompactDeliveryEvent(params json.RawMessage) (nodeproto.CompactDeliveryEvent, bool) {
	var ev nodeproto.CompactDeliveryEvent
	if json.Unmarshal(params, &ev) != nil || ev.SessionID == "" {
		return nodeproto.CompactDeliveryEvent{}, false
	}
	return ev, true
}

// CompactDeliveryFailureDetail formats a user/supervisor-readable failure detail
// for a failed held compaction/delivery event.
func CompactDeliveryFailureDetail(errText string) string {
	if errText != "" {
		return fmt.Sprintf("Held message compaction/delivery failed: %s", errText)
	}
	return "Held message compaction/delivery failed."
}

// CompactDeliveryFailureKey builds the deduplication signal key for a failed
// compact delivery event.
func CompactDeliveryFailureKey(clientMsgID, sessionID string) string {
	return "compact-delivery-failed:" + cmp.Or(clientMsgID, sessionID)
}

// HandoffSendReceipt formats the agent_send tool receipt for an accepted handoff,
// covering immediate delivery as well as queued and post-turn compaction holds.
func HandoffSendReceipt(handoffID, origin, targetTitle, agentLabel string, queued, compactAfterTurn bool) string {
	if compactAfterTurn {
		return fmt.Sprintf("Handoff %s queued for %s (%s is mid-turn with nearly full context; it will compact after the turn and then deliver to %s).",
			handoffID, origin, agentLabel, targetTitle)
	}
	if queued {
		return fmt.Sprintf("Handoff %s queued for %s (%s is mid-turn and will read it once its current work ends).",
			handoffID, origin, agentLabel)
	}
	return fmt.Sprintf("Handoff %s confirmed for %s. It is waiting for %s to report the result.",
		handoffID, origin, targetTitle)
}

type compactFailureKey struct {
	machine     string
	session     string
	clientMsgID string
}

// CompactDeliveryBook remembers early EventCompactDelivery failures that arrive
// before sendTaskHandoff finishes parking the originating task's handoff ledger.
type CompactDeliveryBook struct {
	mu    sync.Mutex
	order []compactFailureKey
	items map[compactFailureKey]string
}

// Remember records a compact-delivery failure for (machine, session, clientMsgID).
func (b *CompactDeliveryBook) Remember(machine, session, clientMsgID, detail string) {
	if b == nil || clientMsgID == "" {
		return
	}
	key := compactFailureKey{machine: machine, session: session, clientMsgID: clientMsgID}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.items == nil {
		b.items = make(map[compactFailureKey]string)
	}
	if _, exists := b.items[key]; !exists {
		if len(b.order) >= compactFailureCap {
			delete(b.items, b.order[0])
			b.order = b.order[1:]
		}
		b.order = append(b.order, key)
	}
	b.items[key] = detail
}

// Take pops a previously remembered compact-delivery failure, if any.
func (b *CompactDeliveryBook) Take(machine, session, clientMsgID string) (string, bool) {
	if b == nil || clientMsgID == "" {
		return "", false
	}
	key := compactFailureKey{machine: machine, session: session, clientMsgID: clientMsgID}
	b.mu.Lock()
	defer b.mu.Unlock()
	detail, ok := b.items[key]
	if ok {
		delete(b.items, key)
	}
	return detail, ok
}
