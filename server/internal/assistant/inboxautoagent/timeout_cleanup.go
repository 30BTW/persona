package inboxautoagent

import (
	"cmp"

	"github.com/nwverse/persona/server/internal/proto"
)

// TimeoutTurnTarget captures a timed-out Inbox processing conversation whose residual pending
// interactions and stuck turn should be cleaned up asynchronously after HandlingFailed commits.
// All fields are unexported to satisfy library domain rules.
type TimeoutTurnTarget struct {
	itemID  string
	turn    string
	machine string
	session string
}

// NewTimeoutTurnTarget constructs a TimeoutTurnTarget for one timed-out Inbox turn.
func NewTimeoutTurnTarget(itemID, turn, machine, session string) TimeoutTurnTarget {
	return TimeoutTurnTarget{
		itemID:  itemID,
		turn:    turn,
		machine: machine,
		session: session,
	}
}

func (t TimeoutTurnTarget) ItemID() string  { return t.itemID }
func (t TimeoutTurnTarget) Turn() string    { return t.turn }
func (t TimeoutTurnTarget) Machine() string { return t.machine }
func (t TimeoutTurnTarget) Session() string { return t.session }

// HasWork reports whether t names an item and processing conversation to clean up.
func (t TimeoutTurnTarget) HasWork() bool {
	return t.itemID != "" && t.session != ""
}

// TimeoutTurnInteractionResolution returns the fail-closed denial or dismissal resolution for a
// pending interaction left behind by a timed-out Inbox processing turn.
func TimeoutTurnInteractionResolution(kind string) (proto.Resolution, bool) {
	res, ok := ClosedSessionInteractionResolution(kind)
	if !ok {
		return proto.Resolution{}, false
	}
	res.AnsweredBy = proto.AnsweredByAssistant
	res.Reason = "inbox_turn_timeout"
	return res, true
}

// RejectTimedOutTurnInteractions denies or dismisses every pending interaction matching (machine, session)
// with the inbox_turn_timeout reason.
func RejectTimedOutTurnInteractions(
	pending []proto.Interaction,
	machine, session string,
	sameMachine func(a, b string) bool,
	resolve func(id string, res proto.Resolution) error,
) bool {
	rejected := false
	for _, ix := range pending {
		if ix.SessionID != session || (machine != "" && !sameMachine(ix.MachineID, machine)) {
			continue
		}
		if res, ok := TimeoutTurnInteractionResolution(ix.Kind); ok && resolve(ix.ID, res) == nil {
			rejected = true
		}
	}
	return rejected
}

// RunTimeoutTurnCleanups executes post-commit cleanup for timed-out Inbox processing turns.
// Unlike RunHardBrakes (used when an item closes), timeout cleanup never suppresses future approvals
// on the session, never closes or destroys the session (preserving Retry reuse), and allows soft
// interruption of Inbox twin sessions whose Session.Assistant flag is true while excluding protected
// supervisor conversations via isProtectedSession.
func RunTimeoutTurnCleanups(
	plans []TimeoutTurnTarget,
	defaultMachine func() string,
	hasHub bool,
	isProtectedSession func(session string) bool,
	stillTimedOut func(itemID, turn, machine, session string) bool,
	rejectPending func(machine, session string) bool,
	probeSession func(machine, session string) (proto.Session, bool, bool),
	interruptSession func(machine, session string, sess proto.Session),
) {
	seen := make(map[string]bool, len(plans))
	for _, p := range plans {
		if !p.HasWork() {
			continue
		}
		sid := p.Session()
		if isProtectedSession != nil && isProtectedSession(sid) {
			continue
		}
		machine := cmp.Or(p.Machine(), defaultMachine())
		key := suppressKey(machine, sid)
		if seen[key] {
			continue
		}
		if stillTimedOut != nil && !stillTimedOut(p.ItemID(), p.Turn(), machine, sid) {
			continue
		}
		seen[key] = true
		rejected := false
		if rejectPending != nil {
			rejected = rejectPending(machine, sid)
		}
		if !hasHub || probeSession == nil || interruptSession == nil {
			continue
		}
		sess, found, reachable := probeSession(machine, sid)
		if !reachable || !found {
			continue
		}
		if !SessionBusy(sess) && !(rejected && sess.Status == proto.StatusUnknown) {
			continue
		}
		if stillTimedOut != nil && !stillTimedOut(p.ItemID(), p.Turn(), machine, sid) {
			continue
		}
		interruptSession(machine, sid, sess)
	}
}
