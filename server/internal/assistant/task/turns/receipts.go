package turns

import (
	"context"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
)

// TurnSignal is the supervision signal a turn's outcome raised, and when a supervision message carried it (Told: nil not
// yet). It holds the 12 fields the ledger stores; the delivery target is passed separately and never stored.
type TurnSignal struct {
	Kind      string     `json:"kind"`
	Key       string     `json:"key"`
	Machine   string     `json:"machine,omitempty"`
	Session   string     `json:"session,omitempty"`
	Recipient string     `json:"recipient,omitempty"`
	Detail    string     `json:"detail,omitempty"`
	Handoff   bool       `json:"handoff,omitempty"`
	Told      *time.Time `json:"told,omitempty"`
	// TakenBack: Told stands for a stop (idle) that a heard start took back, or that was dropped because it did not
	// hold just then, before anybody got it. Like any told signal it is not told from the ledger again, so it stays away
	// over new work and a restart; only a judgment that is put back raises it once more. A ledger from before it has
	// none: told.
	TakenBack bool `json:"taken_back,omitempty"`
	// JudgeDown: the supervision signal's judge-down flag, so a replay after a restart is batched as the first telling was.
	JudgeDown  bool `json:"judge_down,omitempty"`
	Unfinished bool `json:"unfinished,omitempty"` // ordinary not_done judgment, never a decision or delivery failure
	Unlinked   bool `json:"agy_unlinked,omitempty"`
	Judged     bool `json:"judged,omitempty"` // what the turn's judgment calls for, not what happened besides
}

// matches reports whether the notice is the same signal as the four identity strings (the delivery target To is not
// stored).
func (sig *TurnSignal) matches(kind, key, recipient, to string) bool {
	return sig != nil && taskapp.TurnSignalMatches(sig.Kind, sig.Key, sig.Recipient, kind, key, recipient, to)
}

// Receipt is one expanded turn signal's identity as the handled marks read it.
type Receipt struct {
	todo, kind, key, recipient, to string
}

// NewReceipt builds one expanded signal receipt.
func NewReceipt(todo, kind, key, recipient, to string) Receipt {
	return Receipt{todo: todo, kind: kind, key: key, recipient: recipient, to: to}
}

// Said is the facts of one supervision signal the ledger reads, projected by the root package without judging whether
// it is suppressed. Stop is the original sigIdle kind; At is the signal's turn time; Scope is the root's turn-scoped
// view before its agent and directive cutoff are attached under the ledger lock.
type Said struct {
	receipt Receipt
	machine string
	session string
	stop    bool
	at      time.Time
	scope   supervisequeue.TurnScoped
}

// NewSaid builds the projected facts of one supervision signal.
func NewSaid(r Receipt, machine, session string, stop bool, at time.Time, scope supervisequeue.TurnScoped) Said {
	return Said{receipt: r, machine: machine, session: session, stop: stop, at: at, scope: scope}
}

// Batch is the projected receipts of a signal batch and one Said per unexpanded original signal. The slices are read
// within the call only.
type Batch struct {
	receipts []Receipt
	scopes   []Said
}

// NewBatch builds a projected signal batch.
func NewBatch(receipts []Receipt, scopes []Said) Batch {
	return Batch{receipts: receipts, scopes: scopes}
}

// anyScoped reports whether a batch carries any turn-scoped signal.
func anyScoped(b Batch) bool {
	for _, scope := range b.scopes {
		if scope.scope.Scoped() {
			return true
		}
	}
	return false
}

// agentOf places g in an agent of the task with agentCount agents: the named session, or the session of the ledger turn
// that keeps the signal or began the stretch a stop is keyed by; nobody for a multi-agent task that cannot place it.
// It is the single rule shared by agentLocked and the retraction snapshot.
func agentOf(g Said, e TaskTurn, agentCount int, canonical func(string) string) supervisequeue.TurnAgent {
	machine, session := g.machine, g.session
	if session == "" && (e.Signal.matches(g.receipt.kind, g.receipt.key, g.receipt.recipient, g.receipt.to) ||
		g.stop && !e.Work.IsZero() && g.receipt.key == e.Work.UTC().Format(time.RFC3339Nano)) {
		machine, session = e.Machine, e.Session
	}
	if canonical != nil {
		machine = canonical(machine)
	}
	return supervisequeue.ScopedTurnAgent(agentCount, machine, session)
}

