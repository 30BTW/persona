package cardledger

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

type AttemptWriter interface {
	AppendInteractionAttempt(context.Context, string, assistantwire.CardAttempt) error
}

// Attempt records dispatch separately from aggregate settlement. A device selection
// provides no evidence that the transport accepted it or the user saw the card.
func Attempt(ctx context.Context, writer AttemptWriter, key, channel string, res assistantwire.NotifyResult, err error) error {
	if writer == nil || key == "" {
		return nil
	}
	a := assistantwire.CardAttempt{At: time.Now().UTC(), Channel: channel, Kept: res.Kept}
	if res.Devices != nil {
		a.Devices = *res.Devices
	}
	switch {
	case err != nil:
		a.Status, a.ErrorCode = "failed", "dispatch_failed"
		if errors.Is(err, context.DeadlineExceeded) {
			a.Status, a.ErrorCode = "unknown", "timeout"
		} else if errors.Is(err, context.Canceled) {
			a.Status, a.ErrorCode = "unknown", "canceled"
		}
	case res.Queued:
		a.Status = "queued"
	case res.Unknown:
		a.Status, a.ErrorCode = "unknown", "unconfirmed"
	case res.Held:
		a.Status, a.ErrorCode = "held", reasonCode(res.Reason, "policy")
	case a.Devices > 0:
		a.Status = "dispatched"
	case a.Kept > 0:
		a.Status = "buffered"
	case res.Reason != "" || res.Devices != nil:
		a.Status, a.ErrorCode = "dropped", reasonCode(res.Reason, "no_route")
	default:
		a.Status, a.ErrorCode = "unknown", "unconfirmed"
	}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return writer.AppendInteractionAttempt(write, key, a)
}

// Never copy arbitrary RPC errors, grading text or future reason strings.
func reasonCode(reason, fallback string) string {
	switch reason {
	case "secret_batch", "burst_cap", "dedup", "muted", "no_device", "filtered", "stale", "refused":
		return reason
	}
	return fallback
}

// Dispatch never retries the push itself on an audit write failure.
func Dispatch(ctx context.Context, writer AttemptWriter, key string, res assistantwire.NotifyResult, err error, logf func(string, ...any)) {
	if Attempt(ctx, writer, key, "hub", res, err) != nil && logf != nil {
		logf("outbox: could not save interaction attempt")
	}
}
