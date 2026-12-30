package channels

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Turn is one run the assistant follows until it is answered. It names that very run and its live progress: another
// run with the same id, put in its place meanwhile, is not it.
type Turn struct {
	b    *Book
	run  *channel.Run
	live *live // nil until Watch
}

func (b *Book) turnOf(r *channel.Run) *Turn { return &Turn{b: b, run: r} }

// Turn is run id with its live progress, false while it has none.
func (b *Book) Turn(id string) (*Turn, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r, p := channelpace.FindRun(b.st.Runs, id), b.live[id]
	if r == nil || p == nil {
		return nil, false
	}
	return &Turn{b: b, run: r, live: p}, true
}

// ID is the run's id; Channel, Machine and Session are where it came from and goes to. None of them changes.
func (t *Turn) ID() string { return t.run.ID }

// Channel is the channel the message came from.
func (t *Turn) Channel() string { return t.run.Channel }

// Machine is the computer of its conversation.
func (t *Turn) Machine() string { return t.run.MachineID }

// Session is its conversation.
func (t *Turn) Session() string { return t.run.SessionID }

// Run is a copy of the run as it is now.
func (t *Turn) Run() channel.Run {
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	return snapshot(t.run)
}

// Watch gives the run its live progress; false when it is followed already, or is no longer waited for.
func (t *Turn) Watch() bool {
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	if t.b.live[t.run.ID] != nil || !slices.Contains(t.b.st.Runs, t.run) {
		return false
	}
	t.live = newLive()
	t.b.live[t.run.ID] = t.live
	return true
}

// Done is closed when the run ends.
func (t *Turn) Done() <-chan struct{} { return t.live.done }

// Dropped reports whether the run is no longer waited for (unbound, folded into a later message), and then takes its
// progress away and returns the state its sink kept.
func (t *Turn) Dropped() (sink any, dropped bool) {
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	if channelpace.FindRun(t.b.st.Runs, t.run.ID) != nil {
		return nil, false
	}
	if t.b.live[t.run.ID] == t.live {
		delete(t.b.live, t.run.ID)
	}
	return t.live.sink, true
}

// ---- progress ----

// TryProgress takes the run's progress for one write until release; false while another holds it.
func (t *Turn) TryProgress() (release func(), ok bool) {
	if !t.live.progress.tryLock() {
		return nil, false
	}
	return t.live.progress.unlock, true
}

// HoldProgress waits for a progress write under way and keeps others out until release; false when the run ended.
func (t *Turn) HoldProgress() (release func(), ok bool) {
	t.live.progress.lock()
	return t.live.progress.unlock, !t.live.finished
}

// UnconfirmedDue says, inside TryProgress, whether the owner is to be told now that their message's receipt is still
// looked for, and whether the channel stops showing that it types.
func (t *Turn) UnconfirmedDue() (replyTo string, stopTyping, due bool) {
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	now := t.b.now()
	if t.live.notified || t.live.finished || t.run.Recalled || now.Sub(t.live.updated) < channel.TypingEvery {
		return "", false, false
	}
	t.live.updated = now
	return t.run.ReplyTo, channel.ActiveAnswers(t.b.st.Runs, t.run.Channel) == 0, true
}

// Told notes, inside TryProgress, whether that reached the owner.
func (t *Turn) Told(reached bool) { t.live.notified = reached }

// TypingDue says whether the channel is to show that it types again; Typed notes that it did, at the time returned.
func (t *Turn) TypingDue() (now time.Time, due bool) {
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	now = t.b.now()
	return now, !t.live.finished && now.Sub(t.live.updated) >= channel.TypingEvery
}

// Typed notes when the channel last showed something of the run.
func (t *Turn) Typed(at time.Time) {
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	t.live.updated = at
}

// Shown is what a progress message shows.
type Shown struct {
	steps []string
	words string
	took  time.Duration
}

// Visit tells v how long it took so far, the tool calls and the text it writes now.
func (s Shown) Visit(v func(took time.Duration, steps []string, words string)) {
	v(s.took, s.steps, s.words)
}

// ShowDue is what the progress message of a run started then shows, when it is due: its first one after a while, an
// existing one when something changed, or when nothing did for idle.
func (t *Turn) ShowDue(existing bool, started time.Time, after, idle time.Duration) (Shown, bool) {
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	p, now := t.live, t.b.now()
	due := !p.finished && (!existing && now.Sub(started) >= after ||
		existing && (p.dirty && now.Sub(p.updated) >= channel.ProgressEvery || now.Sub(p.updated) >= idle))
	if !due {
		return Shown{}, false
	}
	p.dirty, p.updated = false, now
	return Shown{steps: append([]string{}, p.steps...), words: p.words, took: now.Sub(started)}, true
}

