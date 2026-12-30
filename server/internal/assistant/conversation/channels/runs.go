package channels

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

// live is a run's in-memory live state (not persisted), under the book's lock where it says nothing else.
type live struct {
	progress                                     tryMutex // progress write lock, taken before the book's
	checking                                     tryMutex // one check at a time: the watch loop and a turn's end may both check
	steps                                        []string
	items                                        []proto.Item
	words                                        string // the text it writes now
	stoppedCard                                  string // interrupted card; under progress, so redelivered presses act once
	heldBy                                       string // under checking: card last logged holding the run
	done                                         chan struct{}
	sink                                         any // the state the run's sink keeps, made on first use
	from, upTo                                   int // the run's own message seq once found (0: not yet); upTo last noted
	notes                                        turnread.Progress
	dirty, finished                              bool
	turnWait, shared                             bool // waits for another run's ask; its turn took in another destination's message
	notFound, queued, notified, inFlightNoted    bool // located/missing-receipt/contradiction flags
	receiptRetries                               int  // deadline receipt retries consumed for transient errors
	updated, checked, failing, unsettled, looked time.Time
}

// tryMutex is a mutex the watch loop can try without blocking.
type tryMutex chan struct{}

func newLive() *live {
	return &live{progress: make(tryMutex, 1), checking: make(tryMutex, 1), done: make(chan struct{})}
}
func (m tryMutex) lock()   { m <- struct{}{} }
func (m tryMutex) unlock() { <-m }
func (m tryMutex) tryLock() bool {
	select {
	case m <- struct{}{}:
		return true
	default:
		return false
	}
}

// nextTurn forgets the turn followed so far: the run waits for another one.
func (p *live) nextTurn() {
	p.steps, p.items, p.words, p.notes = nil, nil, "", turnread.Progress{}
	p.from, p.upTo, p.queued, p.shared, p.dirty = 0, 0, false, false, false
}

// Folded is a run whose message a later one's answer covers too, and what was live of it.
type Folded struct {
	b    *Book
	run  *channel.Run
	live *live
	sink any
}

// Run is a copy of the folded run; after Stop it has what its last progress write put on it.
func (f Folded) Run() channel.Run {
	f.b.mu.Lock()
	defer f.b.mu.Unlock()
	return snapshot(f.run)
}

// Sink is the state its sink kept, nil for none.
func (f Folded) Sink() any { return f.sink }

// Stop ends its progress and reports whether this did, or it had none: only then is its sink told. It waits for a
// progress write under way.
func (f Folded) Stop() bool {
	if f.live == nil {
		return true
	}
	f.live.progress.lock()
	defer f.live.progress.unlock()
	f.b.mu.Lock()
	delete(f.b.folding, f.run.ID)
	f.b.mu.Unlock()
	if f.live.finished {
		return false
	}
	f.live.finished = true
	close(f.live.done)
	return true
}

func (b *Book) detachLocked(runs []*channel.Run) []Folded {
	out := make([]Folded, 0, len(runs))
	for _, r := range runs {
		f := Folded{b: b, run: r, live: b.live[r.ID]}
		if f.live != nil {
			f.sink, b.folding[r.ID] = f.live.sink, r
			delete(b.live, r.ID)
		}
		out = append(out, f)
	}
	return out
}

// keptLocked is run id while it is waited for, or its last progress write is still under way after it was folded: that
// write's card has to be closed with it. nil for none.
func (b *Book) keptLocked(id string) *channel.Run {
	if r := channelpace.FindRun(b.st.Runs, id); r != nil {
		return r
	}
	return b.folding[id]
}

func snapshot(r *channel.Run) channel.Run { return channelpace.RunSnapshots([]*channel.Run{r}, "")[0] }

// Runs are copies of the runs channel id waits for ("" for every channel's).
func (b *Book) Runs(id string) []channel.Run {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadStateLocked(context.Background())
	return channelpace.RunSnapshots(b.st.Runs, id)
}

// Run is a copy of run id as it is in memory, false when nothing waits for it.
func (b *Book) Run(id string) (channel.Run, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if r := channelpace.FindRun(b.st.Runs, id); r != nil {
		return snapshot(r), true
	}
	return channel.Run{}, false
}

// Waiting counts what channel id waits for.
func (b *Book) Waiting(id string) channel.Waiting {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadStateLocked(context.Background())
	return channelpace.WaitingFor(b.st.Runs, b.st.Asks, id)
}

// Start waits for r's answer, which covers the runs before it that go to the same place, and has it followed. With at,
// only while that binding is current.
func (b *Book) Start(r *channel.Run, at *channelpace.Binding) {
	if r.MachineID == "" || r.SessionID == "" {
		b.host.Logf("channels: %s: no conversation to follow", r.ID)
		return
	}
	run := snapshot(r)
	folded, ok := b.record(&run, at)
	if ok {
		b.follow(&run, folded)
	}
}

