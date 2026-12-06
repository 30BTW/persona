package assistant

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A broadcast by conversation_send: a sender past its wake cap (keptwatch.Wide conversations in keptwatch.Window) has
// the ones past that kept for their receivers (relay_later.go) with a durable deferred wake (#14352), at the back of the
// sender's wake queue (keptwatch.NextSlot). If the receiver wakes for any other reason first, it reads the kept
// messages then and the deferred wake is dropped (no double wake). Explicit wake: false messages are never woken later.
// A conversation it already woke in the window, and a quote of the owner's request (which must wake), still go in
// immediately.

// fanoutInFlightDelay is how long a due deferred wake waits for an in-flight delivery carrying Later to settle. Var so
// tests can shorten it.
var fanoutInFlightDelay = 2 * time.Second

type fanoutTimer struct {
	t       *time.Timer
	stopCtx func() bool
}

func (ft *fanoutTimer) stop() {
	if ft == nil {
		return
	}
	if ft.t != nil {
		ft.t.Stop()
	}
	if ft.stopCtx != nil {
		ft.stopCtx()
	}
}

// sendFanout is whom each sender woke lately (keptwatch.Woken), along with local timers for pending deferred wakes
// (and an in-memory fallback list when no durable store is configured).
//
// Lock order: delayedMu -> relays.mu -> sendFanout.mu -> the Woken's own (each a leaf below the one before).
type sendFanout struct {
	keptwatch.Woken
	mu      sync.Mutex
	timers  map[string]*fanoutTimer
	pending map[string]schedule.DelayedWait
}

func (f *sendFanout) clearTimer(id string, entry *fanoutTimer) {
	f.mu.Lock()
	if f.timers[id] == entry {
		delete(f.timers, id)
	}
	stopCtx := entry.stopCtx
	f.mu.Unlock()
	if stopCtx != nil {
		stopCtx()
	}
}

func (f *sendFanout) stopTimer(id string) {
	f.mu.Lock()
	entry := f.timers[id]
	delete(f.timers, id)
	f.mu.Unlock()
	entry.stop()
}

func (f *sendFanout) stopAllTimers() {
	f.mu.Lock()
	timers := f.timers
	f.timers = nil
	f.mu.Unlock()
	for _, entry := range timers {
		entry.stop()
	}
}

// nextFanoutSlot is keptwatch.NextSlot over sender's deferred wakes among waits.
func nextFanoutSlot(actual map[string]time.Time, waits []schedule.DelayedWait, sender, excludeID string, beforeAt, now time.Time) time.Time {
	var queued []keptwatch.Queued
	for _, w := range waits {
		if w.Kind == schedule.DelayedFanoutWake && w.Fanout != nil && w.Fanout.Sender == sender {
			queued = append(queued, keptwatch.NewQueued(w.ID, w.Fanout.Target, w.At, w.Claim != ""))
		}
	}
	return keptwatch.NextSlot(actual, queued, excludeID, beforeAt, now)
}

// ensureFanoutLoaded hydrates sendFanout from durable relayState on first use after startup.
func (s *Service) ensureFanoutLoaded(ctx context.Context) {
	b := &s.relays
	b.mu.Lock()
	if !b.loaded {
		s.relayLocked(ctx)
	}
	b.mu.Unlock()
}

// admitFanout checks the per-sender wake cap after ensuring durable fanout state is loaded.
func (s *Service) admitFanout(ctx context.Context, sender, target string, now time.Time) (bool, time.Time, bool) {
	s.ensureFanoutLoaded(ctx)
	ok, prev, hadPrev, _ := s.sendFanout.AdmitReturningPrev(sender, target, now)
	return ok, prev, hadPrev
}