// Arrived notes new items of a conversation in the runs that follow it, and returns the held runs an ordinary message
// of the user's took the conversation from.
func (b *Book) Arrived(l i18n.Lang, machine, session string, items []proto.Item) (unrelated []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.live) == 0 {
		return nil
	}
	for _, r := range b.st.Runs {
		if r.MachineID != machine || r.SessionID != session {
			continue
		}
		if p := b.live[r.ID]; p != nil {
			b.marks.Relate(r, b.st.Runs)
			if p.note(l, r, items, b.now()) {
				unrelated = append(unrelated, r.ID)
			}
		}
	}
	return unrelated
}

// Writing notes the text a conversation writes now. A delta names a conversation, not a request: a run waits for its
// own input before it shows any, and a passive receipt watch stays off the live stream.
func (b *Book) Writing(machine, session, text string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.live) == 0 {
		return
	}
	for _, r := range b.st.Runs {
		if r.MachineID == machine && r.SessionID == session {
			if p := b.live[r.ID]; p != nil && !r.ReceiptPending && p.from != 0 && !p.queued && !p.shared && p.words != text {
				p.words, p.dirty = text, true
			}
		}
	}
}

// itemsMost bounds the process items kept for a run's agent message.
const itemsMost = 2000

// note notes a run's new items as its steps, only from its own message on: a message queued behind another
// turn would show that turn's steps. It reports an ordinary user item that supersedes a held run, before any of that
// turn's text can become channel progress.
func (p *live) note(l i18n.Lang, r *channel.Run, items []proto.Item, now time.Time) bool {
	if r.ReceiptPending {
		// A notification can wake a read, never supply the answer by itself.
		for _, it := range items {
			if it.TurnDuration != nil || it.Kind == "turn_duration" || it.ClientMsgID != "" && slices.Contains(r.MsgIDs, it.ClientMsgID) {
				p.checked = time.Time{}
				break
			}
		}
		return false
	}
	if p.from != 0 {
		items = slices.DeleteFunc(slices.Clone(items), func(it proto.Item) bool { return it.Seq <= p.upTo })
		if r.Held && channel.UnrelatedHeldTurn(items) {
			return true
		}
	} else {
		after := slices.DeleteFunc(slices.Clone(items), func(it proto.Item) bool { return it.Seq <= r.Base })
		if r.Held && channel.UnrelatedHeldTurn(after) {
			return true
		}
		if i, ok := r.Find(after, nil); ok && len(after) > 0 {
			items, p.from = after[i:], max(after[i].Seq, 1)
		} else if len(r.MsgIDs) > 0 {
			// After a transcript renumber or seq shrink, the run's own message can land at or before r.Base.
			// Match only by exact client_msg_id so earlier turns are never mistaken for this run's progress.
			i := slices.IndexFunc(items, func(it proto.Item) bool {
				return it.ClientMsgID != "" && slices.Contains(r.MsgIDs, it.ClientMsgID)
			})
			if i < 0 {
				return false
			}
			items, p.from = items[i:], max(items[i].Seq, 1)
		} else {
			return false
		}
		p.queued = items[0].Queued
	}
	for _, it := range items {
		p.upTo = it.Seq
		if p.shared = p.shared || r.TakesInElsewhere(it); p.shared {
			p.words = "" // from here on it is written for others too
			continue
		}
		p.notes.Record(l, it, now)
		if st := turnread.BotStep(l, it); st != "" {
			p.steps = append(p.steps, st)
			p.dirty = true
		}
		if turnread.CotItem(it) && len(p.items) < itemsMost {
			p.items = append(p.items, it)
			p.dirty = true
		}
		if it.Kind == proto.KindText && it.Role == "assistant" {
			p.words = ""
		}
	}
	if len(p.steps) > 200 {
		p.steps = p.steps[len(p.steps)-200:]
	}
	return false
}

// LocateDue is a copy of the run when its message is to be looked for in the conversation, because the items followed
// have not shown it (it went in before the run followed the conversation, or the assistant restarted).
func (t *Turn) LocateDue() (channel.Run, bool) {
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	now := t.b.now()
	if t.live.from != 0 || now.Sub(t.live.looked) < channel.ProgressEvery {
		return channel.Run{}, false
	}
	t.live.looked = now
	return snapshot(t.run), true
}