// agentLocked is the agent g is of, read with the ledger lock held.
func (b *Ledger) agentLocked(g Said, e TaskTurn) supervisequeue.TurnAgent {
	count := 0
	if b.agents != nil {
		count = b.agents(g.receipt.todo)
	}
	var canonical func(string) string
	if b.canonical != nil {
		canonical = b.canonical
	}
	return agentOf(g, e, count, canonical)
}

// scopedLocked is g under its agent and the task/agent directive cutoffs, read with the ledger lock held.
func (b *Ledger) scopedLocked(g Said) supervisequeue.TurnScoped {
	return g.scope.
		Of(b.agentLocked(g, b.doc.Turns[g.receipt.todo])).
		Under(b.doc.Directives[g.receipt.todo], b.doc.AgentDirectives[g.receipt.todo])
}

// RegisterSignal keeps on the ledger that todo's turn raised g (to is the delivery target), before it is told. told: a
// supervision message carried it already, so it is not told again; while the turn's judgment is put back, or what
// follows it is owed since, the signal that judgment raised before is this one under a new key. One taken back before
// anybody got it is told once: the new key replaces it. held: the ledger could not note g, so it is not told yet but
// stays owed.
func (b *Ledger) RegisterSignal(id, to string, g TurnSignal) (told, held bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, owing := b.unnoted[id]
	if !b.loaded && !(owing && b.loadLocked(ctx, false)) {
		if owing {
			b.unnoted[id] = true
		}
		return false, owing
	}
	e, ok := b.doc.Turns[id]
	if !ok {
		return false, false
	}
	sig := e.Signal
	match := sig.matches(g.Kind, g.Key, g.Recipient, to)
	sameHandover := sig != nil && sig.Kind == g.Kind && g.Recipient == "" && sig.Recipient != "" && sig.Key == g.Key
	if sig != nil && sig.Kind == g.Kind && sig.Told != nil && (match || sameHandover || g.Recipient == "" && !sig.TakenBack && (b.again[id] || e.Owed() && (sig.Judged || sig.Kind == supervisequeue.SigReview) && !sig.Told.Before(e.Judged.At))) {
		if !match && !sameHandover {
			next := cloneNotice(sig) // a turn handed out keeps the signal it was read with
			next.Key = g.Key
			e.Signal = next
			b.doc.Turns[id] = e
			_ = b.saveLocked(ctx)
		}
		return true, false
	}
	if !sameHandover && (!match || sig.Handoff != g.Handoff || sig.Unlinked != g.Unlinked) {
		e.Signal = &TurnSignal{Kind: g.Kind, Key: g.Key, Machine: g.Machine, Session: g.Session, Recipient: g.Recipient, Detail: g.Detail, Handoff: g.Handoff,
			JudgeDown: g.JudgeDown, Unfinished: g.Unfinished, Unlinked: g.Unlinked, Judged: owing}
		again := e.Owed() && g.Kind == supervisequeue.SigReview && g.Recipient == "" // raised from the task's state, and again by what the judgment calls for
		if owing {
			e = e.followed()
		}
		b.doc.Turns[id] = e
		held = !b.storeLocked(ctx, func(doc TaskTurnsDoc) bool {
			return doc.Turns[id].Signal.matches(g.Kind, g.Key, g.Recipient, to)
		}) && (owing || again)
		if owing {
			b.unnoted[id] = held
		}
	}
	return false, held
}

// Retarget updates an in-flight handed-over review receipt when an explicit transfer moves the task to a new supervisor
// before the earlier handover was delivered.
func (b *Ledger) Retarget(ctx context.Context, id, recipient string) {
	if id == "" || recipient == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loaded {
		return
	}
	e, ok := b.doc.Turns[id]
	if !ok || e.Signal == nil || e.Signal.Kind != supervisequeue.SigReview || e.Signal.Told != nil || e.Signal.Recipient == "" || e.Signal.Recipient == recipient {
		return
	}
	next := cloneNotice(e.Signal)
	next.Recipient = recipient
	e.Signal = next
	b.doc.Turns[id] = e
	_ = b.saveLocked(ctx)
}

// RememberTold records that the supervisor was told of the turns in handled: matching turn receipts are marked told and
// TurnHandled is updated so late sibling turn-scoped signals for the same turn are suppressed. An untouched ledger with
// no turn-scoped signal in handled is not loaded; otherwise it is read and markLocked runs. A failed write rolls both
// receipts and TurnHandled back.
func (b *Ledger) RememberTold(ctx context.Context, handled Batch) {
	if len(handled.receipts) == 0 && len(handled.scopes) == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loaded && !anyScoped(handled) {
		return
	}
	if !b.loadLocked(ctx, true) {
		return
	}
	b.markLocked(ctx, handled, Batch{}, Batch{}, true)
}

