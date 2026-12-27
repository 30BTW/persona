// Package botguard provides inbound delayed-recall verification, bounded Contact
// display-name caching, and message idempotency keys for the extension manager's bot transport.
//
//persona:layer application
package botguard

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
)

const (
	// LateRecallThreshold is the minimum message age before inbound dispatch verifies whether a
	// redelivered message was already recalled or deleted while the hub was disconnected or restarting.
	LateRecallThreshold = 60 * time.Second
	// DefaultLateRecallTimeout bounds the single message-existence check for late redeliveries.
	DefaultLateRecallTimeout = 5 * time.Second
)

// MessageReader reads a single message's items from the open platform.
type MessageReader interface {
	Message(ctx context.Context, messageID string) ([]botcard.Item, error)
}

// LateMessageRecalled verifies a delayed (>60s) inbound message against the open platform so a
// message recalled during a disconnect or restart never wakes the assistant. Real-time messages
// (<=60s or zero timestamp) incur zero API calls. Any non-recall failure (timeout, network error,
// 5xx, missing read permission, empty items) fails open so live messages are never dropped.
func LateMessageRecalled(baseCtx context.Context, client MessageReader, ev botcard.MessageEvent, now time.Time, timeout time.Duration, logf func(string, ...any)) bool {
	msgID := ev.Message.MessageID
	if client == nil || msgID == "" {
		return false
	}
	at := ev.At()
	if at.IsZero() || now.Sub(at) <= LateRecallThreshold {
		return false
	}
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	if timeout <= 0 {
		timeout = DefaultLateRecallTimeout
	}
	checkCtx, cancel := context.WithTimeout(baseCtx, timeout)
	defer cancel()
	items, err := client.Message(checkCtx, msgID)
	if err != nil {
		if botcard.MessageGone(err) {
			if logf != nil {
				logf("bots: dropping late recalled message %s (age=%s, code=%d)", msgID, now.Sub(at).Round(time.Second), botcard.ErrorCode(err))
			}
			return true
		}
		if logf != nil {
			logf("bots: late recall check for %s failed open (age=%s): %v", msgID, now.Sub(at).Round(time.Second), err)
		}
		return false
	}
	for _, it := range items {
		if (it.MessageID == msgID || (it.MessageID == "" && len(items) == 1)) && it.Deleted {
			if logf != nil {
				logf("bots: dropping late deleted message %s (age=%s)", msgID, now.Sub(at).Round(time.Second))
			}
			return true
		}
	}
	return false
}

// VerifyInboundGate runs the delayed (>60s) recall check outside any lock and then atomically commits
// the decision through commit under the caller's lock:
//   - when apiRecalled is true, commit marks any pending record canceled and returns false (drop);
//   - when apiRecalled is false (real-time, live item, or fail-open error), commit rechecks live
//     cancellation and identity validity so a recall arriving while the API call was in flight
//     blocks both assistant handoff and hub-side slash commands (such as /topics off).
//
// Returns true iff the message remains live and may proceed.
func VerifyInboundGate(
	baseCtx context.Context,
	client MessageReader,
	ev botcard.MessageEvent,
	now time.Time,
	timeout time.Duration,
	logf func(string, ...any),
	commit func(apiRecalled bool) (proceed bool),
) bool {
	apiRecalled := LateMessageRecalled(baseCtx, client, ev, now, timeout, logf)
	if commit == nil {
		return !apiRecalled
	}
	return commit(apiRecalled)
}