// Read notes the items after the run's base and reports whether its message was among them.
func (t *Turn) Read(l i18n.Lang, items []proto.Item) (located bool) {
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	t.b.marks.Relate(t.run, t.b.st.Runs)
	t.live.note(l, t.run, items, t.b.now())
	return t.live.from != 0
}

// ReadNamed notes the items found by the ids of the run's messages.
func (t *Turn) ReadNamed(l i18n.Lang, items []proto.Item) {
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	t.live.note(l, t.run, items, t.b.now())
}

// ---- the turn's end ----

// TryCheck takes the run for one check until release; false while another is on it.
func (t *Turn) TryCheck() (release func(), ok bool) {
	if !t.live.checking.tryLock() {
		return nil, false
	}
	return t.live.checking.unlock, true
}

// StillGoing notes that the conversation works or waits (again): a later read of its end settles afresh.
func (t *Turn) StillGoing() {
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	t.live.unsettled = time.Time{}
}

// HeldBy notes, inside TryCheck, the card that holds the run's turn; false when that was noted before.
func (t *Turn) HeldBy(card string) bool {
	was := t.live.heldBy
	t.live.heldBy = card
	return was != card
}

// FirstInFlight notes, inside TryCheck, that the transcript ends in a tool call while the session is idle; false when
// that was noted before.
func (t *Turn) FirstInFlight() bool {
	was := t.live.inFlightNoted
	t.live.inFlightNoted = true
	return !was
}

// Check judges the run by look, seen now, and returns that look, a copy of the run, what to do, and whether it waits
// for the answer another run asked for in the same conversation.
func (t *Turn) Check(look channel.Look) (_ channel.Look, run channel.Run, step channel.Step, waits bool) {
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	look.Now = t.b.now()
	step = t.run.Check(look)
	t.b.marks.Relate(t.run, t.b.st.Runs)
	return look, snapshot(t.run), step, t.live.turnWait && t.b.marks.AskOutstanding(t.run, t.b.st.Runs)
}

// lookEvery is how often a run is read whose end was not seen, or whose message was not there last time.
const lookEvery = 10 * time.Second

// ReadDue reports whether the turn of a run whose end was seen is to be read now, and notes that it is.
func (t *Turn) ReadDue(seen bool, now time.Time) bool {
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	if (!seen || t.live.notFound) && now.Sub(t.live.checked) < lookEvery {
		return false
	}
	t.live.checked = now
	return true
}

// ReceiptDue reports whether the receipt of the run is to be read now. The first deadline look runs at once;
// subsequent deadline retries after a transient error are throttled by lookEvery.
func (t *Turn) ReceiptDue(last bool, now time.Time) bool {
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	if (!last || t.live.receiptRetries > 0) && now.Sub(t.live.checked) < lookEvery {
		return false
	}
	t.live.checked = now
	return true
}

// RetryReceiptDeadline consumes one deadline retry attempt for a transient receipt read error and reports whether
// retries remain (callers terminate once exhausted).
func (t *Turn) RetryReceiptDeadline(maxRetries int) bool {
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	if t.live.receiptRetries >= maxRetries {
		return false
	}
	t.live.receiptRetries++
	return true
}

// Found notes whether a read found the run's message, and reports whether its items showed it already.
func (t *Turn) Found(found bool) (located bool) {
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	t.live.notFound = !found
	return t.live.from != 0
}

// AwaitReceipt has the run only look for its receipt from now on; false when it was recalled or is not live any more.
func (t *Turn) AwaitReceipt() bool {
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	if t.b.live[t.run.ID] != t.live || t.run.Recalled {
		return false
	}
	t.run.ReceiptPending = true
	t.live.words, t.live.updated = "", time.Time{}
	_ = t.b.saveStateLocked()
	return true
}

// Shared judges a turn whose words speak to other destinations too: it settles first, waits for another run's ask, or
// asks for its own answer.
func (t *Turn) Shared(run channel.Run, rd channel.Reading, res *channel.Result, look channel.Look) (settle, queued, ask bool) {
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	settle, queued, ask = t.b.marks.SharedTurn(&run, t.b.st.Runs, rd, res, look, &t.live.unsettled)
	t.live.turnWait = queued
	if settle {
		t.live.checked = time.Time{}
	} else {
		t.live.steps, t.live.items = nil, nil // its process is not this run's to show either
	}
	return settle, queued, ask
}