func (b *Book) record(run *channel.Run, at *channelpace.Binding) ([]Folded, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadStateLocked(context.Background())
	if at != nil && !b.currentLocked(*at) {
		return nil, false
	}
	runs, old := channelpace.FoldRuns(run, b.st.Runs, b.marks.Answering)
	b.st.Runs = runs
	folded := b.detachLocked(old)
	_ = b.saveStateLocked()
	return folded, true
}

func (b *Book) follow(run *channel.Run, folded []Folded) {
	t := b.turnOf(run)
	b.host.Follow(t, folded)
	go b.host.Watch(t)
}

// Lost are the runs nothing follows, after a restart or a watcher that ended.
func (b *Book) Lost() []*Turn {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadStateLocked(context.Background())
	var out []*Turn
	for _, r := range channelpace.LostRuns(b.st.Runs, func(id string) bool { return b.live[id] != nil }) {
		out = append(out, b.turnOf(r))
	}
	return out
}

// TurnEnded are the runs a turn's end on a conversation may answer, looked at again at once, and whether any still
// waits for this turn.
func (b *Book) TurnEnded(ctx context.Context, machine, session string) (ids []string, active bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadStateLocked(ctx)
	return channelpace.TurnEndedRuns(b.st.Runs, machine, session, b.lookAgainLocked)
}

func (b *Book) lookAgainLocked(id string) {
	if p := b.live[id]; p != nil {
		p.checked = time.Time{}
	}
}

// AnsweredWithin reports whether a run waits for the conversation's turn, or was answered within window.
func (b *Book) AnsweredWithin(ctx context.Context, machine, session string, window time.Duration) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadStateLocked(ctx)
	return channelpace.HasActiveRun(b.st.Runs, machine, session) || b.marks.AnsweredWithin(machine, session, window, b.now())
}

// KeptDelivered notes that a message kept for its conversation went in: its runs are looked at again.
func (b *Book) KeptDelivered(ctx context.Context, machine, session, message string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadStateLocked(ctx)
	ids := channelpace.MarkKeptDelivered(b.st.Runs, machine, session, message, b.now())
	for _, id := range ids {
		b.lookAgainLocked(id)
	}
	if len(ids) > 0 {
		_ = b.saveStateLocked()
	}
}

// KeptRef is the channel and the chat's id of a message kept for its conversation, false for none that waits.
func (b *Book) KeptRef(ctx context.Context, machine, session, message string) (ch, ref string, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadStateLocked(ctx)
	return channelpace.KeptRunRef(b.st.Runs, machine, session, message)
}

// TopicStarting holds the topic tools of message, whose conversation is being started, until the returned func.
func (b *Book) TopicStarting(message string) (started func()) {
	done := make(chan struct{})
	b.mu.Lock()
	defer b.mu.Unlock()
	b.topicStarting[message] = done
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(b.topicStarting, message)
		close(done)
	}
}

// TopicStarted waits for message's conversation to be started; false when ctx ends first.
func (b *Book) TopicStarted(ctx context.Context, message string) bool {
	b.mu.Lock()
	pending := b.topicStarting[message]
	b.mu.Unlock()
	if pending == nil {
		return true
	}
	select {
	case <-pending:
		return true
	case <-ctx.Done():
		return false
	}
}

// DecidingTopic is the run of a message the main conversation decides about.
func (b *Book) DecidingTopic(ctx context.Context, machine, session, message string) (channel.Run, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadStateLocked(ctx)
	return channelpace.DecidingTopicRun(b.st.Runs, machine, session, message)
}

// Recalled is what taking a message out of its run left to do.
type Recalled struct {
	turn    *Turn
	message channel.Folded
	others  bool
	located bool
	pending bool
	ids     []string
}

// Turn is the run the message was in.
func (r Recalled) Turn() *Turn { return r.turn }

// Message is the message taken out of a run that still answers others; false when the whole run was recalled.
func (r Recalled) Message() (channel.Folded, bool) { return r.message, r.others }

// Unread reports whether the run waits for its receipt.
func (r Recalled) Unread() bool { return r.pending }

// Located reports whether its message was seen in the conversation.
func (r Recalled) Located() bool { return r.located }

// Messages are the client ids of the run's messages.
func (r Recalled) Messages() []string { return r.ids }

// Recall takes the message the chat app calls ref (message is its client id) out of the run answering it; false when
// none does, or its answer is going out or went already.
func (b *Book) Recall(ch, ref, message string) (Recalled, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadStateLocked(context.Background())
	r := channelpace.FindRecalledRun(b.st.Runs, ch, ref)
	if r == nil || r.Held || r.Recalled || b.marks.Answering(r.ID) {
		return Recalled{}, false
	}
	out := Recalled{turn: b.turnOf(r)}
	if gone, ok := r.Unfold(ref, message); ok {
		b.marks.NoteRequests(r, b.now(), message)
		_ = b.saveStateLocked()
		out.message, out.others = gone, true
		return out, true
	}
	r.Recalled = true
	_ = b.saveStateLocked()
	p := b.live[r.ID]
	out.located, out.pending, out.ids = p != nil && p.from != 0, r.ReceiptPending, slices.Clone(r.MsgIDs)
	return out, true
}

