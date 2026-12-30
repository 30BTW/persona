package inboxlink

import (
	"context"
	"errors"
	"log"
	"maps"
	"slices"
	"sync"
	"time"
)

const (
	// ReceiptsKey is the setting the receipts are stored under.
	ReceiptsKey = "inbox.todo_forward.ledger"
	receiptsCap = 2000
)

// Receipt is the record of one item forwarded to one task.
type Receipt interface {
	// Receipt gives its key, the item's version, how the sending ended and when. Settled: it was delivered. Unsure: the
	// computer's answer left it open, so a later pass asks again with the same message id.
	Receipt() (key, last string, settled, unsure bool, at time.Time)
}

// ReceiptStore keeps the receipts; nil keeps them in memory alone.
type ReceiptStore interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
}

// Receipts deduplicates the forwards. A forward is claimed before it is sent, and its receipt is stored before it counts.
// The zero value is ready; the first claim reads what is stored.
type Receipts[T Receipt] struct {
	storeMu  sync.Mutex // serializes loading and saving; taken before mu
	mu       sync.Mutex
	loaded   bool
	kept     map[string]T
	pending  map[string]T      // unsure ones
	inFlight map[string]string // item and task to version
}

func (r *Receipts[T]) ready() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.loaded
}

// A terminal receipt already prevents replay. A later intent write or
// reload retries cleanup without failing the committed delivery.
func savePendingAfterCommit[T Receipt](ctx context.Context, st ReceiptStore, pending map[string]T) {
	if err := st.PutSetting(ctx, ForwardIntentKey, pending); err != nil {
		log.Printf("inbox: clean up committed forward intents: %v", err)
	}
}

// Load reads the stored receipts once. A failed read leaves them unread: an empty set must never replace what is stored.
func (r *Receipts[T]) Load(ctx context.Context, st ReceiptStore) error {
	return r.load(ctx, st, false)
}

func (r *Receipts[T]) load(ctx context.Context, st ReceiptStore, intents bool) error {
	if r.ready() {
		return nil
	}
	r.storeMu.Lock()
	defer r.storeMu.Unlock()
	if r.ready() {
		return nil
	}
	var stored, pending map[string]T
	if st != nil {
		if _, err := st.Setting(ctx, ReceiptsKey, &stored); err != nil {
			return err
		}
		if intents {
			if _, err := st.Setting(ctx, ForwardIntentKey, &pending); err != nil {
				return err
			}
		}
	}
	// Remove only preparations covered by a durable receipt for that version.
	before := len(pending)
	for key, intent := range pending {
		if rec, ok := stored[key]; ok {
			_, last, settled, _, _ := rec.Receipt()
			if _, version, _, _, _ := intent.Receipt(); settled && version == last {
				delete(pending, key)
			}
		}
	}
	if len(pending) != before {
		savePendingAfterCommit(ctx, st, pending)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.kept = map[string]T{}
	maps.Copy(r.kept, stored)
	for key, rec := range r.kept {
		if _, _, _, unsure, _ := rec.Receipt(); unsure {
			r.pend(key, rec)
		}
	}
	for key, intent := range pending {
		r.pend(key, intent)
	}
	r.loaded = true
	return nil
}

// Claim takes the forward of key at the item's version last, unless it was delivered or is being sent. pending is the
// receipt of an earlier try whose outcome is not known.
func (r *Receipts[T]) Claim(ctx context.Context, st ReceiptStore, key, last string) (claimed bool, pending *T, err error) {
	if err := r.Load(ctx, st); err != nil {
		return false, nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.claim(key, last)
}

func (r *Receipts[T]) claim(key, last string) (claimed bool, pending *T, err error) {
	if _, active := r.inFlight[key]; active {
		return false, nil, nil
	}
	same := func(of string) bool { return last == "" || of == "" || of == last }
	if rec, ok := r.kept[key]; ok {
		if _, of, settled, _, _ := rec.Receipt(); settled && same(of) {
			return false, nil, nil
		}
	}
	if rec, ok := r.pending[key]; ok {
		if _, of, _, _, _ := rec.Receipt(); same(of) {
			pending = &rec
		}
	}
	if r.inFlight == nil {
		r.inFlight = map[string]string{}
	}
	r.inFlight[key] = last
	return true, pending, nil
}

// Tried says whether the forward of key at the item's version last was delivered, or may have been.
func (r *Receipts[T]) Tried(key, last string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if version, active := r.inFlight[key]; active && (version == "" || version == last) {
		return true
	}
	for _, of := range []map[string]T{r.kept, r.pending} {
		if rec, ok := of[key]; ok {
			if _, at, settled, unsure, _ := rec.Receipt(); (settled || unsure) && (at == "" || at == last) {
				return true
			}
		}
	}
	return false
}

// Release gives a claim back without a receipt.
func (r *Receipts[T]) Release(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.inFlight, key)
}

// Pend remembers an unsure receipt even if storing it fails, so a later try in this process keeps its message id.
func (r *Receipts[T]) Pend(rec T) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key, _, _, _, _ := rec.Receipt()
	r.pend(key, rec)
}

func (r *Receipts[T]) pend(key string, rec T) {
	if r.pending == nil {
		r.pending = map[string]T{}
	}
	r.pending[key] = rec
}

// Commit stores rec, and then counts it and releases its claim. When storing fails the receipts stay as they were and the
// claim is released, so a later pass tries again.
func (r *Receipts[T]) Commit(ctx context.Context, st ReceiptStore, rec T) error {
	key, _, settled, unsure, _ := rec.Receipt()
	r.storeMu.Lock()
	defer r.storeMu.Unlock()
	defer r.Release(key)

	r.mu.Lock()
	if !r.loaded {
		r.mu.Unlock()
		return errors.New("todo forward ledger not loaded")
	}
	next := maps.Clone(r.kept)
	r.mu.Unlock()
	next[key] = rec
	prune(next, receiptsCap)
	if st != nil {
		if err := st.PutSetting(ctx, ReceiptsKey, next); err != nil {
			return err
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	r.kept = next
	if settled {
		delete(r.pending, key)
	} else if unsure {
		r.pend(key, rec)
	}
	return nil
}

// prune keeps the most recent receipts.
func prune[T Receipt](m map[string]T, keep int) {
	if len(m) <= keep {
		return
	}
	at := func(key string) time.Time { _, _, _, _, at := m[key].Receipt(); return at }
	keys := slices.SortedFunc(maps.Keys(m), func(a, b string) int { return at(b).Compare(at(a)) })
	for _, key := range keys[keep:] {
		delete(m, key)
	}
}
