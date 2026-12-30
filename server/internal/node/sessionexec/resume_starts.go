package sessionexec

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
)

// ResumeSettle is how long after a resume of a session whose outcome was uncertain the assistant's next resume of it
// is refused. The supervisor may resume an Agent whose stop cause is unknown, so the old guard (a resume consumes
// its stop to unknown, which refused the next one) no longer keeps two starts apart; this does, for as long as a slow
// start may take to show. After it an Agent that is not running is stopped, whatever that start did.
const ResumeSettle = 5 * time.Minute

// StartFailedForSure reports whether a start error says nothing of the process running (a refusal with delivered
// none) and no tab was kept for it (no Pane/KeptUntil in the error data).
func StartFailedForSure(err error) bool {
	var re *rpc.Error
	if !errors.As(err, &re) || DeliveredOf(re) != DeliveredNone {
		return false
	}
	if len(re.Data) > 0 {
		var d struct {
			Pane      string `json:"pane"`
			KeptUntil string `json:"kept_until"`
		}
		if json.Unmarshal(re.Data, &d) == nil && (d.Pane != "" || d.KeptUntil != "") {
			return false
		}
	}
	return true
}

// BeginResume notes a resume of id starting at now. The returned done ends it: a start that ran nothing for sure
// lets the next resume go at once; any other is kept until the Agent is seen running, a stop cause is recorded after
// it, or ResumeSettle passes. A node that starts again forgets these records: by then its listing shows whether the
// Agent came up.
func (r *RecentStarts) BeginResume(id string, now time.Time) (done func(err error)) {
	drop := r.Begin(id, now, ResumeSettle)
	return func(err error) {
		if err != nil && StartFailedForSure(err) {
			drop()
		}
	}
}

// Settling reports whether an uncertain resume still holds the next resume.
func (r *RecentStarts) Settling(id string, now time.Time) bool {
	return r.Within(id, now, ResumeSettle, 0)
}
