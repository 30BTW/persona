package acceptance

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/directionwake"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	acceptanceKey       = "assistant.acceptance"
	outsideDecisionsKey = "assistant.outside_decisions"
)

// Host is what the book asks of the service that has it.
type Host interface {
	// Settings is the store of the moment (nil: none, and the book lives in memory only).
	Settings() roundbind.RoundStore
	// WaitsChanged hears that what is held for a briefing may have changed (#39237).
	WaitsChanged()
	// TaskSaved hears of a to-do row that was written together with an outside action's answer.
	TaskSaved(row db.TodoRow)
}

// Book is every task's round: what its owner is asked to verify, acknowledge or decide, and the outside decisions
// asked through the same cards, saved together. Each operation checks the round it is meant for, changes it, saves it
// and undoes the change when the save fails, all under one hold of the lock; what follows (cards, pushes, sends) is the
// caller's, after it returns. The lock is below a task's turn and above the to-do lock.
type Book struct {
	host   Host
	turns  turns
	rework sync.Map // task ID -> *reworkWait
	gate   *roundbind.Judging
	logf   func(string, ...any)

	raising    sync.Mutex // serializes outside raises and their caller refs; before a turn and mu
	mu         sync.Mutex
	loaded     bool
	asks       map[string]*Ask             // by to-do id
	outside    map[string]*OutsideDecision // by outside decision id
	originSent map[string]bool             // in-process idempotency guard for origin-channel result delivery
	unsent     directionwake.Said          // the pushes that did not go out, as logged
	// replaced keeps the answers that are still on their way when their round ends.
	replaced agentdelivery.Replaced
}

// NewBook writes through gate, the gate of task supervision's writes: nothing once it is stopped for good.
func NewBook(host Host, gate *roundbind.Judging, logf func(string, ...any)) *Book {
	return &Book{host: host, gate: gate, logf: logf}
}

// BeginTurn waits for task's turn: answering, dismissing, putting off, withdrawing and accepting go one at a time per
// task. It is taken before the book's lock and the to-do lock, never under either.
func (b *Book) BeginTurn(task string) *Turn { return b.turns.Begin(task) }

// TryTurn takes task's turn unless somebody has it: for what must not queue behind the send of the same answer.
func (b *Book) TryTurn(task string) (*Turn, bool) { return b.turns.TryBegin(task) }

// ---- reading ----

// Loaded says that the book was read; Ready reads it if it was not, and is false when that fails.
func (b *Book) Loaded() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.loaded
}

func (b *Book) Ready(ctx context.Context) bool {
	defer b.mu.Unlock()
	return b.lock(ctx)
}

// Ask is task's round as it is now (false: none, or a claim still going out).
func (b *Book) Ask(task string) (Ask, bool) {
	a, _, ok := b.Read(task)
	return a, ok
}

// Read is the three-state form of Ask. readable is false when the book could not be read, which is not evidence that no
// owner card exists: callers that would spend a once-per-round marker on that conclusion must hold off and retry. The
// read is not the caller's to cancel, since everybody after it has the book from it.
func (b *Book) Read(task string) (ask Ask, readable, ok bool) {
	defer b.mu.Unlock()
	if !b.lock(context.Background()) {
		return Ask{}, false, false
	}
	a := b.asks[task]
	if a == nil || a.AskedAt.IsZero() {
		return Ask{}, true, false
	}
	return a.clone(), true, true
}

// DecisionPending says that task has a decision for the owner, the one behind a claim included, or that it cannot be
// told whether it has.
func (b *Book) DecisionPending(task string, t Task) bool {
	defer b.mu.Unlock()
	if !b.lock(context.Background()) {
		return true
	}
	a := b.asks[task]
	if a != nil && a.prepared != nil {
		a = a.prepared
	}
	return a != nil && a.Open(t) && !a.Ended(t, "")
}

// CardTask finds the to-do of the card with one of ids, and whether the card belongs to an earlier round of it.
func (b *Book) CardTask(ids ...string) (task string, earlier bool) {
	defer b.mu.Unlock()
	if !b.lock(context.Background()) {
		return "", false
	}
	has := func(cards []string) bool {
		return slices.ContainsFunc(cards, func(card string) bool { return card != "" && slices.Contains(ids, card) })
	}
	for id, a := range b.asks {
		if has(a.Messages) {
			return id, false
		}
	}
	for id, a := range b.asks {
		if has(a.Earlier) {
			return id, true
		}
	}
	return "", false
}

// Concerns says that words of the owner's at at are about task's round, or the claim of one still going out.
func (b *Book) Concerns(ctx context.Context, task string, at time.Time, t Task) bool {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return false
	}
	a := b.asks[task]
	return a != nil && at.After(a.AskedAt) && !a.Stale(t)
}

