package turns

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// TaskInboxEvent is a server-recorded delivery to an agent recipient kept until the exact dispatched prompt gets visible
// output: a transport receipt is not an acknowledgement.
type TaskInboxEvent struct {
	ID      string                 `json:"id"`
	Key     string                 `json:"key"`
	Todo    string                 `json:"todo"`
	Machine string                 `json:"machine"`
	Session string                 `json:"session"`
	Prompt  string                 `json:"prompt"`
	Inbox   prompts.SuperviseInbox `json:"inbox"`
	Retried bool                   `json:"retried,omitempty"`
	Turn    string                 `json:"turn,omitempty"`
	Failure string                 `json:"failure,omitempty"`
	RetryAt time.Time              `json:"retry_at,omitzero"`
}

// InboxRetryUnconfirmed is the failure text of an automatic redelivery whose outcome was never confirmed.
const InboxRetryUnconfirmed = "External event unhandled: the no-output turn's automatic redelivery has no confirmed outcome."

func cloneInboxEvent(e TaskInboxEvent) TaskInboxEvent {
	cp := e
	if e.Inbox.PRs != nil {
		cp.Inbox.PRs = append([]string(nil), e.Inbox.PRs...)
	}
	return cp
}

// RecordInboxEvent stores e by id, reporting a duplicate of an already recorded non-retry event.
func (b *Ledger) RecordInboxEvent(ctx context.Context, e TaskInboxEvent) (duplicate bool, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx, true) {
		return false, errors.New("external-event ledger could not be read")
	}
	before := b.doc.InboxEvents
	events := cloneInboxMap(before)
	if _, ok := events[e.ID]; ok && !e.Retried {
		b.doc.InboxEvents = before
		return true, nil
	}
	events[e.ID] = cloneInboxEvent(e)
	b.doc.InboxEvents = events
	if err := b.saveLocked(ctx); err != nil {
		b.doc.InboxEvents = before
		return false, err
	}
	return false, nil
}

func cloneInboxMap(in map[string]TaskInboxEvent) map[string]TaskInboxEvent {
	if in == nil {
		return map[string]TaskInboxEvent{}
	}
	out := make(map[string]TaskInboxEvent, len(in))
	for id, e := range in {
		out[id] = cloneInboxEvent(e)
	}
	return out
}

// InboxRecipient reports whether an event was recorded for the task/machine/session triple.
func (b *Ledger) InboxRecipient(ctx context.Context, todo, machine, session string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx, true) {
		return false
	}
	for _, e := range b.doc.InboxEvents {
		if e.Todo == todo && e.Machine == machine && e.Session == session {
			return true
		}
	}
	return false
}

// InboxUnhandled reports whether event id is still recorded.
func (b *Ledger) InboxUnhandled(ctx context.Context, id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx, true) {
		return false
	}
	_, pending := b.doc.InboxEvents[id]
	return pending
}

// UnresolvedInboxEvents returns the failed events the sweep should report again outside the lock: a confirmed failure,
// or an unconfirmed automatic retry whose five-minute window has passed. It never sends anything itself.
func (b *Ledger) UnresolvedInboxEvents(ctx context.Context) []TaskInboxEvent {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx, true) {
		return nil
	}
	var pending []TaskInboxEvent
	for _, e := range b.doc.InboxEvents {
		if e.Failure != "" && (e.Failure != InboxRetryUnconfirmed || time.Since(e.RetryAt) >= 5*time.Minute) {
			pending = append(pending, cloneInboxEvent(e))
		}
	}
	return pending
}

// HasInboxEvents reports whether the ledger has any recorded event after loading it read-only.
func (b *Ledger) HasInboxEvents(ctx context.Context) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.loadLocked(ctx, true) && len(b.doc.InboxEvents) > 0
}

// AbandonInboxEvent removes an event whose initial delivery failed, but only when it has not been retried yet: a
// retried record belongs to the automatic resend and must survive. It saves once; a save failure restores the map.
func (b *Ledger) AbandonInboxEvent(ctx context.Context, id string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx, true) {
		return false, errors.New("external-event ledger could not be read")
	}
	before := b.doc.InboxEvents
	cur, ok := before[id]
	if !ok || cur.Retried {
		return false, nil
	}
	events := cloneInboxMap(before)
	delete(events, id)
	b.doc.InboxEvents = events
	if err := b.saveLocked(ctx); err != nil {
		b.doc.InboxEvents = before
		return false, err
	}
	return true, nil
}