// scheduleFanoutWake persists (when a store is configured) and arms a deferred wake for (sender, target), returning the
// scheduled wake time. If an unclaimed deferred wake already exists for the same (sender, target), it is reused.
func (s *Service) scheduleFanoutWake(ctx context.Context, sender, target, machine string, now time.Time) time.Time {
	now = now.UTC()
	if s.store() != nil {
		w, err := s.schedule().PersistFanoutWake(ctx, sender, target, machine, now)
		if err == nil {
			s.armFanoutWake(w, true)
			return w.At
		}
		s.logf("persist deferred fanout wake %s -> %s: %v", short(sender), short(target), err)
		at := nextFanoutSlot(s.sendFanout.SenderWindow(sender, now), nil, sender, "", time.Time{}, now)
		fallback := schedule.DelayedWait{
			ID:     "fanout_" + randomHex(12),
			Kind:   schedule.DelayedFanoutWake,
			At:     at.UTC(),
			Fanout: schedule.FanoutWakeFor(sender, target, machine),
		}
		s.armFanoutWake(fallback, false)
		return fallback.At
	}
	// Storeless fallback (in-memory tests without a Store).
	f := &s.sendFanout
	f.mu.Lock()
	if f.pending == nil {
		f.pending = map[string]schedule.DelayedWait{}
	}
	for _, existing := range f.pending {
		if existing.Fanout != nil && existing.Fanout.Sender == sender && existing.Fanout.Target == target {
			f.mu.Unlock()
			s.armFanoutWake(existing, false)
			return existing.At
		}
	}
	waits := make([]schedule.DelayedWait, 0, len(f.pending))
	for _, existing := range f.pending {
		waits = append(waits, existing)
	}
	at := nextFanoutSlot(f.SenderWindow(sender, now), waits, sender, "", time.Time{}, now)
	w := schedule.DelayedWait{
		ID:     "fanout_" + randomHex(12),
		Kind:   schedule.DelayedFanoutWake,
		At:     at.UTC(),
		Fanout: schedule.FanoutWakeFor(sender, target, machine),
	}
	f.pending[w.ID] = w
	f.mu.Unlock()
	s.armFanoutWake(w, false)
	return w.At
}

// armFanoutWake arms a local timer for w at w.At, stopping any earlier timer for the same wait ID.
func (s *Service) armFanoutWake(w schedule.DelayedWait, persisted bool) {
	if w.Fanout == nil {
		return
	}
	ctx := s.runCtx()
	if ctx.Err() != nil {
		return
	}
	wait := max(time.Until(w.At), 0)
	f := &s.sendFanout
	f.mu.Lock()
	if prev, ok := f.timers[w.ID]; ok {
		prev.stop()
		delete(f.timers, w.ID)
	}
	if f.timers == nil {
		f.timers = map[string]*fanoutTimer{}
	}
	entry := &fanoutTimer{}
	entry.t = time.AfterFunc(wait, func() {
		f.clearTimer(w.ID, entry)
		s.runFanoutWake(s.runCtx(), w, persisted)
	})
	if ctx.Done() != nil {
		entry.stopCtx = context.AfterFunc(ctx, func() {
			f.stopTimer(w.ID)
		})
	}
	f.timers[w.ID] = entry
	f.mu.Unlock()
}

