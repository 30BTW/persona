package codereview

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// editManual changes exactly one persisted attempt. Binding also requires the
// current, open round. A late receipt can only settle its own history entry.
type editManual func(context.Context, string, bool, func(*assistantwire.ManualRework, *assistantwire.ReworkState, string, int) bool) error

type manualWriteKey struct{}

// MarkReworkWrite marks the first transport call carrying the instructions.
// Target registration, device lookup and a promptless resume cannot deliver them.
func MarkReworkWrite(ctx context.Context) {
	if attempted, ok := ctx.Value(manualWriteKey{}).(*bool); ok {
		*attempted = true
	}
}

// DeliverManual records uncertainty before any possible write. Only a definite
// refusal issues a fresh retry key, so replaying an old retry cannot send twice.
func DeliverManual(ctx context.Context, token, next string, edit editManual, send func(context.Context) (string, error), unknown func(error) bool, logf func(string, ...any)) (string, string, error) {
	var retryKey string
	var machine, session string
	ctx = WithReworkTargetBound(ctx, func(ctx context.Context, m, s string) error {
		machine, session = m, s
		return edit(ctx, token, true, func(d *assistantwire.ManualRework, a *assistantwire.ReworkState, id string, round int) bool {
			if a != nil && !BeginManualReworkDispatch(a, time.Now().UTC(), id, round, token, m, s) {
				return false
			}
			d.State, d.Machine, d.Session, d.Reason = assistantwire.ReworkUnknown, m, s, ""
			return true
		})
	})
	finish := func(state assistantwire.ReworkDeliveryState, reason string) {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		err := edit(c, token, false, func(d *assistantwire.ManualRework, a *assistantwire.ReworkState, id string, round int) bool {
			d.State, d.Reason = state, textfmt.Clip(reason, 512)
			if state == assistantwire.ReworkNotSent {
				d.Attempt = next
			}
			if a != nil {
				if state == assistantwire.ReworkSent {
					ConfirmReworkDispatch(a, time.Now().UTC(), token, id, round, machine, session)
				} else if state == assistantwire.ReworkNotSent {
					CancelReworkDispatchAttempt(a, token, id, round, machine, session)
				}
			}
			return true
		})
		if err != nil {
			logf("saving rework receipt: %v", err)
		} else if state == assistantwire.ReworkNotSent && ctx.Err() == nil {
			retryKey = next
		}
	}
	confirmed := false
	ctx = WithReworkDelivered(ctx, func(context.Context, proto.Session) { confirmed = true; finish(assistantwire.ReworkSent, "") })
	var attempted bool
	receipt, err := send(context.WithValue(ctx, manualWriteKey{}, &attempted))
	if !confirmed && err != nil {
		state := assistantwire.ReworkNotSent
		if !attempted {
			err = rpc.NotSent(err)
		} else if unknown(err) {
			state = assistantwire.ReworkUnknown
		}
		finish(state, err.Error())
	}
	return receipt, retryKey, err
}

// ClaimManual consumes the single-use retry key before releasing the review
// turn. A crash from here until the receipt is conservatively unknown.
func ClaimManual(ctx context.Context, key, token string, edit editManual) error {
	return edit(ctx, key, true, func(d *assistantwire.ManualRework, _ *assistantwire.ReworkState, _ string, _ int) bool {
		if d.State != assistantwire.ReworkNotSent {
			return false
		}
		*d = assistantwire.ManualRework{State: assistantwire.ReworkUnknown, Attempt: token}
		return true
	})
}

// RoutedManual leaves receipt tracking to the escalation path.
func RoutedManual(ctx context.Context, token string, edit editManual) error {
	return edit(ctx, token, false, func(d *assistantwire.ManualRework, _ *assistantwire.ReworkState, _ string, _ int) bool {
		*d = assistantwire.ManualRework{}
		return true
	})
}

// ResumeWait bounds a resume without a compaction, which can take minutes.
const ResumeWait = 5 * time.Minute

// ResumeContext keeps the task cancellation guard on a manual rework even
// across a two-step resume and send. Other resumes keep their own timeout.
func ResumeContext(ctx context.Context, wait time.Duration) (context.Context, context.CancelFunc) {
	if ctx.Value(reworkTargetBoundKey{}) == nil {
		ctx = context.WithoutCancel(ctx)
	}
	return context.WithTimeout(ctx, wait)
}