// pick is a copy of each round wanted says.
func (b *Book) pick(wanted func(id string, a *Ask) bool) map[string]Ask {
	out := map[string]Ask{}
	for id, a := range b.asks {
		if wanted(id, a) {
			out[id] = a.clone()
		}
	}
	return out
}

// Waiting are the rounds asked and not passed, of tasks alone unless it is nil; with blocked, also those whose recorded
// answer the Agent's computer refused (#25490). false: the book could not be read.
func (b *Book) Waiting(ctx context.Context, tasks map[string]bool, blocked bool) (map[string]Ask, bool) {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return nil, false
	}
	return b.pick(func(id string, a *Ask) bool {
		return (tasks == nil || tasks[id]) && !a.AskedAt.IsZero() && (a.AcceptedAt.IsZero() || blocked && a.Blocked())
	}), true
}

// Passed are the rounds asked since and passed.
func (b *Book) Passed(ctx context.Context, since time.Time) map[string]Ask {
	defer b.mu.Unlock()
	b.lock(ctx)
	return b.pick(func(_ string, a *Ask) bool { return !a.AskedAt.Before(since) && !a.AcceptedAt.IsZero() })
}

// Decided are the decisions settled since by an answer, a default or a withdrawal.
func (b *Book) Decided(ctx context.Context, since time.Time) map[string]Ask {
	defer b.mu.Unlock()
	b.lock(ctx)
	return b.pick(func(_ string, a *Ask) bool {
		return a.IsDecision() && !a.Superseded && !a.BySupervisor && !a.ByAssistant && !a.AcceptedAt.IsZero() && !a.AcceptedAt.Before(since)
	})
}

// HeldSince is when each decision held for a briefing was asked.
func (b *Book) HeldSince() map[string]time.Time {
	defer b.mu.Unlock()
	b.lock(context.Background())
	held := map[string]time.Time{}
	for id, a := range b.asks {
		if a.Held() {
			held[id] = a.AskedAt
		}
	}
	return held
}

// due is when each round wanted says was asked, for a sweep: it judges that round and no later one.
func (b *Book) due(ctx context.Context, wanted func(*Ask) bool) map[string]time.Time {
	defer b.mu.Unlock()
	b.lock(ctx)
	due := map[string]time.Time{}
	for id, a := range b.asks {
		if wanted(a) {
			due[id] = a.AskedAt
		}
	}
	return due
}

// CardsDue, RemindersDue and DeadlinesDue are the rounds a sweep has a card, today's reminder or a passed deadline to
// see to, and when each was asked.
func (b *Book) CardsDue(ctx context.Context) map[string]time.Time {
	return b.due(ctx, (*Ask).CardDue)
}

func (b *Book) RemindersDue(ctx context.Context, today time.Time) map[string]time.Time {
	return b.due(ctx, func(a *Ask) bool { return a.reminderDue(today) })
}

func (b *Book) DeadlinesDue(ctx context.Context, now time.Time) map[string]time.Time {
	return b.due(ctx, func(a *Ask) bool { return a.DeadlineDue(now) })
}

// PushFailed says whether the failure err of task's decision push is worth a line in the log: not one repeated each minute.
func (b *Book) PushFailed(task string, err error) bool {
	return b.unsent.Due(task, err, time.Now())
}

// ClaimOriginResult reserves an idempotency key for delivering a read-only result back to its originating channel.
// It returns false when the key has already been claimed or sent in this process.
func (b *Book) ClaimOriginResult(key string) bool {
	if key == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.originSent[key] {
		return false
	}
	if b.originSent == nil || len(b.originSent) >= 2048 {
		b.originSent = map[string]bool{}
	}
	b.originSent[key] = true
	return true
}

// ReleaseOriginResult releases a previously claimed origin-result key when delivery failed before landing.
func (b *Book) ReleaseOriginResult(key string) {
	if key == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.originSent, key)
}

// RoundCardPosted reports whether task already has a chat card posted for the current non-stale review round.
func (b *Book) RoundCardPosted(ctx context.Context, task string, reviewedAt time.Time, t Task) bool {
	if b.host == nil {
		b.mu.Lock()
		defer b.mu.Unlock()
		a := b.asks[task]
		if a == nil || a.MessageID == "" || a.Stale(t) {
			return false
		}
		return reviewedAt.IsZero() || !a.AskedAt.Before(reviewedAt)
	}
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return false
	}
	a := b.asks[task]
	if a == nil || a.MessageID == "" || a.Stale(t) {
		return false
	}
	return reviewedAt.IsZero() || !a.AskedAt.Before(reviewedAt)
}

// ---- changing one round ----

// round is task's round when it is the one asked at.
func (b *Book) round(task string, asked time.Time) *Ask {
	if a := b.asks[task]; a != nil && a.AskedAt.Equal(asked) {
		return a
	}
	return nil
}