// runFanoutWake fires at w.At: claims the durable wait, checks that a wake-intended kept message from sender still waits
// for target, enforces the per-sender cap, promotes the message(s) to the back of target's relay queue, and drains it.
func (s *Service) runFanoutWake(ctx context.Context, w schedule.DelayedWait, persisted bool) {
	if ctx.Err() != nil || w.Fanout == nil {
		return
	}
	durable := persisted || s.store() != nil
	if durable && !persisted {
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		saved, err := s.schedule().PersistFanoutWakeExisting(pctx, w)
		cancel()
		if err != nil {
			s.rearmFanoutWake(ctx, w, false, err)
			return
		}
		w, persisted = saved, true
		if w.At.After(time.Now()) {
			s.armFanoutWake(w, true)
			return
		}
	}
	token := ""
	if durable {
		token = randomHex(16)
		claimed, ok, err := s.schedule().ClaimDelayedWait(ctx, w.ID, token, time.Now())
		if err != nil {
			s.rearmFanoutWake(ctx, w, true, err)
			return
		}
		if !ok {
			// Guard against sub-millisecond wall-clock jitter or a concurrent reschedule moving At later.
			if claimed.ID == w.ID && claimed.Claim == "" && !claimed.Unknown && claimed.At.After(time.Now()) {
				s.armFanoutWake(claimed, true)
			}
			return
		}
		w = claimed
	} else {
		f := &s.sendFanout
		f.mu.Lock()
		_, stillPending := f.pending[w.ID]
		f.mu.Unlock()
		if !stillPending {
			return
		}
	}

	complete := func() {
		if durable {
			if err := s.schedule().CompleteDelayedWait(context.Background(), w.ID, token); err != nil {
				s.logf("finish deferred fanout wake %s: %v", w.ID, err)
			}
			return
		}
		f := &s.sendFanout
		f.mu.Lock()
		delete(f.pending, w.ID)
		f.mu.Unlock()
	}

	retryAt := func(minAt time.Time, useQueue bool) {
		if !minAt.After(time.Now()) {
			minAt = time.Now().Add(time.Millisecond)
		}
		if durable {
			s.releaseFanoutWake(ctx, w, token, minAt, useQueue)
			return
		}
		f := &s.sendFanout
		f.mu.Lock()
		if _, ok := f.pending[w.ID]; !ok {
			f.mu.Unlock()
			return
		}
		nextAt := minAt
		if useQueue {
			waits := make([]schedule.DelayedWait, 0, len(f.pending))
			for _, existing := range f.pending {
				waits = append(waits, existing)
			}
			now := time.Now().UTC()
			if slot := nextFanoutSlot(f.SenderWindow(w.Fanout.Sender, now), waits, w.Fanout.Sender, w.ID, w.At, now); slot.After(nextAt) {
				nextAt = slot
			}
		}
		w.At = nextAt.UTC()
		f.pending[w.ID] = w
		f.mu.Unlock()
		s.armFanoutWake(w, false)
	}

	sender, target := w.Fanout.Sender, w.Fanout.Target
	if err := s.conversationIDAvailable(ctx, target); err != nil {
		var re *rpc.Error
		if errors.As(err, &re) && re.Code == "conversation_deleted" {
			complete()
			return
		}
		retryAt(schedule.DelayedWaitRetryAt(), false)
		return
	}

	promoted, waitUntil, useQueue, transient := s.promoteFanoutWake(ctx, sender, target, time.Now())
	if transient {
		retryAt(waitUntil, useQueue)
		return
	}
	complete()
	if !promoted {
		return
	}
	machine := w.Fanout.MachineID
	if machine == "" {
		machine = s.settings(ctx).MachineID
	}
	if machine != "" {
		s.unarchiveOnSend(machine, target)
	}
	s.publish(context.WithoutCancel(ctx))
	go s.releaseHeldAsks(target)
	if machine != "" && !s.drainConversations(machine, []string{target}) {
		s.drainAfter(machine, target, relayRetryGap)
	}
}

