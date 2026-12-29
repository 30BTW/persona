package supervisequeue

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// NoticeTurn is the ended work the ledger can identify, independently of live session updates.
type NoticeTurn struct {
	agent, receipt [2]string // machine and full session IDs
	work, ended    time.Time
	receiptKey     string
}

// NewNoticeTurn snapshots an ended turn. An open or absent turn is not evidence of a stop.
func NewNoticeTurn(agent [2]string, work, ended time.Time, closed bool) NoticeTurn {
	if !closed {
		return NoticeTurn{}
	}
	return NoticeTurn{agent: agent, work: work, ended: ended}
}

// WithJudgedWork binds the work as judged, which can start later than the original turn on a reopened task.
func (t NoticeTurn) WithJudgedWork(work time.Time) NoticeTurn {
	if !work.IsZero() {
		t.work = work
	}
	return t
}

// WithStopReceipt also considers the source of a receipt for this exact signal on the turn.
func (t NoticeTurn) WithStopReceipt(key string, source [2]string) NoticeTurn {
	t.receiptKey, t.receipt = key, source
	return t
}

// StopSource retains an explicit source or fills it from unique evidence for its key. It returns work
// for joining only when that source also matches the ended turn. A judged stop requires the work key;
// other stop kinds can identify their turn by its receipt.
func (t NoticeTurn) StopSource(key, machine, session string, judged bool) (string, string, time.Time) {
	receipt := [2]string{}
	matchedReceipt := key != "" && key == t.receiptKey
	if matchedReceipt {
		receipt = t.receipt
	}
	turn := [2]string{}
	if !t.work.IsZero() && key == t.work.UTC().Format(time.RFC3339Nano) || !judged && matchedReceipt {
		turn = t.agent
	}
	source := uniqueNoticeSource([2]string{machine, session}, turn, receipt)
	if completeNoticeSource(source) && source == turn && consistentNoticeSource(source, receipt) {
		return source[0], source[1], t.work
	}
	return source[0], source[1], time.Time{}
}

func completeNoticeSource(a [2]string) bool { return a[0] != "" && a[1] != "" }

func consistentNoticeSource(source, partial [2]string) bool {
	return (partial[0] == "" || source[0] == partial[0]) && (partial[1] == "" || source[1] == partial[1])
}

func uniqueNoticeSource(explicit, turn, receipt [2]string) [2]string {
	if completeNoticeSource(explicit) {
		return explicit
	}
	candidate := turn
	if !completeNoticeSource(candidate) {
		candidate = receipt
	}
	if completeNoticeSource(candidate) && consistentNoticeSource(candidate, explicit) &&
		consistentNoticeSource(candidate, turn) && consistentNoticeSource(candidate, receipt) {
		return candidate
	}
	return explicit
}

// ReportWork identifies a report from the same source whose entire reported time range is inside the ended work.
func (t NoticeTurn) ReportWork(machine, session string, first, latest time.Time) time.Time {
	if !completeNoticeSource(t.agent) || t.agent != [2]string{machine, session} || t.work.IsZero() ||
		!first.After(t.work) || latest.Before(first) || latest.After(t.ended) {
		return time.Time{}
	}
	return t.work
}

// SessionForNotice finds the named session. Only callers that are displaying general task context may use the
// latest session when no session was named.
func SessionForNotice(agents []proto.Session, machine, session string, canonical func(string) string, allowLatest bool) proto.Session {
	var last proto.Session
	if !allowLatest && (machine == "" || session == "") {
		return last
	}
	for _, c := range agents {
		if session != "" && c.SessionID == session && (machine == "" || canonical(c.MachineID) == canonical(machine)) {
			return c
		}
		if session == "" && c.UpdatedAt.After(last.UpdatedAt) {
			last = c
		}
	}
	return last
}
