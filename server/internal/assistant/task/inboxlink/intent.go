package inboxlink

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const ForwardIntentKey = "inbox.todo_forward.pending"

// StatusVisible is the terminal receipt for ordinary PR activity kept in the Inbox without waking the supervisor.
const StatusVisible = "visible"

type ForwardRecord assistantwire.InboxForwardReceipt

func ForwardKey(item, task string) string { return item + "\n" + task }

func (r ForwardRecord) Receipt() (string, string, bool, bool, time.Time) {
	return ForwardKey(r.InboxItemID.String(), r.TodoID.String()), r.Last, Terminal(r.Status), r.Status == "uncertain", r.ForwardedAt
}

func Terminal(status string) bool {
	switch status {
	case "forwarded", "queued", "resumed", "fallback", "visible":
		return true
	}
	return false
}

type forwardReceipts = Receipts[ForwardRecord]

// ForwardLedger uses the same receipts for retry and delivery. The extra
// setting pins the destination across a crash before the node answers.
type ForwardLedger struct{ forwardReceipts }

func (b *ForwardLedger) Load(ctx context.Context, st ReceiptStore) error {
	return b.load(ctx, st, true)
}

// Claim distinguishes a concurrent recipient from a replacement for a missing
// owner. A previous uncertain send to this task keeps its own retry key.
func (b *ForwardLedger) Claim(ctx context.Context, st ReceiptStore, item, task, last string, matches ...string) (bool, *ForwardRecord, error) {
	if err := b.Load(ctx, st); err != nil {
		return false, nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	key := ForwardKey(item, task)
	won, pending, err := b.claim(key, last)
	if !won {
		return false, nil, err
	}
	if pending != nil {
		if pending.SessionID == "" || pending.MachineID == "" {
			delete(b.inFlight, key)
			return false, nil, nil
		}
		return true, pending, nil
	}
	if prior := b.displaced(item, task, last, matches); prior != nil {
		delete(b.inFlight, key)
		return false, prior, nil
	}
	for other := range b.inFlight {
		if id, ok := strings.CutPrefix(other, item+"\n"); ok && id != task && !slices.Contains(matches, id) {
			delete(b.inFlight, key)
			return false, nil, nil
		}
	}
	return true, nil, nil
}

func (b *ForwardLedger) displaced(item, task, last string, matches []string) *ForwardRecord {
	for _, r := range b.pending {
		id := r.TodoID.String()
		if r.InboxItemID.String() == item && id != task && (last == "" || r.Last == "" || last == r.Last) && !slices.Contains(matches, id) {
			return &r
		}
	}
	return nil
}

// StillAssigned catches an owner removed during a blocking session lookup.
func (b *ForwardLedger) StillAssigned(item, task, last string, matches []string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.displaced(item, task, last, matches) == nil
}

func (b *ForwardLedger) Begin(ctx context.Context, st ReceiptStore, r ForwardRecord, check func() bool) (bool, error) {
	if err := b.Intent(ctx, st, r, true); err != nil {
		return false, err
	}
	if !check() {
		return false, b.Intent(ctx, st, r, false)
	}
	return true, nil
}

// Intent may withdraw an attempt only on positive evidence of non-delivery.
// A timeout alone, including a failed retry, never provides that evidence.
func (b *ForwardLedger) Intent(ctx context.Context, st ReceiptStore, r ForwardRecord, keep bool) error {
	b.storeMu.Lock()
	defer b.storeMu.Unlock()
	key, _, _, _, _ := r.Receipt()
	b.mu.Lock()
	next := maps.Clone(b.pending)
	old := b.kept[key]
	b.mu.Unlock()
	if keep {
		if next == nil {
			next = map[string]ForwardRecord{}
		}
		next[key] = r
	} else {
		if current, ok := next[key]; !ok || current.Last != r.Last || current.ClientMsgID != r.ClientMsgID {
			return nil
		}
		// If an earlier timeout reached the ledger, persist its resolution too.
		// Keep the task identity for the external route claim across a restart.
		if old.Status == "uncertain" && old.Last == r.Last && old.ClientMsgID == r.ClientMsgID {
			old.Status = "failed"
			history := maps.Clone(b.kept)
			history[key] = old
			if st != nil {
				if err := st.PutSetting(ctx, ReceiptsKey, history); err != nil {
					return err
				}
			}
			b.mu.Lock()
			b.kept = history
			b.mu.Unlock()
		}
		delete(next, key)
	}
	if st != nil {
		if err := st.PutSetting(ctx, ForwardIntentKey, next); err != nil {
			return err
		}
	}
	b.mu.Lock()
	b.pending = next
	b.mu.Unlock()
	return nil
}

func (b *ForwardLedger) Finish(ctx context.Context, st ReceiptStore, r ForwardRecord, persist bool) error {
	key, _, settled, unsure, _ := r.Receipt()
	if !persist {
		b.Release(key)
		return nil
	}
	if unsure {
		b.Pend(r)
	}
	if err := b.Commit(ctx, st, r); err != nil || !settled || st == nil {
		return err
	}
	b.storeMu.Lock()
	defer b.storeMu.Unlock()
	b.mu.Lock()
	pending := maps.Clone(b.pending)
	b.mu.Unlock()
	savePendingAfterCommit(ctx, st, pending)
	return nil
}

func (b *ForwardLedger) State(item, task string) (recorded, active bool, pending ForwardRecord) {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := ForwardKey(item, task)
	_, recorded = b.kept[key]
	_, active = b.inFlight[key]
	return recorded, active, b.pending[key]
}

// Reserve reuses the external route's original claim only when this item and
// version already have a receipt or intent. The external store still checks
// every source event and rejects claims held by unrelated routes.
func (b *ForwardLedger) Reserve(item, task, last string, reserve func(string) (func(context.Context) error, bool, error)) (func(context.Context) error, bool, error) {
	undo, won, err := reserve(task)
	if won || err != nil {
		return undo, won, err
	}
	b.mu.Lock()
	var prior []string
	for _, rows := range []map[string]ForwardRecord{b.kept, b.pending} {
		for _, r := range rows {
			id := r.TodoID.String()
			if r.InboxItemID.String() == item && r.Last == last && id != task && !slices.Contains(prior, id) {
				prior = append(prior, id)
			}
		}
	}
	b.mu.Unlock()
	for _, id := range prior {
		if undo, won, err = reserve(id); won || err != nil {
			break
		}
	}
	return undo, won, err
}