// promoteFanoutWake atomically verifies that at least one DeferredWake message from sender still waits in Later[target],
// checks the per-sender fanout cap, moves sender's DeferredWake message(s) out of Later[target] into the back of
// Queue[target], and saves relayState in one write.
func (s *Service) promoteFanoutWake(ctx context.Context, sender, target string, now time.Time) (promoted bool, retryAt time.Time, useQueue bool, transient bool) {
	now = now.UTC()
	route := s.relayRouteFor(ctx, sender)
	route.queue = true

	b := &s.relays
	b.mu.Lock()
	if !s.relayLocked(ctx) {
		b.mu.Unlock()
		return false, schedule.DelayedWaitRetryAt(), false, true
	}
	ls := s.relayLaterStore()
	if ls != nil {
		if expiredIDs, noted := s.pruneRelayLaterConvLocked(target, now); len(expiredIDs) > 0 {
			s.deleteRelayLaterBestEffortLocked(ls, expiredIDs, nil, noted)
		}
	} else {
		s.pruneRelayLaterLocked(now)
	}
	q := b.st.Later[target]
	var matched []relayMsg
	var rest []relayMsg
	for _, m := range q {
		if m.DeferredWake && m.From == sender {
			matched = append(matched, m)
		} else {
			rest = append(rest, m)
		}
	}
	if len(matched) == 0 {
		b.mu.Unlock()
		return false, time.Time{}, false, false
	}
	// If another delivery into target is in flight right now, it may already have reserved Later[target]. Wait for it
	// to settle before deciding whether a wake is still needed so we never double-wake.
	if b.draining[target] || b.laterTrack.HasOwnerInFlight(target, now) {
		b.mu.Unlock()
		return false, now.Add(fanoutInFlightDelay), false, true
	}
	admitted, prevFanout, hadPrevFanout, nextSlot := s.sendFanout.AdmitReturningPrev(sender, target, now)
	if !admitted {
		b.mu.Unlock()
		return false, nextSlot, true, true
	}
	// Check relay hops, round trips, and per-pair/per-sender rate while holding b.mu so rollback is atomic on error.
	prevHop, hadHop := b.st.Hops[sender]
	sentKey := [2]string{sender, target}
	prevSent := slices.Clone(b.sent[sentKey])
	adm, err := s.relayAdmitLocked(route, sender, target, now, false)
	if err != nil {
		s.sendFanout.Restore(sender, target, prevFanout, hadPrevFanout, now)
		if strings.Contains(err.Error(), "already wait for the rate") {
			b.mu.Unlock()
			return false, schedule.DelayedWaitRetryAt(), false, true
		}
		// Permanent relay refusal (hop cap or round-trip cut): keep the messages in Later without retrying deferred
		// wakes forever; the sender, promised the wake, is told, and the look-by still applies (keptwatch, #22428).
		var updates []db.RelayLaterRow
		for i := range q {
			if q[i].DeferredWake && q[i].From == sender {
				q[i].DeferredWake = false
				if q[i].LookBy.IsZero() {
					q[i].LookBy = now.Add(keptwatch.LookBy)
				}
				s.noteKeptLocked(keptwatch.WakeRefused, target, q[i], err.Error())
				if ls != nil && q[i].laterID > 0 {
					if row, encErr := encodeRelayLaterRow(target, q[i], ""); encErr == nil {
						updates = append(updates, row)
					}
				}
			}
		}
		b.st.Later[target] = q
		if ls != nil && len(updates) > 0 {
			wctx, cancel := s.relayLaterWriteCtx()
			updErr := ls.UpdateRelayLaterItems(wctx, updates)
			cancel()
			if updErr != nil {
				s.observeStoreWriteErr(updErr)
				b.loaded = false
			}
		}
		if saveErr := s.saveRelayLocked(); saveErr != nil {
			b.loaded = false
		}
		b.mu.Unlock()
		s.logf("deferred fanout wake %s -> %s refused by relay limits: %v", short(sender), short(target), err)
		return false, time.Time{}, false, false
	}

	// Combine any multiple wake-intended kept messages from the same sender into one relay in chronological order.
	parts := make([]string, 0, len(matched))
	title := matched[0].FromTitle
	for _, m := range matched {
		if m.FromTitle != "" {
			title = m.FromTitle
		}
		parts = append(parts, m.Text)
	}
	msg := relayMsg{
		From:      sender,
		FromTitle: title,
		Tool:      "conversation_send",
		Text:      strings.Join(parts, "\n\n"),
		Hop:       adm.hop,
		Answer:    adm.answer,
		At:        matched[0].At,
		QueuedAt:  now,
		Depth:     len(b.st.Queue[target]) + 1,
	}
	if !adm.due.IsZero() {
		msg.Due = adm.due.UTC()
	}

	prevLater := b.st.Later[target]
	prevQueue, hadQueue := b.st.Queue[target]
	rollback := func() {
		b.st.Later[target] = prevLater
		if hadQueue {
			b.st.Queue[target] = prevQueue
		} else {
			delete(b.st.Queue, target)
		}
		if hadHop {
			b.st.Hops[sender] = prevHop
		} else {
			delete(b.st.Hops, sender)
		}
		if len(prevSent) == 0 {
			delete(b.sent, sentKey)
		} else {
			b.sent[sentKey] = prevSent
		}
		s.sendFanout.Restore(sender, target, prevFanout, hadPrevFanout, now)
		b.loaded = false
	}
	if ls != nil {
		// Commit Queue[target] first so a crash before deleting Later[target] is at-least-once and never loses messages.
		b.st.Queue[target] = append(slices.Clone(prevQueue), msg)
		if err := s.saveRelayLocked(); err != nil {
			rollback()
			b.mu.Unlock()
			return false, schedule.DelayedWaitRetryAt(), false, true
		}
		var delIDs []int64
		for _, m := range matched {
			if m.laterID > 0 {
				delIDs = append(delIDs, m.laterID)
			}
		}
		if len(rest) == 0 {
			delete(b.st.Later, target)
		} else {
			b.st.Later[target] = rest
		}
		if len(delIDs) > 0 {
			wctx, cancel := s.relayLaterWriteCtx()
			delErr := ls.DeleteRelayLaterItems(wctx, delIDs, nil)
			cancel()
			if delErr != nil {
				s.observeStoreWriteErr(delErr)
				b.loaded = false
			}
		}
		b.mu.Unlock()
		return true, time.Time{}, false, false
	}
	if len(rest) == 0 {
		delete(b.st.Later, target)
	} else {
		b.st.Later[target] = rest
	}
	b.st.Queue[target] = append(slices.Clone(prevQueue), msg)
	if err := s.saveRelayLocked(); err != nil {
		// Roll back every in-memory mutation so a later retry sees the untouched state.
		rollback()
		b.mu.Unlock()
		return false, schedule.DelayedWaitRetryAt(), false, true
	}
	b.mu.Unlock()
	return true, time.Time{}, false, false
}