// change has edit change task's round asked at and saves it; what cannot be saved is as it was. It returns the round as
// saved, and false when that round is over or edit declines.
func (b *Book) change(ctx context.Context, task string, asked time.Time, edit func(*Ask) bool) (Ask, bool, error) {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return Ask{}, false, ErrStore
	}
	a := b.round(task, asked)
	if a == nil {
		return Ask{}, false, nil
	}
	was := *a
	if !edit(a) {
		return Ask{}, false, nil
	}
	if err := b.save(ctx); err != nil {
		*a = was
		return Ask{}, false, err
	}
	return a.clone(), true, nil
}

// note is change for what stays true of this process although it could not be saved.
func (b *Book) note(ctx context.Context, task string, asked time.Time, edit func(*Ask) bool) (Ask, bool) {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return Ask{}, false
	}
	a := b.round(task, asked)
	if a == nil || !edit(a) {
		return Ask{}, false
	}
	b.saveOrLog(ctx)
	return a.clone(), true
}

// place puts a in task's place in the book and saves it; when that fails what was there is back.
func (b *Book) place(ctx context.Context, task string, a *Ask) error {
	old, had := b.asks[task]
	if a == nil {
		delete(b.asks, task)
	} else {
		b.asks[task] = a
	}
	if err := b.save(ctx); err != nil {
		if had {
			b.asks[task] = old
		} else {
			delete(b.asks, task)
		}
		return err
	}
	return nil
}

// unsaved is err of a failed read or save, as the callers that answer the owner tell it apart.
func unsaved(err error) error {
	if err == nil || errors.Is(err, ErrStore) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrStore, err)
}

// drop forgets task's round, also when that cannot be saved: the next sweep comes to it again after a restart.
func (b *Book) drop(ctx context.Context, task string) {
	delete(b.asks, task)
	b.saveOrLog(ctx)
}

// DropEnded forgets the rounds judged over, each asked at its time in ended: a round asked meanwhile stays.
func (b *Book) DropEnded(ctx context.Context, ended map[string]time.Time) {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return
	}
	before := len(b.asks)
	maps.DeleteFunc(b.asks, func(id string, a *Ask) bool { at, over := ended[id]; return over && a.AskedAt.Equal(at) })
	if len(b.asks) != before {
		b.saveOrLog(ctx)
	}
}

// clone is a that shares nothing with the book that anybody changes.
func (a *Ask) clone() Ask {
	if a == nil {
		return Ask{}
	}
	cp := *a
	cp.prepared = nil
	cp.Messages = append([]string(nil), a.Messages...)
	cp.Earlier = append([]string(nil), a.Earlier...)
	cp.Options = append([]assistantwire.TodoDecisionOption(nil), a.Options...)
	cp.OptionLeadsFull = append([]string(nil), a.OptionLeadsFull...)
	cp.OptionFollowUps = approvaldurable.CloneCompositeBotMessages(a.OptionFollowUps)
	cp.VisualEvidence = a.VisualEvidence.Clone()
	cp.Links = append([]proto.TodoCardLink(nil), a.Links...)
	cp.From = clonePtr(a.From)
	cp.OutsideAnswer = clonePtr(a.OutsideAnswer)
	cp.AgentReply = clonePtr(a.AgentReply)
	cp.Answer = clonePtr(a.Answer)
	cp.Feedback = clonePtr(a.Feedback)
	cp.ResumeTerminal = clonePtr(a.ResumeTerminal)
	cp.Unsettled = slices.Clone(a.Unsettled)
	return cp
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	return new(*p)
}

func (rec *OutsideDecision) clone() OutsideDecision {
	cp := *rec
	cp.Action = clonePtr(rec.Action)
	cp.Ask = rec.Ask.clone()
	return cp
}

// A rework can outlive the caller, but not a superseding decision. The
// registry lock never covers a node call or a ledger operation.
type reworkWait struct{ cancel context.CancelFunc }

func (b *Book) CancelRework(task string) {
	if b == nil {
		return
	}
	if old, ok := b.rework.LoadAndDelete(task); ok {
		old.(*reworkWait).cancel()
	}
}

// StartRework installs the cancellation handle while the caller still has the
// review turn, and bounds the delivery to wait. A stale return must not remove the next round's handle.
func (b *Book) StartRework(ctx context.Context, task string, wait time.Duration) (context.Context, func()) {
	ctx, cancel := b.gate.Detach(ctx, wait)
	w := &reworkWait{cancel}
	if old, ok := b.rework.Swap(task, w); ok {
		old.(*reworkWait).cancel()
	}
	return ctx, func() { b.rework.CompareAndDelete(task, w); cancel() }
}
