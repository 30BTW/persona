package book

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// InboxForwardWait is the explicit external wait the Inbox forward index matches: a parked task's PR evidence
// (except handoff/owner-priority waits and an externally owned PR), or a waiting task's external wait state.
func InboxForwardWait(t Todo) (string, time.Time) {
	if t.Supervision != nil {
		if p := t.Supervision.Parking(); p != nil {
			if p.Handoff != nil || p.Evidence == nil || p.WaitingOn == ParkOwnerPriority || ExternalParkPRURL(p) != "" {
				return "", time.Time{}
			}
			if p.Evidence.URL != "" {
				return p.Evidence.URL, p.At
			}
			return p.Evidence.Target, p.At
		}
	}
	if w := t.WaitState; t.Phase == assistantwire.TaskPhaseWaiting && w != nil && w.WaitingOn == assistantwire.WaitExternal {
		return w.Target.Ref, t.RuntimeAt
	}
	return "", time.Time{}
}