// EndInboxTurn matches the recorded events of todo/machine/session whose trimmed prompt equals ask and records this
// turn. Non-silent endings remove the events; a repeated turn spends nothing; the first silent match persists the
// automatic retry and its time, and an already retried event records its final failure. On a save failure the matched
// and source events are still returned so the root can report the save error.
func (b *Ledger) EndInboxTurn(ctx context.Context, todo, machine, session, ask, turn string, silent bool) (matched bool, sources, retry, failed []TaskInboxEvent, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx, true) {
		return false, nil, nil, nil, errors.New("external-event ledger could not be read")
	}
	before := b.doc.InboxEvents
	events := cloneInboxMap(before)
	changed := false
	for id, e := range events {
		if e.Todo != todo || e.Machine != machine || e.Session != session ||
			ask != strings.TrimSpace(e.Prompt) {
			continue
		}
		matched = true
		sources = append(sources, cloneInboxEvent(e))
		if !silent {
			delete(events, id)
			changed = true
			continue
		}
		if e.Turn == turn {
			continue // a duplicate completion cannot spend another attempt
		}
		e.Turn = turn
		if e.Retried {
			e.Failure = "External event unhandled: the original turn and its one automatic redelivery produced no output."
			failed = append(failed, cloneInboxEvent(e))
		} else {
			e.Retried = true
			e.RetryAt = time.Now().UTC()
			e.Failure = InboxRetryUnconfirmed
			retry = append(retry, cloneInboxEvent(e))
		}
		events[id] = e
		changed = true
	}
	if !changed {
		b.doc.InboxEvents = before
		return matched, sources, retry, failed, nil
	}
	b.doc.InboxEvents = events
	if saveErr := b.saveLocked(ctx); saveErr != nil {
		b.doc.InboxEvents = before
		return matched, sources, retry, failed, saveErr
	}
	return matched, sources, retry, failed, nil
}

// FinishInboxRetry records the send outcome of event e after its dispatch: same id and Turn only. A changed turn or
// removed event returns nil and no error; a send failure fills the bounded error text and returns the event to report,
// even when saving fails (the root logs the save error and still sends the failure).
func (b *Ledger) FinishInboxRetry(ctx context.Context, e TaskInboxEvent, sendErr error) (failed *TaskInboxEvent, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx, true) {
		return nil, errors.New("external-event ledger could not be read")
	}
	before := b.doc.InboxEvents
	events := cloneInboxMap(before)
	cur, exists := events[e.ID]
	if !exists || cur.Turn != e.Turn {
		return nil, nil
	}
	cur.Failure = ""
	if sendErr != nil {
		cur.Failure = "External event unhandled: automatic redelivery failed: " + clipOneLine(sendErr.Error(), 200)
	}
	events[e.ID] = cur
	b.doc.InboxEvents = events
	saveErr := b.saveLocked(ctx)
	if saveErr != nil {
		b.doc.InboxEvents = before
	}
	if sendErr != nil {
		cp := cloneInboxEvent(cur)
		return &cp, saveErr
	}
	return nil, saveErr
}

// clipOneLine keeps one clipped line, matching the root package's textfmt helpers.
func clipOneLine(s string, n int) string {
	return textfmt.Clip(textfmt.OneLine(s), n)
}

// RemoveInboxEvent deletes a ledger event the policy retired without a supervisor wake (read-only PR activity).
func (b *Ledger) RemoveInboxEvent(ctx context.Context, id string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx, true) {
		return false, errors.New("external-event ledger could not be read")
	}
	before := b.doc.InboxEvents
	if _, ok := before[id]; !ok {
		return false, nil
	}
	events := cloneInboxMap(before)
	delete(events, id)
	b.doc.InboxEvents = events
	if err := b.saveLocked(ctx); err != nil {
		b.doc.InboxEvents = before
		return false, err
	}
	return true, nil
}
