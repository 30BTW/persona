package assistant

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/rpc"
)

// conversation_send broadcast pacing: a sender past its wake cap (keptwatch.Wide in keptwatch.Window) keeps the excess messages in relay_later with a durable deferred wake (#14352) ordered by keptwatch.NextSlot; any earlier receiver wake piggybacks and drops the wake (no double wake). wake_by deadlines use NotBefore and are isolated from cap ordering; explicit wake:false never wakes later; already-woken targets and owner quotes go immediately.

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

// sendFanout tracks whom each sender woke lately (keptwatch.Woken), local deferred-wake timers and the storeless pending list. Lock order: delayedMu -> relays.mu -> sendFanout.mu -> the Woken leaf.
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

// nextFanoutSlot is keptwatch.NextSlot over sender's deferred wakes among waits; deadline waits carry NotBefore.
func nextFanoutSlot(actual map[string]time.Time, waits []schedule.DelayedWait, sender, excludeID string, beforeAt, now time.Time) time.Time {
	var queued []keptwatch.Queued
	for _, w := range waits {
		if w.Kind == schedule.DelayedFanoutWake && w.Fanout != nil && w.Fanout.Sender == sender {
			queued = append(queued, keptwatch.NewDeadlineQueued(w.ID, w.Fanout.Target, w.At, w.Fanout.NotBefore, w.Claim != ""))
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

// scheduleDeferredWake persists and arms a deferred wake; notBefore zero is the cap slot, non-zero a wake_by deadline.
func (s *Service) scheduleDeferredWake(ctx context.Context, sender, target, machine string, notBefore, now time.Time) time.Time {
	now = now.UTC()
	deadline := notBefore.UTC()
	slot := func(waits []schedule.DelayedWait) time.Time {
		if !deadline.IsZero() {
			return deadline
		}
		return nextFanoutSlot(s.sendFanout.SenderWindow(sender, now), waits, sender, "", time.Time{}, now)
	}
	newWait := func(at time.Time) schedule.DelayedWait {
		return schedule.NewFanoutDelayedWait("fanout_"+randomHex(12), sender, target, machine, at, deadline)
	}
	if s.store() != nil {
		w, err := s.schedule().PersistDeferredWake(ctx, sender, target, machine, deadline, now)
		if err == nil {
			s.armFanoutWake(w, true)
			return w.At
		}
		s.logf("persist deferred fanout wake %s -> %s: %v", short(sender), short(target), err)
		fallback := newWait(slot(nil))
		s.armFanoutWake(fallback, false)
		return fallback.At
	}
	f := &s.sendFanout // storeless fallback (in-memory tests without a Store)
	f.mu.Lock()
	if f.pending == nil {
		f.pending = map[string]schedule.DelayedWait{}
	}
	waits := make([]schedule.DelayedWait, 0, len(f.pending))
	for _, w := range f.pending {
		waits = append(waits, w)
	}
	for _, existing := range waits {
		if existing.Fanout == nil || existing.Fanout.Sender != sender || existing.Fanout.Target != target {
			continue
		}
		at := slot(waits)
		if deadline.IsZero() { // cap slot excludes this binding itself, mirroring PersistDeferredWake
			at = nextFanoutSlot(s.sendFanout.SenderWindow(sender, now), waits, sender, existing.ID, existing.At, now)
		}
		if existing.At.After(at) { // shorten an earlier cap/deadline binding (storeless parity)
			existing.At = at.UTC()
			if deadline.IsZero() {
				existing.Fanout.NotBefore = time.Time{}
			} else {
				existing.Fanout.NotBefore = deadline
			}
			f.pending[existing.ID] = existing
		}
		f.mu.Unlock()
		s.armFanoutWake(existing, false)
		return existing.At
	}
	w := newWait(slot(waits))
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

// runFanoutWake fires at w.At: claims the durable wait, checks that a wake-intended kept message from sender still waits for target, enforces the per-sender cap, promotes the message(s) to the back of target's relay queue, and drains it.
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
	woken := s.promoteFanoutWake(ctx, sender, target, time.Now())
	if at, behind, again := woken.Again(); again {
		retryAt(at, behind)
		return
	}
	if next := woken.Next(); !next.IsZero() {
		retryAt(next, false) // re-arm at the next remaining deadline; the drain's carry settles it
	} else {
		complete()
	}
	if !woken.Moved() {
		return
	}
	machine := w.Fanout.MachineID
	if machine == "" {
		machine = s.settings(ctx).MachineID
	}
	if machine != "" {
		s.archive().ReopenForMessage(machine, target)
		s.signalInTurn(ctx, machine, target)
	}
	s.publish(context.WithoutCancel(ctx))
	go s.releaseHeldAsks(target)
	if machine != "" && !s.drainConversations(machine, []string{target}) {
		s.drainAfter(machine, target, relayRetryGap)
	}
}

// promoteFanoutWake moves what sender's due deferred wakes keep for target into target's queue (relay.Receiver.Wake).
func (s *Service) promoteFanoutWake(ctx context.Context, sender, target string, now time.Time) relay.Woken {
	at := relayReceiver{s: s, to: target, now: now.UTC()}
	route := s.relayRouteFor(ctx, sender)
	route.queue = true
	woken := relay.NewReceiver(&s.relays.mu, at).Wake(ctx, &quietWake{relayReceiver: at, sender: sender, route: route}, at.now)
	if why := woken.Refused(); why != nil {
		s.logf("deferred fanout wake %s -> %s refused by relay limits: %v", short(sender), short(target), why)
	}
	return woken
}

// relayReceiver is conversation to's part of the relay state at now, as conversation/relay works on it (relay.Book).
type relayReceiver struct {
	s   *Service
	to  string
	now time.Time
}

func (r relayReceiver) Load(ctx context.Context) bool { return r.s.relayLocked(ctx) }
func (r relayReceiver) DropExpired()                  { r.s.dropExpiredQuietLocked(r.to, r.now) }
func (r relayReceiver) ID(m relayMsg) string          { return relayMsgID(r.to, m) }
func (r relayReceiver) Same(queued, m relayMsg) bool {
	return r.ID(queued) == r.ID(m) || sameLegacyContinuationRelay(queued, m)
}
func (r relayReceiver) Queue() []relayMsg         { return r.s.relays.st.Queue[r.to] }
func (r relayReceiver) Quiet() []relayMsg         { return r.s.relays.st.Later[r.to] }
func (r relayReceiver) SetQueue(queue []relayMsg) { relay.Put(&r.s.relays.st.Queue, r.to, queue) }
func (r relayReceiver) SetQuiet(quiet []relayMsg) { relay.Put(&r.s.relays.st.Later, r.to, quiet) }
func (r relayReceiver) Queued(m relayMsg, depth int) relayMsg {
	m.QueuedAt, m.Depth = r.now, depth
	return m
}
func (r relayReceiver) Tier(m relayMsg) int   { return relayQueueTier(m) }
func (r relayReceiver) Tried(m relayMsg) bool { return isRelayHeadPinned(m) }
func (r relayReceiver) Sending() bool         { return r.s.relays.draining[r.to] }
func (r relayReceiver) Busy() bool {
	return r.s.relays.draining[r.to] || r.s.relays.laterTrack.HasOwnerInFlight(r.to, r.now)
}
func (r relayReceiver) Reserved(quiet []relayMsg) bool {
	return keptwatch.AnyCarried(r.s.relays.st.LaterSends, func(c relayLaterSend) []relayMsg { return c.Items }, quiet, sameKept)
}
func (r relayReceiver) OwnRows() bool { return r.s.relayLaterStore() != nil }
func (r relayReceiver) Save() error   { return r.s.saveRelayLocked() }
func (r relayReceiver) Reload()       { r.s.relays.loaded = false }
func (r relayReceiver) DeleteRows(quiet []relayMsg) bool {
	return keptwatch.PersistSweep(r.s.runCtx(), r.s.relayLaterStore(), keptwatch.CollectLaterIDs(quiet, relayMsgLaterID), nil, nil, r.s.observeStoreWriteErr)
}
func (r relayReceiver) UpdateRows(quiet []relayMsg) bool {
	return keptwatch.PersistSweep(r.s.runCtx(), r.s.relayLaterStore(), nil, nil, keptwatch.EncodeKept(r.to, quiet, relayMsgLaterID, encodeRelayLaterRow), r.s.observeStoreWriteErr)
}
func (r relayReceiver) SaveReleased(ctx context.Context, quiet []relayMsg) error {
	b := &r.s.relays
	saved := b.st
	saved.Later, saved.LaterSends = nil, nil
	rev, err := keptwatch.PromoteRelayLater(ctx, r.s.store(), &b.rows, relayKey, r.to, keptwatch.CollectLaterIDs(quiet, relayMsgLaterID), b.rev, saved)
	if err != nil {
		return err
	}
	b.persisted, b.rev = cloneRelayState(saved), rev
	return nil
}

// quietWake is the messages of sender's that wake the receiver at their time: keptwatch's, under the sender's wake cap and
// relay limits (relay.Waking).
type quietWake struct {
	relayReceiver
	sender string
	route  relayRoute
	woke   time.Time // when sender woke the receiver before, if again
	again  bool
	hops   map[string]relayHop
	sent   []time.Time
}

func (w *quietWake) Due(quiet []relayMsg) (due, rest []relayMsg, next time.Time) {
	return keptwatch.Due(quiet, w.sender, w.now, relayMsgWake)
}
func (w *quietWake) Message(due []relayMsg) relayMsg {
	title, text := keptwatch.Joined(due, relayMsgWords)
	return relayMsg{From: w.sender, FromTitle: title, Tool: "conversation_send", Text: text, At: due[0].At}
}
func (w *quietWake) TakeSlot() (next time.Time, ok bool) {
	ok, w.woke, w.again, next = w.s.sendFanout.AdmitReturningPrev(w.sender, w.to, w.now)
	return next, ok
}
func (w *quietWake) ReturnSlot() { w.s.sendFanout.Restore(w.sender, w.to, w.woke, w.again, w.now) }
func (w *quietWake) Admit(m relayMsg) (relayMsg, error) {
	b := &w.s.relays
	w.hops, w.sent = maps.Clone(b.st.Hops), slices.Clone(b.sent[[2]string{w.sender, w.to}])
	adm, err := w.s.relayAdmitLocked(w.route, w.sender, w.to, w.now, false)
	if err != nil {
		return relayMsg{}, err
	}
	supervisequeue.Left(b.holdsLocked(&b.st), w.to, w.Queue(), b.sentByLocked(w.to), false)
	m.Hop, m.Answer, m.Due, m.QueuedAt, m.Depth = adm.hop, adm.answer, adm.due.UTC(), w.now, len(w.Queue())+1
	return m, nil
}
func (w *quietWake) Withdraw() {
	w.s.relays.st.Hops = w.hops
	relay.Put(&w.s.relays.sent, [2]string{w.sender, w.to}, w.sent)
}
func (w *quietWake) Refused(quiet []relayMsg, why error) (kept, changed []relayMsg) {
	kept, changed = keptwatch.Unwoken(quiet, w.sender, w.now, relayMsgWake, relayMsg.keptUnwoken)
	for _, m := range changed {
		w.s.noteKeptLocked(keptwatch.WakeRefused, w.to, m, why.Error())
	}
	return kept, changed
}

func relayMsgWake(m relayMsg) (from string, waits bool, at time.Time) {
	return m.From, m.DeferredWake, m.WakeAt
}
func relayMsgWords(m relayMsg) (title, text string) { return m.FromTitle, m.Text }
func (m relayMsg) keptUnwoken(lookBy time.Time) relayMsg {
	m.DeferredWake, m.LookBy = false, cmp.Or(m.LookBy, lookBy)
	return m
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

// hasDeferredWakeLater reports whether target still has an unread DeferredWake message from sender in Later; safe under delayedMu (acquires relays.mu).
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
