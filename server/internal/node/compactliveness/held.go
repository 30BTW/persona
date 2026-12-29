package compactliveness

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

// ClaudeRecentCompactWindow bounds how recently a native Claude compact_boundary
// skips issuing another redundant /compact.
const ClaudeRecentCompactWindow = 2 * time.Minute

// ErrTurnActive indicates a live turn owns the terminal, so /compact was not
// typed and the held send must wait for the turn to end rather than report a quit.
var ErrTurnActive = errors.New("the Agent is running a turn; the compaction waits for it to end")

// ConfirmedQuitError marks a gone result that passed the live-evidence
// cross-check and debounce, so the send layer may record agent_quit and stop the session.
type ConfirmedQuitError struct{ cause error }

// NewConfirmedQuitError wraps cause as a confirmed terminal quit error.
func NewConfirmedQuitError(cause error) error {
	if cause == nil {
		cause = ErrGone
	}
	return &ConfirmedQuitError{cause: cause}
}

func (e *ConfirmedQuitError) Error() string { return e.cause.Error() }
func (e *ConfirmedQuitError) Unwrap() error { return e.cause }

// IsConfirmedQuit reports whether err represents a debounced confirmed exit.
func IsConfirmedQuit(err error) bool {
	var quitErr *ConfirmedQuitError
	return errors.As(err, &quitErr)
}

// ClassifyError maps a compactLocked error to its send-layer handling class.
func ClassifyError(err error) Class {
	return Classify(errors.Is(err, ErrTurnActive), IsConfirmedQuit(err))
}

// ClaudeRecentlyCompacted reports whether a Claude transcript already recorded
// a native compaction recently or since the held message started waiting.
func ClaudeRecentlyCompacted(path string, heldOff int64, contextCompacted bool, lastCompactAt, now time.Time, window time.Duration) bool {
	compactedSinceHold := false
	if heldOff >= 0 {
		compactedSinceHold, _, _ = Since(path, heldOff)
	}
	return RecentCompaction(contextCompacted, lastCompactAt, now, window, compactedSinceHold)
}

// ClaudeRolloutFresh reports whether a Claude transcript has an open turn with
// recent content activity.
func ClaudeRolloutFresh(claudeTurn, turnClosed bool, contentAt, now time.Time, window time.Duration) bool {
	return claudeTurn && !turnClosed && !contentAt.IsZero() && window > 0 && !now.Before(contentAt) && now.Sub(contentAt) < window
}

// WaitTurnEnd polls probe until the session is idle with no turn collision,
// fails after goneTicks consecutive dead probes, or times out after turnWait.
func WaitTurnEnd(ctx context.Context, poll, turnWait time.Duration, goneTicks int, probe func(context.Context) (busy, live, collision bool)) error {
	if probe == nil {
		return errors.New("turn-end probe unavailable")
	}
	if poll <= 0 {
		poll = 50 * time.Millisecond
	}
	if goneTicks < 1 {
		goneTicks = 1
	}
	ctx, cancel := context.WithTimeout(ctx, turnWait)
	defer cancel()
	tick := time.NewTicker(poll)
	defer tick.Stop()
	missing := 0
	for {
		busy, live, collision := probe(ctx)
		if !live {
			if missing++; missing >= goneTicks {
				return errors.New("the agent stopped before its turn ended")
			}
		} else {
			missing = 0
			if !busy && !collision {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("its turn did not end within %s", turnWait)
		case <-tick.C:
		}
	}
}

// RunHeldSend executes the post-turn compaction and delivery loop: waiting for
// the active turn to finish, running one attempt under the caller's input lock,
// and retrying whenever ErrTurnActive signals a newly started turn.
func RunHeldSend(ctx context.Context, waitTurnEnd func(context.Context) error, attempt func(context.Context) error, onTurnActive func()) error {
	for {
		if err := waitTurnEnd(ctx); err != nil {
			return err
		}
		err := attempt(ctx)
		if !errors.Is(err, ErrTurnActive) {
			return err
		}
		if onTurnActive != nil {
			onTurnActive()
		}
	}
}

// CompactDeliveryEvent constructs the EventCompactDelivery payload for a held
// send outcome (Delivered=true when err is nil, else Delivered=false with Error).
func CompactDeliveryEvent(sessionID, clientMsgID string, err error) nodeproto.CompactDeliveryEvent {
	ev := nodeproto.CompactDeliveryEvent{
		SessionID:   nodeproto.CompactSessionID(sessionID),
		ClientMsgID: nodeproto.CompactClientMsgID(clientMsgID),
		Delivered:   err == nil,
	}
	if err != nil {
		ev.Error = err.Error()
	}
	return ev
}

// SupportsNativeCompaction reports whether runtime auto-compacts context
// natively so a recent compaction skips issuing a redundant /compact.
func SupportsNativeCompaction(runtime string) bool {
	return runtime == "claude"
}

// ProbeRuntimeTurnCollision dispatches runtime-specific screen probing and
// decides whether issuing /compact now would race a live turn.
func ProbeRuntimeTurnCollision(
	ctx context.Context,
	runtime string,
	busy, claudeFresh, codexFresh bool,
	probeClaude func(context.Context) bool,
	probeCodex func(context.Context) (working, compacting bool),
) bool {
	if runtime == "claude" {
		screenWorking := probeClaude != nil && probeClaude(ctx)
		return NewTurnFacts(busy, claudeFresh, screenWorking).Collision()
	}
	screenWorking := false
	if probeCodex != nil {
		working, compacting := probeCodex(ctx)
		screenWorking = working && !compacting
	}
	return NewTurnFacts(busy, codexFresh, screenWorking).Collision()
}

// ObserveRuntimeLiveness constructs a debounced-liveness Observation from the
// runtime-appropriate terminal and rollout probes.
func ObserveRuntimeLiveness(
	ctx context.Context,
	runtime string,
	registered bool,
	probeClaude func(context.Context) (terminal, evidence bool),
	probeCodex func(context.Context) (terminal, evidence bool),
) Observation {
	if registered {
		return NewObservation(true, false, false)
	}
	terminal, evidence := false, false
	if runtime == "claude" {
		if probeClaude != nil {
			terminal, evidence = probeClaude(ctx)
		}
	} else if probeCodex != nil {
		terminal, evidence = probeCodex(ctx)
	}
	return NewObservation(false, terminal, evidence)
}