// Settling reports whether an end that may be read too early (unsure) is read again first.
func (t *Turn) Settling(unsure bool, now time.Time) bool {
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	settling := channelpace.Settling(unsure, now, &t.live.unsettled)
	if unsure {
		t.live.checked = time.Time{}
	}
	return settling
}

// ClaimAsk claims asking the conversation for the run's answer, unless it was asked once; false while another run's
// ask is out, whose answer it waits for. A claim ends with ReleaseAsk.
func (t *Turn) ClaimAsk(asked bool) bool {
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	t.live.turnWait = !asked && !t.b.marks.ClaimAsk(t.run, t.b.st.Runs)
	return !t.live.turnWait
}

// ReleaseAsk ends the claim.
func (t *Turn) ReleaseAsk() { t.b.marks.ReleaseAsk(t.run, &t.b.mu) }

// AskedAgain has the run wait for the answer asked for in message id, read as rd so far.
func (t *Turn) AskedAgain(rd channel.Reading, id, probe string) {
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	p := t.live
	t.b.marks.NoteRequests(t.run, t.b.now())
	t.run.AskAgainIn(rd.Last, rd.History, rd.Rescanned, id, probe, t.b.now().UTC())
	if rd.Mixed {
		p.nextTurn() // the new turn is this run's own to show
	} else if p.shared { // so is this one, after what the run showed of its turn before it was shared
		p.from, p.upTo, p.shared = 0, 0, false
	}
	p.words, p.queued = "", false
	p.unsettled, p.checked, p.notFound = time.Time{}, time.Time{}, false
	_ = t.b.saveStateLocked()
}

// Replied closes res without an answer when the conversation replied in the chat itself.
func (t *Turn) Replied(res *channel.Result) {
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	t.b.marks.CloseReplied(t.run, res)
}

// ---- the answer ----

// BeginAnswer marks the run's answer as going out until EndAnswer, so no later message folds it in; false, and nothing
// marked, when it has no live progress. It is marked before HoldProgress: a progress write may take a while, and a
// message that came in that time folded the run in and the same answer went out twice.
func (t *Turn) BeginAnswer() bool {
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	p := t.b.live[t.run.ID]
	if p == nil {
		return false
	}
	t.live = p
	t.b.marks.SetAnswering(t.run.ID, true)
	return true
}

// EndAnswer ends BeginAnswer.
func (t *Turn) EndAnswer() {
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	t.b.marks.SetAnswering(t.run.ID, false)
}

// Answering is a copy of the run its answer is made from, and when.
func (t *Turn) Answering() (channel.Run, time.Time) {
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	return snapshot(t.run), t.b.now()
}

// TryAgain notes that the answer failed at now; true while it is worth trying again, within most of the first failure.
func (t *Turn) TryAgain(now time.Time, most time.Duration) bool {
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	if t.live.failing.IsZero() {
		t.live.failing = now
	}
	t.live.checked = time.Time{} // the next look reads again at once
	return now.Sub(t.live.failing) < most
}

// agentMessageExts are what a run keeps of its turn's agent message: the next turn gets its own.
var agentMessageExts = []string{"card", "cot", "cot_msg", "cot_para", "cot_calls", "cot_done", "cot_off", "cot_answer"}

// Answered ends the run at now, or, for a held result, keeps it for the turn its background work starts. It runs
// inside HoldProgress and reports whether the channel still waits for other answers.
func (t *Turn) Answered(res *channel.Result, now time.Time) (others bool) {
	b, p, r := t.b, t.live, t.run
	b.mu.Lock()
	defer b.mu.Unlock()
	p.failing = time.Time{}
	if res.Held {
		r.HoldIn(res.Last, res.History, res.Rescanned, now.UTC())
		p.unsettled = time.Time{}
		for _, k := range agentMessageExts {
			delete(r.Ext, k)
		}
		p.nextTurn()
		if n, ok := p.sink.(interface{ NextTurn() }); ok {
			n.NextTurn() // the sink's agent message of the turn goes with it
		}
	} else {
		b.marks.NoteRequests(r, now)
		p.finished = true
		delete(b.live, r.ID)
		b.st.Runs = slices.DeleteFunc(b.st.Runs, func(o *channel.Run) bool { return o == r })
		if r.MarksAnswered(res) {
			b.marks.MarkAnswered(r.MachineID, r.SessionID, now)
		}
	}
	others = channel.ActiveAnswers(b.st.Runs, r.Channel) > 0
	_ = b.saveStateLocked()
	if !res.Held {
		close(p.done)
	}
	return others
}