// SettleReceipts marks individual turn signal receipts without waking the supervisor: signals in settled are marked told
// and those in takenBack are marked taken back, without recording TurnHandled sibling suppression. Use this when a stop
// is deferred to a briefing, dropped as outdated/routine-suppressed, mechanically parked, or cleared as a stale outage
// hold so it cannot swallow an explicit sibling report for the same turn. An untouched ledger with no turn-scoped
// signal in either batch is not loaded; a failed write rolls the receipts back.
func (b *Ledger) SettleReceipts(ctx context.Context, settled, takenBack Batch) {
	if len(settled.receipts) == 0 && len(takenBack.receipts) == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loaded && !(anyScoped(settled) || anyScoped(takenBack)) {
		return
	}
	if !b.loadLocked(ctx, true) {
		return
	}
	b.markLocked(ctx, settled, takenBack, Batch{}, false)
}

// ConfirmTold is the strict form used before a confirmed start or resumed stretch discards its durable signals. False
// leaves every form available for retry: neither an unreadable ledger nor a failed told-mark write may make the only
// remaining copy disappear.
func (b *Ledger) ConfirmTold(ctx context.Context, sent, back Batch) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx, false) {
		return false
	}
	return b.markLocked(ctx, sent, back, Batch{}, true)
}

// ConfirmWithdrawal notes that the accepted copies of stops left their queues before any send began: told on the ledger
// since they were queued, they are taken back even though told.
func (b *Ledger) ConfirmWithdrawal(ctx context.Context, stops Batch) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.loadLocked(ctx, false) && b.markLocked(ctx, Batch{}, Batch{}, stops, true)
}

// markLocked writes matching receipts and rolls their in-memory marks back when persistence fails; mu is held. When
// recordHandled is true, the three batches' scopes are merged once for RecordTurnHandled, with the agent and cutoff
// attached inside the lock.
func (b *Ledger) markLocked(ctx context.Context, sent, back, withdrawn Batch, recordHandled bool) bool {
	changed := false
	previous := map[string]*TurnSignal{}
	now := time.Now().UTC()
	mark := func(takenBack, accepted bool) func(Receipt) {
		return func(g Receipt) {
			e, ok := b.doc.Turns[g.todo]
			if !ok || !e.Signal.matches(g.kind, g.key, g.recipient, g.to) {
				return
			}
			told, marked := supervisequeue.ToldMark(e.Signal.Told, e.Signal.TakenBack, takenBack, accepted, now)
			if !marked {
				return
			}
			if _, saved := previous[g.todo]; !saved {
				previous[g.todo] = cloneNotice(e.Signal)
			}
			next := cloneNotice(e.Signal)
			next.Told, next.TakenBack, e.Signal, changed = told, takenBack, next, true
			b.doc.Turns[g.todo] = e
		}
	}
	for _, g := range sent.receipts {
		mark(false, false)(g)
	}
	for _, g := range back.receipts {
		mark(true, false)(g)
	}
	for _, g := range withdrawn.receipts {
		mark(true, true)(g)
	}
	var prevHandled map[string]supervisequeue.TurnHandledMark
	var hadHandled map[string]bool
	if recordHandled {
		scopes := make([]Said, 0, len(sent.scopes)+len(back.scopes)+len(withdrawn.scopes))
		scopes = append(scopes, sent.scopes...)
		scopes = append(scopes, back.scopes...)
		scopes = append(scopes, withdrawn.scopes...)
		var handledChanged bool
		prevHandled, hadHandled, handledChanged = supervisequeue.RecordTurnHandled(&b.doc.TurnHandled, scopes, b.scopedLocked, now)
		changed = changed || handledChanged
	}
	if !changed || b.saveLocked(ctx) == nil {
		return true
	}
	for id, sig := range previous {
		e := b.doc.Turns[id]
		e.Signal = sig // the write did not land: a later confirmation or watch must retry the told-mark
		b.doc.Turns[id] = e
	}
	if recordHandled {
		supervisequeue.RestoreTurnHandled(b.doc.TurnHandled, prevHandled, hadHandled)
	}
	return false
}

