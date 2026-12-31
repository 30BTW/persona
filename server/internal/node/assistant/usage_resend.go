package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
)

const (
	// UsageRetryEvery bounds how often a conversation's refused message is
	// retried after repairing impossible usage in its transcript.
	UsageRetryEvery = 10 * time.Minute
	// UsageStopWaitTimeout bounds how long turn-end cleanup waits for a stopped
	// Claude process to exit.
	UsageStopWaitTimeout = 10 * time.Second
	// UsageResendTimeout bounds the resend call after a too-long turn repair.
	UsageResendTimeout = time.Minute
)

// UsageRetries are when a conversation's refused message was last sent again after its transcript's usage was repaired.
// The zero value has none. The Node's mutex is held.
type UsageRetries struct{ at map[string]time.Time }

// Take says whether conversation id's message may go again now, and counts it when it may.
func (r *UsageRetries) Take(id string, now time.Time) bool {
	if now.Sub(r.at[id]) <= UsageRetryEvery {
		return false
	}
	if r.at == nil {
		r.at = map[string]time.Time{}
	}
	r.at[id] = now
	return true
}

// RepairUsage sets the impossible usage that replies in p's transcript reported since the last look to 0: how many there
// were, the largest, and the copy of the file as it was.
func (p *Process) RepairUsage(path string) (lines, largest int, backup string, err error) {
	r, err := assistantrecovery.RepairUsage(path, p.usageCheckedTo())
	p.usageCheckedUpTo(r.End())
	return r.Lines(), r.Largest(), r.Backup(), err
}

// AwaitExit waits for p to exit, at most wait.
func (p *Process) AwaitExit(wait time.Duration) {
	select {
	case <-p.Exited():
	case <-time.After(wait):
	}
}
