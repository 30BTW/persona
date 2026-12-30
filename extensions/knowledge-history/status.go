package main

import (
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

// ---- the log and the status ----

func (d *historyDriver) log(l logLine) {
	if l.At.IsZero() {
		l.At = d.now()
	}
	if l.Source == "" {
		l.Source = d.source
	}
	l.historyReason = l.historyReason.logged()
	if err := d.io.log(l); err != nil {
		d.logf("kb history: log: %v", err)
	}
}

// sourceStatus is a source's line of history/status.json.
type sourceStatus struct {
	State     string       `json:"state,omitempty"` // running, resting, quiet, paused, stopped, retry_wait, deferred, error, done, idle, unavailable
	Since     time.Time    `json:"since,omitzero"`
	Until     time.Time    `json:"until,omitzero"` // the end of a rest, quiet period or pause
	Calls     int          `json:"calls,omitempty"`
	LastCall  *logLine     `json:"last_call,omitempty"`
	LastSlow  *statusEvent `json:"last_slow,omitempty"` // Latest slowdown across both tracks for older readers.
	LastPause *statusEvent `json:"last_pause,omitempty"`
	LastStop  *statusEvent `json:"last_stop,omitempty"`
	// Events outlive backoff and can precede the first pace snapshot (a plan refresh).
	RemoteLastSlow *statusEvent `json:"remote_last_slow,omitempty"`
	LocalLastSlow  *statusEvent `json:"local_last_slow,omitempty"`
	// SlowUntil: kb_history_resume with slow: the slowest pace until then. SlowPending: asked for, and the two hours
	// start with the next call (the first after the resume).
	SlowUntil   time.Time `json:"slow_until,omitzero"`
	SlowPending bool      `json:"slow_pending,omitempty"`
	// Pace is the remote pacer's state, kept under "pace" for backward compatibility across restarts (pace.go).
	Pace *historyPaceState `json:"pace,omitempty"`
	// LocalPace is the local-read pacer's state for archive.history when history_fill is "local".
	LocalPace *historyPaceState `json:"local_pace,omitempty"`
	// HistoryFill is the read mode last reported by the source. A different value releases conversations deferred
	// under the previous mode.
	HistoryFill string `json:"history_fill,omitempty"`
	// RequeueDeferred is set by kb_history_resume with requeue_deferred until the writer persists the released checkpoints.
	RequeueDeferred bool `json:"requeue_deferred,omitempty"`
	// RequeueVersion distinguishes a newer request arriving during a checkpoint scan.
	RequeueVersion uint64 `json:"requeue_version,omitempty"`
	// BackoffResetVersion counts explicit normal resumes that reset local adaptive pacing. A running writer notices
	// a newer value before its next pace snapshot, so it cannot overwrite the reset with its in-memory multiplier.
	// Older readers ignore this optional field; the reset itself is already visible in mult and not_before.
	BackoffResetVersion uint64 `json:"backoff_reset_version,omitempty"`
	// BackoffResetID uniquely identifies each explicit normal resume so an N-1 write that strips the numeric
	// version cannot mask a subsequent resume. Optional and ignored by older readers.
	BackoffResetID string `json:"backoff_reset_id,omitempty"`
	// CursorBatchAnchor is the hashed chat ref (same 12-hex HMAC ref as Chats/Turn) after which the next bounded
	// cursor batch begins rotating. Optional and ignored by older readers.
	CursorBatchAnchor string `json:"cursor_batch_anchor,omitempty"`
	// PressureLevel and PressureReason report the active infrastructure backpressure tier ("L1", "L2"; omitted at L0)
	// and triggering metric family. Optional and ignored by older readers.
	PressureLevel  string `json:"pressure_level,omitempty"`
	PressureReason string `json:"pressure_reason,omitempty"`
	// Read, Written and Deferred are the totals over Chats. Deferred counts deferred pages; DeferredChats is the
	// number currently waiting in the deferred state.
	Read          int `json:"read,omitempty"`
	Written       int `json:"written,omitempty"`
	Deferred      int `json:"deferred,omitempty"`
	DeferredChats int `json:"deferred_chats,omitempty"`
	RetryChats    int `json:"retry_chats,omitempty"`
	ErrorChats    int `json:"error_chats,omitempty"`
	// Chats is each conversation's progress, keyed by the same 12-hex HMAC reference the call log uses (never the
	// source chat id). It is the reconciliation view; the authoritative resume state remains history/state/<chat>.json.
	Chats   map[string]historyChatStatus `json:"chats,omitempty"`
	delta   string
	replace bool
	// Turn is the reference (as in Chats) of the chat whose turn is in progress, empty between turns. A run that ends
	// in the middle of a turn leaves it set, and the next run reads that chat first (historyDriver.resumeTurn).
	Turn string `json:"turn,omitempty"`
}

func (st *sourceStatus) requestRequeue() {
	st.RequeueDeferred = true
	st.RequeueVersion++
}

// A marker without a version came from an older writer and can still be consumed.
func (st *sourceStatus) acknowledgeRequeue(observed sourceStatus) {
	if observed.RequeueDeferred && st.RequeueVersion == observed.RequeueVersion {
		st.RequeueDeferred = false
		st.RequeueVersion = 0
	}
}

// historyChatStatus is one conversation's line in status.json. Cursor and filter state stay in the chat's state
// file: this is the countable progress a person reconciles.
type historyChatStatus struct {
	State    string `json:"state"`
	Read     int    `json:"read"`
	Written  int    `json:"written"`
	Deferred int    `json:"deferred,omitempty"`
	// RetryWaiting: the chat is still running after a page asked to be read again (history.HistoryState.Retries > 0),
	// so it waits for its retry. The key stays "retrying" in status.json.
	RetryWaiting bool      `json:"retrying,omitempty"`
	Reason       string    `json:"reason,omitempty"`
	UpdatedAt    time.Time `json:"updated_at,omitzero"`
}

// recomputeTotals folds Chats into the source-level counters.
func (st *sourceStatus) recomputeTotals() {
	st.Read, st.Written, st.Deferred, st.DeferredChats = 0, 0, 0, 0
	st.RetryChats, st.ErrorChats = 0, 0
	for _, c := range st.Chats {
		st.Read += c.Read
		st.Written += c.Written
		st.Deferred += c.Deferred
		if c.RetryWaiting {
			st.RetryChats++
		}
		if c.State == history.HistoryError {
			st.ErrorChats++
		}
		if c.State == history.HistoryDeferred {
			st.DeferredChats++
		}
	}
}

type statusEvent struct {
	At time.Time `json:"at"`
	historyReason
}

func (st *sourceStatus) hasPausedPace() bool {
	for _, ps := range []*historyPaceState{st.Pace, st.LocalPace} {
		if ps != nil && ps.Waiting == "paused" {
			return true
		}
	}
	return false
}

func (d *historyDriver) hasNewerBackoffReset(st sourceStatus) bool {
	if st.BackoffResetID != "" {
		return st.BackoffResetID != d.backoffResetID
	}
	return st.BackoffResetVersion > d.backoffResetVersion
}

// observeBackoffReset lets the single active writer adopt a strictly newer resume request before its next status
// snapshot. If an older writer stripped the optional version/id fields back to smaller/empty values, preserve the
// driver's watermark on st without triggering a spurious reset; if a newer resume then arrived with a fresh unique
// BackoffResetID, still detect and adopt it even if its numeric version restarted from 1. savePaceStates runs on the
// writer goroutine, so the pacers need no extra synchronization here.
func (d *historyDriver) observeBackoffReset(st *sourceStatus) bool {
	if !d.hasNewerBackoffReset(*st) {
		if st.BackoffResetVersion < d.backoffResetVersion {
			st.BackoffResetVersion = d.backoffResetVersion
		}
		if st.BackoffResetID == "" && d.backoffResetID != "" {
			st.BackoffResetID = d.backoffResetID
		}
		return false
	}
	if st.BackoffResetVersion > d.backoffResetVersion {
		d.backoffResetVersion = st.BackoffResetVersion
	} else {
		st.BackoffResetVersion = d.backoffResetVersion
	}
	if st.BackoffResetID != "" {
		d.backoffResetID = st.BackoffResetID
	}
	clearResting := st.State != "paused" || st.hasPausedPace()
	for _, pc := range []*historyPacer{d.remotePacer, d.localPacer} {
		if pc == nil {
			continue
		}
		pc.mult = 1
		pc.nextCall = time.Time{}
		pc.slowPending, pc.slowUntil = st.SlowPending, st.SlowUntil
		if !clearResting {
			continue
		}
		switch pc.waiting {
		case "", "resting":
			pc.notBefore, pc.waiting, pc.notBeforeLogged = time.Time{}, "", false
		}
	}
	return true
}

// backoffResetPending reports a strictly newer resume request written by a concurrent tool call. It returns false
// on read failures so transient disk/JSON errors never interrupt an active wait, and is checked for local resting
// waits as well as dual-track quiet/retry_wait periods where the other track is resting.
func (d *historyDriver) backoffResetPending() bool {
	if d.source == "" {
		return false
	}
	current, err := d.io.status(d.source)
	if err != nil {
		return false
	}
	return d.hasNewerBackoffReset(current)
}

// paceStateOf snapshots one pacer with the driver's source-wide pause counter, for status.json.
func (d *historyDriver) paceStateOf(pc *historyPacer) *historyPaceState {
	if pc == nil {
		return nil
	}
	ps := pc.snapshot()
	ps.PausedSince = d.pausedSince
	return &ps
}

// applySlowPending adopts a live kb_history_resume(slow: true) request written to status.json
// while the import is already running, so the slowest pace applies before the very next call.
func (d *historyDriver) applySlowPending(st sourceStatus) {
	if !st.SlowPending {
		return
	}
	for _, pc := range []*historyPacer{d.remotePacer, d.localPacer} {
		if pc == nil || pc.slowPending {
			continue
		}
		pc.slowPending = true
		pc.slowUntil = time.Time{}
		pc.mult = max(pc.mult, pc.maxMult())
		pc.nextCall = time.Time{}
	}
}

// syncSlowPending checks status.json for a live slow-start request before drawing the next call interval.
func (d *historyDriver) syncSlowPending() {
	if d.source == "" {
		return
	}
	all, err := d.io.status(d.source)
	if err != nil {
		return
	}
	d.applySlowPending(all)
}

// savePaceStates copies the active remote and local pacer snapshots onto st and reports whether a newer
// backoff reset was observed.
func (d *historyDriver) savePaceStates(st *sourceStatus) bool {
	reset := d.observeBackoffReset(st)
	d.applySlowPending(*st)
	if d.remotePacer != nil {
		st.Pace = d.paceStateOf(d.remotePacer)
	}
	if d.localPacer != nil && d.localPaceUsed {
		st.LocalPace = d.paceStateOf(d.localPacer)
	}
	return reset
}

func (d *historyDriver) persistPaceStates() {
	d.setStatus(d.source, func(st *sourceStatus) { d.savePaceStates(st) })
}

func (d *historyDriver) status(source string) sourceStatus {
	st, _ := d.io.status(source)
	return st
}

func (d *historyDriver) setStatus(source string, f func(*sourceStatus)) {
	if source == "" {
		return
	}
	_ = d.io.updateStatus(source, f)
}

// replaceChatProgress rebuilds the per-chat mirror from the plan's state files and recomputes the totals.
func (d *historyDriver) replaceChatProgress(chats map[string]historyChatStatus) {
	if d.source == "" {
		return
	}
	d.setStatus(d.source, func(ss *sourceStatus) {
		ss.Chats = chats
		ss.replace = true
		ss.recomputeTotals()
	})
}

func orText(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// logLine is one line of log-YYYY-MM-DD.jsonl: a call (Method) or an event (Event). Never a message's text,
// a chat's name or its id: Chat is a keyed hash of the id.
type logLine struct {
	Track       string    `json:"track,omitempty"`
	At          time.Time `json:"at"`
	Source      string    `json:"source,omitempty"`
	Method      string    `json:"method,omitempty"`
	Chat        string    `json:"chat,omitempty"`
	MS          int64     `json:"ms,omitempty"`
	Result      string    `json:"result,omitempty"` // ok, paced, unreadable, or the error's code
	N           int       `json:"n,omitempty"`      // messages (or anchors) it answered
	New         int       `json:"new,omitempty"`
	Upgraded    int       `json:"upgraded,omitempty"`
	CursorBytes int       `json:"cursor_bytes,omitempty"`
	Pace        string    `json:"pace,omitempty"`  // retry_after=<ms>, stop
	Event       string    `json:"event,omitempty"` // start, backup, takeover, slow, rest, pause, stop, done, end, resume
	// The event's reason: its code and arguments, never its text (historyReason.logged).
	historyReason
}