// RetractTold releases the ledger reservation for the list whose durable queued copy was removed before delivery.
// Matching kind and key prevents an old queued copy from clearing a newer turn's receipt. An unloaded ledger is not
// read. The handled-mark forget uses the root's un-attributed scope, as before agent cutoffs existed.
func (b *Ledger) RetractTold(ctx context.Context, list Batch) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loaded {
		return
	}
	changed := false
	for _, g := range list.receipts {
		if e, ok := b.doc.Turns[g.todo]; ok && e.Signal.matches(g.kind, g.key, g.recipient, g.to) && e.Signal.Told != nil {
			next := cloneNotice(e.Signal)
			next.Told, next.TakenBack, e.Signal, changed = nil, false, next, true
			b.doc.Turns[g.todo] = e
		}
	}
	if supervisequeue.ForgetTurnHandled(b.doc.TurnHandled, list.scopes, func(g Said) supervisequeue.TurnScoped { return g.scope }) || changed {
		_ = b.saveLocked(ctx)
	}
}

// SignalScope returns g as the ledger reads it: of its agent and under the task/agent directive cutoffs, for the
// deduplication history and retraction matching. A non-scoped signal is returned as projected; when the ledger cannot
// be read, only the agent the signal names is attached and no cutoff is known.
func (b *Ledger) SignalScope(ctx context.Context, g Said) supervisequeue.TurnScoped {
	base := g.scope
	if !base.Scoped() {
		return base
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx, false) {
		return base.Of(b.agentLocked(g, TaskTurn{}))
	}
	return b.scopedLocked(g)
}

// SignalNotice returns g's ledger-attached scope and whether a directive cutoff or a handled sibling already deals
// with it. Queued carries g.queuedCopy; the batch in ctx (of Said) is the queued-notice exception NoticeSuppressed
// applies to an exact sibling admitted with the same delivery.
func (b *Ledger) SignalNotice(ctx context.Context, g Said, queued bool) (supervisequeue.TurnScoped, bool) {
	base := g.scope
	if !base.Scoped() {
		return base, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx, false) {
		return base.Of(b.agentLocked(g, TaskTurn{})), false
	}
	scoped := b.scopedLocked(g)
	suppressed := supervisequeue.NoticeSuppressed(ctx, scoped, b.doc.TurnHandled[g.receipt.todo], queued, b.scopedLocked)
	return scoped, suppressed
}

// RecordDirective records the latest directive/verdict timestamp for id: to agent, or to the whole task when agent
// names nobody (a verdict, the task's only agent). It advances and writes once when it changes.
func (b *Ledger) RecordDirective(ctx context.Context, id string, agent supervisequeue.TurnAgent, at time.Time) {
	if id == "" || at.IsZero() {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx, true) {
		return
	}
	if supervisequeue.NoteTurnDirective(&b.doc.Directives, &b.doc.AgentDirectives, id, agent, at) {
		_ = b.saveLocked(ctx)
	}
}

// DirectiveAt is the cutoff up to which the task's supervisor dealt with what g's agent said.
func (b *Ledger) DirectiveAt(ctx context.Context, g Said) time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	if g.receipt.todo == "" || !b.loadLocked(ctx, false) {
		return time.Time{}
	}
	return supervisequeue.TurnDirectiveCutoff(
		b.doc.Directives[g.receipt.todo], b.doc.AgentDirectives[g.receipt.todo],
		b.agentLocked(g, b.doc.Turns[g.receipt.todo]))
}

// UnknownSignalArmed reports whether the ledger holds an untold signal of kind/key for id. An unreadable ledger counts
// as armed (it cannot prove retraction is a no-op).
func (b *Ledger) UnknownSignalArmed(id, kind, key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(context.Background(), false) {
		return true
	}
	if entry, ok := b.doc.Turns[id]; ok && entry.Signal != nil {
		sig := entry.Signal
		return sig.Kind == kind && sig.Key == key && sig.Told == nil
	}
	return false
}

// RetractionBasis is the detached ledger snapshot a supervised-signal retraction judges against after releasing the
// ledger lock. Its fields are unexported and every read is a value copy.
type RetractionBasis struct {
	entry     TaskTurn
	whole     time.Time
	byAgent   supervisequeue.TurnDirectives
	turnAgent supervisequeue.TurnAgent
	agents    int
	canonical func(string) string
}

