package claude

import (
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// RestartRetry and RestartMaxRetry bound how often a restart that cannot run
// yet is put off: it doubles from the first wait up to the maximum.
const (
	RestartRetry    = 3 * time.Second
	RestartMaxRetry = time.Minute
)

// RestartTicket is the queue entry for one session waiting to restart in
// another permission mode. It keeps the process identity the pick was made
// for so a later, different process is never restarted by an old choice.
type RestartTicket struct {
	mode     string
	at       time.Time
	proc     LiveProc
	applying bool
	retryAt  time.Time
	delay    time.Duration
}

// Mode is the mode to restart in, "" when no restart waits.
func (t RestartTicket) Mode() string { return t.mode }

// Applying says that the restart is being carried out now.
func (t RestartTicket) Applying() bool { return t.applying }

// Proc is the process the restart was picked for.
func (t RestartTicket) Proc() LiveProc { return t.proc }

// Restarts is the in-memory queue of Claude mode restarts. It belongs to the
// Claude driver; the node's switch share owns the mutex that covers the queue
// together with its other books and calls these operations under it. The
// queue is not copied across connections and disappears with the resident
// node process.
type Restarts struct {
	rows map[string]RestartTicket
}

// Set queues mode for the identified process. An identical pick keeps its place and its backoff.
func (r *Restarts) Set(id, mode string, now time.Time, proc LiveProc) {
	if r.rows == nil {
		r.rows = map[string]RestartTicket{}
	}
	if cur, ok := r.rows[id]; ok && cur.mode == mode && cur.proc.same(proc) {
		return
	}
	r.rows[id] = RestartTicket{mode: mode, at: now, proc: proc}
}

// Expire drops an entry older than maxAge unless it is being carried out, and
// returns its mode ("" when nothing went).
func (r *Restarts) Expire(id string, now time.Time, maxAge time.Duration) string {
	t := r.rows[id]
	if t.mode == "" || t.applying || now.Sub(t.at) <= maxAge {
		return ""
	}
	delete(r.rows, id)
	return t.mode
}

// Take marks the entry as being tried and returns its mode, "" when none is due
// now. An entry older than maxAge is dropped.
func (r *Restarts) Take(id string, now time.Time, maxAge time.Duration) string {
	t := r.rows[id]
	if t.mode == "" || t.applying || now.Before(t.retryAt) {
		return ""
	}
	if now.Sub(t.at) > maxAge {
		delete(r.rows, id)
		return ""
	}
	t.applying = true
	r.rows[id] = t
	return t.mode
}

// Settle ends a try. A completed or non-retryable failure drops the entry and
// reports true; a retryable wait doubles the backoff. False means the entry
// was dropped or replaced meanwhile and its outcome must not be reported as a
// completion.
func (r *Restarts) Settle(id, mode string, err error, now time.Time) bool {
	t := r.rows[id]
	if t.mode == "" || t.mode != mode {
		return false
	}
	t.applying = false
	if !errors.Is(err, ErrRestartLater) {
		delete(r.rows, id)
		return true
	}
	t.delay = min(max(t.delay*2, RestartRetry), RestartMaxRetry)
	t.retryAt = now.Add(t.delay)
	r.rows[id] = t
	return true
}

// Drop removes the entry for id.
func (r *Restarts) Drop(id string) { delete(r.rows, id) }

// Ticket returns a copy of the entry for id, zero when none waits.
func (r *Restarts) Ticket(id string) RestartTicket { return r.rows[id] }

// Gone says why the restart no longer belongs to a running agent, "" while it does: the claude process it was picked
// for has exited, or the hooks report the session in another process (a resume) since. alive is that process', pane
// the one the session is in now, hookPID and hookStart the hooks' process. code is a ModeRestartReason….
func (t RestartTicket) Gone(alive bool, pane string, hookPID int, hookStart string, hookAlive bool) (why, code string) {
	switch {
	case t.proc.pid <= 0 && (t.proc.pane == "" || t.proc.panePID <= 0):
		return "it was not picked for a known claude process", proto.ModeRestartReasonProcessUnknown
	case t.proc.pid <= 0 && pane != t.proc.pane, t.proc.pid > 0 && !alive:
		return t.Exited()
	case t.proc.pid <= 0 && hookPID > 0 && hookAlive:
		return fmt.Sprintf("the session runs in claude %d now, not in pane %s pid %d it was picked for", hookPID, t.proc.pane, t.proc.panePID), proto.ModeRestartReasonProcessReplaced
	case t.proc.pid > 0 && hookPID > 0 && (hookPID != t.proc.pid || hookStart != "" && t.proc.start != "" && hookStart != t.proc.start):
		return fmt.Sprintf("the session runs in claude %d now, not in claude %d it was picked for", hookPID, t.proc.pid), proto.ModeRestartReasonProcessReplaced
	}
	return "", ""
}

// Exited is Gone's answer for a process that is known to have ended.
func (t RestartTicket) Exited() (why, code string) {
	who := fmt.Sprintf("claude %d", t.proc.pid)
	if t.proc.pid <= 0 {
		who = fmt.Sprintf("claude %d in %s", t.proc.panePID, t.proc.pane)
	}
	return who + ", the process it was picked for, has exited", proto.ModeRestartReasonProcessExited
}