// Exts are run r's extension values of keys: what is kept of it now, else as r, a copy, has them.
func (b *Book) Exts(r *channel.Run, keys ...string) map[string]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if kept := b.keptLocked(r.ID); kept != nil {
		r = kept
	}
	return channelpace.ExtValues(r, keys...)
}

// SetExt keeps an extension value on run r and on r, the caller's copy.
func (b *Book) SetExt(r *channel.Run, key, value string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if kept := b.keptLocked(r.ID); kept != nil && kept != r {
		channelpace.SetExt(kept, key, value)
	}
	channelpace.SetExt(r, key, value)
	_ = b.saveStateLocked()
}

// SinkState is the state run id's sink keeps, made by make on first use, and what is closed when the run ends. With
// kept, only while the run waits. false when it is not live.
func (b *Book) SinkState(id string, kept bool, make func() any) (state any, done <-chan struct{}, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p := b.live[id]
	if p == nil || kept && channelpace.FindRun(b.st.Runs, id) == nil {
		return nil, nil, false
	}
	if p.sink == nil {
		p.sink = make()
	}
	return p.sink, p.done, true
}

// StageExts has ext on run id in memory while state is its sink's and still holds; Save writes it. live says that it
// did, kept that the run still waits.
func (b *Book) StageExts(id string, state any, still func() bool, ext map[string]string) (live, kept bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p := b.live[id]
	if p == nil || p.sink != state || !still() {
		return false, false
	}
	r := channelpace.FindRun(b.st.Runs, id)
	if r == nil {
		return true, false
	}
	if r.Ext == nil {
		r.Ext = map[string]string{}
	}
	maps.Copy(r.Ext, ext)
	return true, true
}

// Save writes the runs with what StageExts put on them.
func (b *Book) Save() {
	b.mu.Lock()
	defer b.mu.Unlock()
	_ = b.saveStateLocked()
}

// Items are copies of the process items of run id's turn, false when it is not live.
func (b *Book) Items(id string) ([]proto.Item, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p := b.live[id]
	if p == nil {
		return nil, false
	}
	return channelpace.CopyItems(p.items), true
}

// Steps are the tool-call lines of run id's turn.
func (b *Book) Steps(id string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if p := b.live[id]; p != nil {
		return channelpace.CopyStrings(p.steps)
	}
	return nil
}

// Progress is what the card of run, a copy, shows of its turn. keptWaiting, asked outside the lock and only when it matters,
// says whether one of its messages still waits to go in.
func (b *Book) Progress(run channel.Run, keptWaiting func(session string, messages []string) bool) assistantwire.RunProgress {
	b.mu.Lock()
	v := assistantwire.RunProgress{Now: b.now()}
	p := b.live[run.ID]
	if p == nil {
		b.mu.Unlock()
		return v
	}
	v = p.notes.Snapshot(b.now())
	if r := channelpace.FindRun(b.st.Runs, run.ID); r != nil {
		run = snapshot(r)
	}
	from, queued := p.from, p.queued
	hasActivity := len(p.items) > 0 || p.words != "" || p.notes.HasCalls()
	b.mu.Unlock()
	kept := !run.ReceiptPending && from == 0 && !queued && !run.Seen && len(run.MsgIDs) > 0 && keptWaiting(run.SessionID, run.MsgIDs)
	v.Waiting = channelpace.RunWaitingState(run.ReceiptPending, from, queued, run.Seen, hasActivity, kept)
	return v
}

// Interruptible is the live run match takes that /stop may still interrupt, nil for none. match runs under the lock.
func (b *Book) Interruptible(match func(*channel.Run) bool) func(session proto.Session, interrupt func(card string) string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	i := channelpace.SelectInterruptible(b.st.Runs, match)
	if i < 0 {
		return nil
	}
	run := b.st.Runs[i]
	p := b.live[run.ID]
	if p == nil {
		return nil
	}
	return func(session proto.Session, interrupt func(string) string) {
		p.progress.lock()
		defer p.progress.unlock()
		if b.interruptCurrent(run, p, session, match) {
			p.stoppedCard = interrupt(p.stoppedCard)
		}
	}
}

func (b *Book) interruptCurrent(run *channel.Run, p *live, session proto.Session, match func(*channel.Run) bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return channelpace.InterruptCurrent(run, session, slices.Contains(b.st.Runs, run), b.live[run.ID] == p,
		match, b.marks.Answering(run.ID), p.finished, p.failing)
}
