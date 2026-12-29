package channelpace

import (
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/channel"
)

// requestMarks remembers which requests went where after their run let go of them (answered, asked again, recalled), so
// a run still waiting on the same turn can tell a follow-up from its own chat from another destination's message. Only in
// memory: without it a run asks for its answer once more, it never sends another destination's.
type requestMarks struct {
	sent []sentRequest
	// replied: channel + message -> when channel_reply answered it.
	replied map[[2]string]time.Time
	// repliedConv: channel + conversation (machine, session) -> when channel_reply delivered a reply.
	repliedConv map[[3]string]time.Time
}

type sentRequest struct {
	run *channel.Run // only where it was sent and answered
	ids []string
	at  time.Time
}

// NoteRequests records that ids (r's own messages when none are given) were sent from where r is answered.
func (l *Ledger) NoteRequests(r *channel.Run, now time.Time, ids ...string) {
	if len(ids) == 0 {
		ids = slices.Clone(r.MsgIDs)
	} else {
		ids = slices.Clone(ids)
	}
	m := &l.requests
	m.sent = slices.DeleteFunc(m.sent, func(q sentRequest) bool { return now.Sub(q.at) > channel.RunMost })
	if len(ids) == 0 {
		return
	}
	where := &channel.Run{Channel: r.Channel, MachineID: r.MachineID, SessionID: r.SessionID, Ext: map[string]string{}}
	for _, k := range AnswerExtKeys {
		if v := r.Ext[k]; v != "" {
			where.Ext[k] = v
		}
	}
	m.sent = append(m.sent, sentRequest{run: where, ids: ids, at: now})
}

// Relate tells r which other requests of its conversation have its destination: those of the runs live now and those
// recorded by NoteRequests.
func (l *Ledger) Relate(r *channel.Run, runs []*channel.Run) {
	r.RelatedIDs, r.RelatedProbes = nil, nil
	same := func(o *channel.Run) bool {
		return o.MachineID == r.MachineID && o.SessionID == r.SessionID && r.SameDestination(o)
	}
	for _, o := range runs {
		if o.ID != r.ID && same(o) {
			r.RelatedIDs = append(r.RelatedIDs, o.MsgIDs...)
			if o.Probe != "" {
				r.RelatedProbes = append(r.RelatedProbes, o.Probe)
			}
		}
	}
	for _, q := range l.requests.sent {
		if same(q.run) {
			r.RelatedIDs = append(r.RelatedIDs, q.ids...)
		}
	}
}

// NoteReplied records that channel_reply answered message ref of channel ch.
func (l *Ledger) NoteReplied(ch, ref string, now time.Time) {
	if ch == "" || ref == "" {
		return
	}
	m := &l.requests
	if m.replied == nil {
		m.replied = map[[2]string]time.Time{}
	}
	for k, at := range m.replied {
		if now.Sub(at) > channel.RunMost {
			delete(m.replied, k)
		}
	}
	m.replied[[2]string{ch, ref}] = now
}

// NoteRepliedIn records that channel_reply answered message ref of channel ch for machine/session,
// suppressing both withheld mixed-turn retries and a duplicate turn-end mirror to that channel.
func (l *Ledger) NoteRepliedIn(ch, machine, session, ref string, now time.Time) {
	l.NoteReplied(ch, ref, now)
	if ch == "" || machine == "" || session == "" {
		return
	}
	m := &l.requests
	m.repliedConv = EnsureNotified(m.repliedConv)
	MarkPushed(m.repliedConv, [3]string{ch, machine, session}, now)
}

// RepliedLately reports whether channel_reply delivered a reply to channel/machine/session in the recent window.
func (l *Ledger) RepliedLately(ch, machine, session string, now time.Time) bool {
	return PushedLately(l.requests.repliedConv, [3]string{ch, machine, session}, now)
}

// Replied reports whether channel_reply already answered r's message, or one folded into it.
func (l *Ledger) Replied(r *channel.Run) bool {
	has := func(ref string) bool {
		if ref == "" {
			return false
		}
		_, ok := l.requests.replied[[2]string{r.Channel, ref}]
		return ok
	}
	return has(r.ReplyTo) || slices.ContainsFunc(r.Folded, func(f channel.Folded) bool { return has(f.ReplyTo) })
}

// AskOutstanding reports whether r's conversation is being asked, or still answering, for another run. A second ask sent
// now could be taken into that turn and mix the two answers again.
func (l *Ledger) AskOutstanding(r *channel.Run, runs []*channel.Run) bool {
	if by, ok := l.asking[[2]string{r.MachineID, r.SessionID}]; ok && by != r.ID {
		return true
	}
	return slices.ContainsFunc(runs, func(o *channel.Run) bool {
		return o.ID != r.ID && o.MachineID == r.MachineID && o.SessionID == r.SessionID && o.Asked() && !o.ReceiptPending && !o.Recalled
	})
}

// ClaimAsk takes r's conversation for r's ask, false while AskOutstanding. Runs are checked at the same time and a run
// only counts as asked once its ask was sent, so the claim holds from this decision until ReleaseAsk.
func (l *Ledger) ClaimAsk(r *channel.Run, runs []*channel.Run) bool {
	if l.AskOutstanding(r, runs) {
		return false
	}
	if l.asking == nil {
		l.asking = map[[2]string]string{}
	}
	l.asking[[2]string{r.MachineID, r.SessionID}] = r.ID
	return true
}

// ReleaseAsk ends r's claim, whether its ask was sent (the run is marked asked by then) or not. book guards l and is not
// held by the caller.
func (l *Ledger) ReleaseAsk(r *channel.Run, book sync.Locker) {
	book.Lock()
	defer book.Unlock()
	if k := [2]string{r.MachineID, r.SessionID}; l.asking[k] == r.ID {
		delete(l.asking, k)
	}
}

// Settling reports whether a turn without its last words (unsure) may still be writing them. since is when it first
// looked so, kept by the caller.
func Settling(unsure bool, now time.Time, since *time.Time) bool {
	if !unsure {
		*since = time.Time{}
		return false
	}
	if since.IsZero() || now.Before(*since) {
		*since = now
	}
	return now.Sub(*since) < channel.AnswerSettle
}

// SharedTurn decides about run r's reading rd and the result made of it. The words never stay in res: it becomes the
// neutral line, or nothing when channel_reply already answered the request. unsettled is when the turn first looked
// unfinished, kept by the caller. settle: the turn may still be writing, look again. queued: another run's ask comes
// first. ask: ask for this run's own answer, claimed until ReleaseAsk. None of them, or an ask that cannot be sent: end the run with res.
func (l *Ledger) SharedTurn(r *channel.Run, runs []*channel.Run, rd channel.Reading, res *channel.Result, look channel.Look, unsettled *time.Time) (settle, queued, ask bool) {
	ended := res.End != channel.EndDone
	res.WithholdMixed(look.Lang)
	if l.CloseReplied(r, res) || ended { // stopped or failed: asking would start it again
		return false, false, false
	}
	if !rd.Words && Settling(true, look.Now, unsettled) {
		return true, false, false
	}
	if r.Asked() {
		return false, false, false
	}
	ask = l.ClaimAsk(r, runs)
	return false, !ask, ask
}

// CloseReplied empties a withheld result when channel_reply already answered r's request.
func (l *Ledger) CloseReplied(r *channel.Run, res *channel.Result) bool {
	if !res.Withheld || !l.Replied(r) {
		return false
	}
	res.Answer, res.Note, res.Quiet = "", "", true
	if res.End == channel.EndError {
		res.End = channel.EndDone
	}
	return true
}
