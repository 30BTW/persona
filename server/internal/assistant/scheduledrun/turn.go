package scheduledrun

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedulewatch"
	"github.com/nwverse/persona/server/internal/proto"
)

// Baseline is the transcript position captured before a scheduled send. Its zero value asks the watcher to take a
// baseline when it starts, as a rebuilt watch must.
type Baseline struct {
	lastItemID string
	ok         bool
	set        bool
}

// NewBaseline captures the newest transcript item before a send.
func NewBaseline(lastItemID string, ok bool) Baseline {
	return Baseline{lastItemID: lastItemID, ok: ok, set: true}
}

// NewConversationBaseline is the empty transcript position of a newly created conversation.
func NewConversationBaseline() Baseline { return Baseline{ok: true, set: true} }

// TransientWake is the durable wake evidence that can keep a scheduled turn watching through transient recovery.
type TransientWake struct {
	at        *time.Time
	on        string
	retiredAt time.Time
}

// NewTransientWake projects the wake fields relevant to scheduled turn watching.
func NewTransientWake(at *time.Time, on string, retiredAt time.Time) TransientWake {
	return TransientWake{at: at, on: on, retiredAt: retiredAt}
}

// TransientRetryPending reports whether conversation recovery, rather than the scheduled prompt, owns the next turn.
func TransientRetryPending(c proto.Session, transient, transientOn, workExists bool, wake TransientWake) bool {
	if c.Status == proto.StatusOffline || !c.Assistant || !transient || !transientOn {
		return false
	}
	return !workExists || wake.at != nil && wake.on == proto.WaitTransient && wake.retiredAt.IsZero()
}

// TurnHost supplies the node and in-conversation recovery evidence needed by the turn watcher.
type TurnHost interface {
	LastItem(ctx context.Context, machine, sid string) (proto.Item, bool)
	Session(ctx context.Context, machine, sid string) (proto.Session, bool)
	MidTurnTail(ctx context.Context, machine, sid string) ([]proto.Item, bool)
	TransientRetryPending(ctx context.Context, machine, sid string, c proto.Session) bool
}

// TurnWatcher waits for one scheduled turn without owning its persistence or notification effects.
type TurnWatcher struct {
	host             TurnHost
	poll             time.Duration
	rebuilt          bool
	baseline         Baseline
	turnDurationKind string
}

// NewTurnWatcher builds a watcher for one node conversation.
func NewTurnWatcher(host TurnHost, poll time.Duration, rebuilt bool, baseline Baseline, turnDurationKind string) TurnWatcher {
	return TurnWatcher{host: host, poll: poll, rebuilt: rebuilt, baseline: baseline, turnDurationKind: turnDurationKind}
}

// unknownReadLimit bounds consecutive session/item read failures before the watcher returns an uncertain terminal
// decision. The caller's state settlement adds its own shorter prompt-evidence grace, while the watch context remains
// the absolute bound for active work.
const unknownReadLimit = 6

// Wait waits until the sent turn is over. ended is false when ctx ends; ran says the turn was observed working.
func (w TurnWatcher) Wait(ctx context.Context, machine, sid string, onReady func()) (ended, ran bool) {
	before, beforeOK := w.baseline.lastItemID, w.baseline.ok
	if !w.baseline.set {
		it, ok := w.host.LastItem(ctx, machine, sid)
		before, beforeOK = it.ID, ok
	}
	if onReady != nil {
		onReady()
	}
	midTurn := func(it proto.Item, hasLast bool) bool {
		if !hasLast {
			return false
		}
		if schedulewatch.ItemShowsMidTurnWork(it) {
			return true
		}
		if !schedulewatch.IsCompactionNotice(it) {
			return false
		}
		items, ok := w.host.MidTurnTail(ctx, machine, sid)
		return ok && schedulewatch.TailShowsMidTurnWork(items, w.turnDurationKind)
	}
	idle, needsYou := 0, 0
	sessionUnknown, itemUnknown := 0, 0
	needsYouItem := ""
	preIdleID := ""
	for {
		select {
		case <-ctx.Done():
			return false, ran
		case <-time.After(w.poll):
		}
		c, ok := w.host.Session(ctx, machine, sid)
		if !ok {
			if sessionUnknown++; sessionUnknown >= unknownReadLimit {
				return true, ran
			}
			continue
		}
		sessionUnknown = 0
		if w.host.TransientRetryPending(ctx, machine, sid, c) {
			ran, idle, needsYou, preIdleID = true, 0, 0, ""
			continue
		}
		if c.State == proto.StateNeedsYou {
			ran, idle, preIdleID = true, 0, ""
			if needsYou == 0 {
				if it, found := w.host.LastItem(ctx, machine, sid); found {
					needsYouItem = it.ID
				}
			}
			// Require two consecutive polls in StateNeedsYou (matching idle >= 2) so a brief transient
			// StatusBlocked blip mid-turn does not terminate the watch and drop the state draft or round.
			// A new tool item after the first poll means the turn moved again; the same newest item is a real wait for
			// the user and still ends promptly on the second poll.
			if needsYou++; needsYou >= 2 {
				if it, found := w.host.LastItem(ctx, machine, sid); found && it.ID != needsYouItem && schedulewatch.ItemShowsMidTurnWork(it) {
					needsYou, needsYouItem = 0, it.ID
					continue
				}
				return true, ran
			}
			continue
		}
		needsYou, needsYouItem = 0, ""
		if c.Status == proto.StatusWorking || (c.State == proto.StateWorking && !c.BackgroundWorking) {
			ran, idle, preIdleID = true, 0, ""
			continue
		}
		if schedulewatch.SessionInProgress(c) {
			idle, preIdleID = 0, ""
			continue
		}
		if !ran {
			it, hasLast := w.host.LastItem(ctx, machine, sid)
			if hasLast && beforeOK && it.ID != before {
				if c.TurnError != "" || it.TurnDuration != nil || it.Kind == w.turnDurationKind {
					return true, false
				}
				if schedulewatch.ItemShowsTurnEnded(it, w.turnDurationKind) {
					if it.ID == preIdleID {
						if idle++; idle >= 2 {
							return true, false
						}
					} else {
						preIdleID, idle = it.ID, 1
					}
					continue
				}
				preIdleID, idle = "", 0
				continue
			}
			preIdleID = ""
			if !hasLast {
				idle = 0
				if itemUnknown++; itemUnknown >= unknownReadLimit {
					return true, false
				}
				continue
			}
			itemUnknown = 0
			if w.rebuilt {
				if !schedulewatch.SessionHardStopped(c) && midTurn(it, hasLast) {
					idle = 0
					continue
				}
				if idle++; idle >= 2 {
					return true, false
				}
			} else {
				idle = 0
			}
			continue
		}
		if !schedulewatch.SessionHardStopped(c) {
			it, hasLast := w.host.LastItem(ctx, machine, sid)
			if !hasLast {
				// An unreadable newest item is unknown, not proof of an unchanged idle turn.
				idle = 0
				if itemUnknown++; itemUnknown >= unknownReadLimit {
					return true, ran
				}
				continue
			}
			itemUnknown = 0
			if midTurn(it, hasLast) {
				idle = 0
				continue
			}
		}
		if idle++; idle >= 2 {
			return true, true
		}
	}
}