func (s *Service) releaseFanoutWake(ctx context.Context, w schedule.DelayedWait, token string, minAt time.Time, useQueue bool) {
	if ctx.Err() != nil {
		return
	}
	nextAt, released, err := s.schedule().ReleaseFanoutWakeWait(ctx, w, token, minAt, useQueue)
	if err != nil {
		s.logf("retain deferred fanout wake %s: %v", w.ID, err)
		time.AfterFunc(schedule.DelayedWaitRecoveryDelay, func() { s.releaseFanoutWake(s.runCtx(), w, token, minAt, useQueue) })
		return
	}
	if released {
		w.Claim, w.At = "", nextAt
		s.armFanoutWake(w, true)
	}
}

func (s *Service) rearmFanoutWake(ctx context.Context, w schedule.DelayedWait, persisted bool, why error) {
	if ctx.Err() != nil {
		return
	}
	s.logf("deferred fanout wake %s: %v", w.ID, why)
	nextAt := schedule.DelayedWaitRetryAt()
	if persisted || s.store() != nil {
		rescheduled, err := s.schedule().RescheduleDelayedWait(ctx, w, nextAt, !persisted)
		if err != nil {
			s.logf("rearm deferred fanout wake %s: %v", w.ID, err)
			time.AfterFunc(schedule.DelayedWaitRecoveryDelay, func() { s.rearmFanoutWake(s.runCtx(), w, persisted, why) })
			return
		}
		if !rescheduled {
			return
		}
		persisted = true
	}
	w.At = nextAt
	s.armFanoutWake(w, persisted)
}

// hasDeferredWakeLater reports whether target still has an unread DeferredWake message from sender in relayState.Later.
// Lock order: safe to call while holding s.delayedMu (acquires s.relays.mu).
func (s *Service) hasDeferredWakeLater(ctx context.Context, target, sender string) bool {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(ctx) {
		return true // unreadable state: conservative, do not drop a pending wake
	}
	return slices.ContainsFunc(b.st.Later[target], func(m relayMsg) bool {
		return m.DeferredWake && m.From == sender
	})
}

// cancelFanoutWakes drops pending deferred wakes for (sender, target) once an earlier delivery has already consumed
// sender's DeferredWake messages for target. Rechecks Later under delayedMu so a concurrent new send is never dropped.
func (s *Service) cancelFanoutWakes(ctx context.Context, target string, senders []string) {
	if target == "" || len(senders) == 0 {
		return
	}
	if s.store() != nil {
		for _, sender := range senders {
			removed, err := s.schedule().CancelFanoutWakeWait(ctx, sender, target, func() bool {
				return s.hasDeferredWakeLater(ctx, target, sender)
			})
			if err != nil {
				s.logf("cancel deferred fanout wake %s -> %s: %v", short(sender), short(target), err)
				continue
			}
			for _, id := range removed {
				s.sendFanout.stopTimer(id)
			}
		}
		return
	}
	// Storeless fallback.
	for _, sender := range senders {
		if s.hasDeferredWakeLater(ctx, target, sender) {
			continue
		}
		var removed []string
		f := &s.sendFanout
		f.mu.Lock()
		for id, w := range f.pending {
			if w.Fanout != nil && w.Fanout.Sender == sender && w.Fanout.Target == target {
				delete(f.pending, id)
				removed = append(removed, id)
			}
		}
		f.mu.Unlock()
		for _, id := range removed {
			f.stopTimer(id)
		}
	}
}