// RetractionBasis reads the ledger once (read-only) and returns the snapshot; ok false when it cannot be read.
func (b *Ledger) RetractionBasis(ctx context.Context, id string) (RetractionBasis, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx, false) {
		return RetractionBasis{}, false
	}
	entry := cloneTurn(b.doc.Turns[id])
	count := 0
	if b.agents != nil {
		count = b.agents(id)
	}
	var canonical func(string) string
	if b.canonical != nil {
		canonical = b.canonical
	}
	return RetractionBasis{
		entry:     entry,
		whole:     b.doc.Directives[id],
		byAgent:   b.doc.AgentDirectives[id],
		turnAgent: supervisequeue.NewTurnAgent(canonical(entry.Machine), entry.Session),
		agents:    count,
		canonical: canonical,
	}, true
}

// Notice is an independent copy of the turn's signal, nil when it has none.
func (r RetractionBasis) Notice() *TurnSignal { return cloneNotice(r.entry.Signal) }

// Agent places g's agent against the snapshot turn.
func (r RetractionBasis) Agent(g Said) supervisequeue.TurnAgent {
	return agentOf(g, r.entry, r.agents, r.canonical)
}

// DirectiveAt is the whole-task and agent cutoff for agent.
func (r RetractionBasis) DirectiveAt(agent supervisequeue.TurnAgent) time.Time {
	return supervisequeue.TurnDirectiveCutoff(r.whole, r.byAgent, agent)
}

// Ended reports whether the snapshot turn of agent ended at or after since.
func (r RetractionBasis) Ended(agent supervisequeue.TurnAgent, since time.Time) bool {
	return supervisequeue.TurnEnded(r.turnAgent, r.entry.State != Before, r.entry.At, agent, since)
}

// ToldStartUnknownIDs returns the provisional start ids whose confirmation receipt is durable, sorted. Before the first
// ordinary load it reads the setting into a temporary value without marking the ledger loaded or restoring quiet marks.
func (b *Ledger) ToldStartUnknownIDs(ctx context.Context) ([]string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	doc := b.doc
	if !b.loaded {
		st := b.store()
		if st == nil {
			return nil, true
		}
		var loaded TaskTurnsDoc
		found, err := st.Setting(ctx, Key, &loaded)
		if err != nil {
			b.logf("task turns: %v", err)
			return nil, false
		}
		if !found {
			return nil, true
		}
		doc = loaded
	}
	var ids []string
	for id, entry := range doc.Turns {
		if sig := entry.Signal; sig != nil && sig.Kind == supervisequeue.SigUnjudged && sig.Key == "start-unknown@"+id && sig.Told != nil {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids, true
}

// Replay queues only the still-current, untold ledger signal through enqueue while holding the ledger lock. Recovery can
// wait on inbox I/O while another turn is taken or judged: replay must never use the normal signal path to replace that
// newer ledger entry. covered reports an active outage hold; the deferred ResultID/Outcome and unlinked panes are carried
// as the original queue call did. enqueue receives the notice value, TaskResultID, delivery To and an independent
// unlinked-pane slice; it only registers locally, never sends.
func (b *Ledger) Replay(id string, expected TaskTurn, covered func(string, string, string) bool, enqueue func(TurnSignal, string, string, []UnlinkedPane)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	current, ok := b.doc.Turns[id]
	if !b.loaded || !ok || current.Machine != expected.Machine || current.Session != expected.Session ||
		current.Key != expected.Key || current.Open != expected.Open || !current.Seen.Equal(expected.Seen) {
		return
	}
	sig := current.Signal
	if sig == nil || expected.Signal == nil || sig.Told != nil || *sig != *expected.Signal {
		return
	}
	if covered != nil && covered(id, sig.Kind, sig.Key) {
		return // already folded into an active outage hold; do not replay separately
	}
	// Keep the ledger lock until queued, so an obsolete replay cannot replace a newer pending signal.
	var resultID, to string
	if d := current.DeferredAction(); d != nil && d.ResultID != "" && sig.Kind == supervisequeue.SigReview && sig.Key == taskapp.ResultSignalKey(d) {
		if d.Outcome != "" {
			return
		}
		resultID, to = string(d.ResultID), d.Parent
	}
	var unlinked []UnlinkedPane
	if sig.Unlinked && current.Judged != nil {
		unlinked = append([]UnlinkedPane(nil), current.Judged.Unlinked...)
	}
	if enqueue != nil {
		enqueue(*sig, resultID, to, unlinked)
	}
}
