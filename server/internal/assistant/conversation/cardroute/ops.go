package cardroute

import (
	"reflect"
	"time"
)

// Snapshot is the complete value of a route at one moment, including independent copies of its slices. It is what a
// caller captures before and after a move whose durable write may fail; Restore puts the first back only while the route is
// as the move left it.
type Snapshot struct {
	value Route
}

// Snapshot captures the full route value.
func (r *Route) Snapshot() Snapshot {
	if r == nil {
		return Snapshot{}
	}
	cp := *r
	cp.ladder = append([]string(nil), r.ladder...)
	cp.machines = append([]string(nil), r.machines...)
	cp.tasks = append([]string(nil), r.tasks...)
	return Snapshot{value: cp}
}

// Restore puts the complete value before back onto r only when r is still exactly as left says: a new stay at the same
// rung, a delivery or a reminder since then is kept. Only the hold clock may differ: a busy rung's is paused at any time
// (PauseHold), which is no new stay. It reports whether it restored. The caller additionally proves r is the same route
// instance and the card is the same occurrence; a same-ID newer card owns a different route and must never be touched.
func (r *Route) Restore(before, left Snapshot) bool {
	if r == nil {
		return false
	}
	now := r.Snapshot()
	now.value.since = left.value.since
	now.value.pauseShift = left.value.pauseShift
	if !reflect.DeepEqual(now, left) {
		return false
	}
	*r = before.value
	return true
}

// RoutedAt is the captured route's route-start time.
func (s Snapshot) RoutedAt() time.Time { return s.value.routedAt }

// Held is the captured route's rung-held time.
func (s Snapshot) Held() time.Time { return s.value.held }

// Retarget moves a route to one new supervisor rung during a task assignment transfer. Unlike MoveRung it keeps the
// per-rung computer slice and the route's machine (the transfer resolves the recipient's computer through the signal
// path), restarts the rung clock and clears delivery/park markers; the todo is bound only when the route had none.
func (r *Route) Retarget(target, todo string, now time.Time) {
	r.ladder, r.step = []string{target}, 0
	if r.todo == "" {
		r.todo = todo
	}
	r.since, r.held = now, now
	r.delivered, r.reminded, r.parked = false, false, false
}

// MoveRung puts the route on one new rung, replacing the ladder and its per-rung computers. routedAt and held stay so
// the migrated relay's At still binds; delivery and wake markers reset for the new rung.
func (r *Route) MoveRung(to, machine string) {
	r.ladder = []string{to}
	r.machines = []string{machine}
	r.step = 0
	r.machine = machine
	r.delivered, r.wakeInFlight = false, false
}

// BindTodo binds the route to the current owning task for its rung.
func (r *Route) BindTodo(todo string) { r.todo = todo }

// AdvanceAfterWake moves a non-chain route one rung up after an in-turn wake ended without action, restarting the rung
// clock and clearing delivered but leaving the wake marker as the caller's wake lifecycle owns it.
func (r *Route) AdvanceAfterWake(now time.Time) (todo, next string, step int) {
	r.step++
	r.since, r.held, r.delivered = now, now, false
	return r.todo, r.At(), r.step
}

// ResetRungClock restarts the current rung's hold clock and clears delivery/wake markers without moving the rung (the
// hard-owner-only candidate path re-evaluates ownership off-lock and keeps the rung).
func (r *Route) ResetRungClock(now time.Time) {
	r.since, r.held, r.delivered, r.wakeInFlight = now, now, false, false
}

// PauseHold restarts the hold clock at now without moving the rung, so a busy rung's paused hold does not count the
// elapsed time (cardpolicy.HoldPause).
func (r *Route) PauseHold(now time.Time) { r.since = now }

// PauseStandalone restarts a bounded standalone card's hold at now while its reviewer is busy, preserving the hold
// duration without extending past held+busyMax or expiresAt-safety. Out-of-order or duplicate timestamps (not after
// since) are treated idempotently so since never rewinds. It never re-holds an unbounded or explicitly released route,
// and leaves standaloneUntil itself untouched so Restore can distinguish pause ticks from real transitions.
func (r *Route) PauseStandalone(now time.Time, busyMax time.Duration, expiresAt time.Time, safety time.Duration) bool {
	if r == nil || !r.standaloneBounded || r.standaloneReleased || r.standaloneUntil.IsZero() {
		return false
	}
	curUntil := r.StandaloneUntil()
	if r.since.IsZero() || !curUntil.After(r.since) {
		return false
	}
	var expCap time.Time
	if !expiresAt.IsZero() {
		expCap = expiresAt
		if safety > 0 {
			expCap = expiresAt.Add(-safety)
		}
		if !now.Before(expCap) {
			return false
		}
	}
	if !now.After(r.since) {
		return true
	}
	hold := curUntil.Sub(r.since)
	next := now.Add(hold)
	if busyMax > 0 && !r.held.IsZero() {
		if cap := r.held.Add(busyMax); next.After(cap) {
			next = cap
		}
	}
	if !expCap.IsZero() && next.After(expCap) {
		next = expCap
	}
	if next.After(curUntil) {
		r.pauseShift = next.Sub(r.standaloneUntil)
	}
	r.since = now
	return true
}

// StandaloneDue reports whether a standalone route should release to the user at now: either it was explicitly
// released (terminal regardless of clock skew), its effective hold expired, or a bounded route reached the pre-expiry
// safety margin while its reviewer is busy.
func (r *Route) StandaloneDue(now, expiresAt time.Time, safety time.Duration, busy bool) bool {
	if r == nil || r.standaloneUntil.IsZero() {
		return false
	}
	if r.standaloneReleased || !now.Before(r.StandaloneUntil()) {
		return true
	}
	return busy && r.standaloneBounded && !expiresAt.IsZero() && safety > 0 && !now.Before(expiresAt.Add(-safety))
}

// Advance moves a non-chain route one rung up its ladder, resetting the rung clock and delivery markers. It returns the
// new rung ("" when the step is past the ladder).
func (r *Route) Advance(now time.Time) string {
	r.step++
	r.since, r.held, r.delivered, r.wakeInFlight = now, now, false, false
	return r.At()
}

// ParkAtSupervisor sends a card past its last rung back to its task's supervisor at rung 0 and keeps it there, reminded
// once. The rung clock and delivery markers restart.
func (r *Route) ParkAtSupervisor(now time.Time) {
	r.step, r.reminded, r.parked, r.reminders = 0, true, true, 1
	r.since, r.held, r.delivered, r.wakeInFlight = now, now, false, false
}

// NoteParkedReminder records one reminder of a parked supervisor while the cap allows it. It reports whether the
// reminder was counted (and therefore a signal is due). The caller restarts the parked hold clock where the tick does.
func (r *Route) NoteParkedReminder(now time.Time, max int) bool {
	r.since, r.held = now, now
	if r.reminders >= max {
		return false
	}
	r.reminders++
	return true
}

// CountParkedReminder records one reminder of a parked supervisor without touching the rung clock (the off-lock
// hard-owner recheck path re-applies the park decision after re-reading ownership). It reports whether the reminder was
// counted while under the cap.
func (r *Route) CountParkedReminder(max int) bool {
	if r.reminders >= max {
		return false
	}
	r.reminders++
	return true
}

// MarkParkedAtRungZero puts a past-last-rung route back at its supervisor's rung 0 and marks it parked and reminded once
// without restarting the rung clock (the off-lock hard-owner recheck path).
func (r *Route) MarkParkedAtRungZero() {
	r.step, r.reminded, r.parked, r.reminders = 0, true, true, 1
}

// ClimbChain moves a chain card one conversation up its custody chain. At the main conversation (the last rung) it
// stays parked and is reminded up to max times; it is never handed to the owner. It returns the rung to deliver to now
// ("" when nothing is delivered), its computer and its step.
func (r *Route) ClimbChain(now time.Time, max int) (to, machine string, step int) {
	r.since, r.held, r.delivered, r.wakeInFlight = now, now, false, false
	if r.step+1 < len(r.ladder) {
		r.step++
		return r.At(), r.MachineAt(), r.step
	}
	r.step, r.parked = len(r.ladder)-1, true
	if r.reminders >= max {
		return "", "", r.step
	}
	r.reminders++
	r.reminded = true
	return r.At(), r.MachineAt(), r.step
}

// ClimbTaskLadder extends a supervised task's ladder with up (and their computers upMachines) from the current rung and
// advances one step, as ask_escalate's space hand-up does. The per-rung task list is truncated to the kept prefix. It
// returns the new step.
func (r *Route) ClimbTaskLadder(up, upMachines []string, now time.Time) int {
	ms := append([]string(nil), r.machines...)
	for len(ms) <= r.step {
		ms = append(ms, r.machine)
	}
	r.ladder = append(append([]string(nil), r.ladder[:r.step+1]...), up...)
	r.machines = append(append([]string(nil), ms[:r.step+1]...), upMachines...)
	if len(r.tasks) > r.step+1 {
		r.tasks = r.tasks[:r.step+1]
	}
	r.step++
	r.since, r.held, r.delivered, r.parked = now, now, false, false
	return r.step
}

// ReleaseFailedUnattended ends the hold of an unattended permission whose delivered reviewer turn failed, so askTick
// restores the app controls without a push. failed is the caller's turn fact; the route decides the unattended and
// delivered conditions. It reports whether it released.
func (r *Route) ReleaseFailedUnattended(now time.Time, failed bool) bool {
	if r == nil || !failed || !r.unattended || !r.delivered {
		return false
	}
	r.standaloneUntil = now
	r.standaloneReleased = true
	r.pauseShift = 0
	return true
}

// BecomeStandalone ends the hold of a rung whose conversation takes no message: with no reviewer left the card becomes
// answerable in the owner's app from now on, without a push.
func (r *Route) BecomeStandalone(now time.Time) {
	r.standaloneUntil = now
	r.standaloneReleased = true
	r.pauseShift = 0
}

// SignalRung reports the rung a fresh ask signal should target for todo when the route is still at its first rung and
// has not been delivered. It returns the rung; the caller keeps claimed/told card checks and the missing-card repair.
func (r *Route) SignalRung(todo string) (string, bool) {
	if r == nil || r.todo != todo || r.step != 0 || r.delivered {
		return "", false
	}
	return r.At(), true
}

// MarkDeliveredFor records that rung to has received the card when the route is still bound to it for todo. It reports
// whether the mark applied; the caller keeps the card-level checks (still pending, told, the signal's card list).
func (r *Route) MarkDeliveredFor(todo, to string) bool {
	if r == nil || r.todo != todo || r.At() != to {
		return false
	}
	r.delivered = true
	return true
}

// MarkDeliveredAt records delivery of the relay occurrence at at: held binds a supervisory relay, routedAt a
// standalone one. It reports whether the occurrence still matches; the caller keeps the card-level checks.
func (r *Route) MarkDeliveredAt(at time.Time, routed bool) bool {
	if r == nil || !r.bindsAt(at, routed) {
		return false
	}
	r.delivered = true
	return true
}

// MarkChainDelivered records that rung to's chain relay at at reached it, restarting the rung hold clock at now. It
// applies only while the route still waits at to bound to at; card-level checks (pending, told, unexpired) stay with
// the caller. It reports whether the mark applied.
func (r *Route) MarkChainDelivered(to string, at, now time.Time) bool {
	if r == nil || !r.IsRung(to) || !r.held.Equal(at) {
		return false
	}
	r.delivered, r.since = true, now
	return true
}

// MarkDeliveryFailedAt marks the current rung's relay as not queueable at held only while the route is still that
// occurrence. The marker equals held, so moving rung clears it; it reports whether the mark applied.
func (r *Route) MarkDeliveryFailedAt(held time.Time) bool {
	if r == nil || !r.held.Equal(held) {
		return false
	}
	r.deliveryFailedAt = held
	return true
}

// BeginShownInTurn records that rung to was shown the card in its turn at at, starting the in-turn hold and optionally
// an in-flight wake. It applies only while the route still waits at to, bound to at, and is not yet delivered, and
// returns the previous since/inTurn so the show can be undone. Card-level checks (pending, not told, unexpired) stay
// with the caller.
func (r *Route) BeginShownInTurn(to string, at, now time.Time, forWake bool) (prevSince, prevInTurn time.Time, ok bool) {
	if r == nil || r.At() != to || !r.held.Equal(at) || r.delivered {
		return time.Time{}, time.Time{}, false
	}
	prevSince, prevInTurn = r.since, r.inTurn
	r.delivered, r.since, r.inTurn, r.wakeInFlight = true, now, at, forWake
	return prevSince, prevInTurn, true
}

// ClearWakeInFlightAt clears the in-flight wake marker only while the route is still at to bound to at. It reports
// whether it cleared.
func (r *Route) ClearWakeInFlightAt(to string, at time.Time) bool {
	if r == nil || r.At() != to || !r.held.Equal(at) {
		return false
	}
	r.wakeInFlight = false
	return true
}

// UndoShownInTurn ends the wake that carried the card to rung to at at and failed without delivery. The in-flight marker
// goes whatever became of the card; the values from BeginShownInTurn come back only while the card is still open and
// shown in turn there. It reports whether they did.
func (r *Route) UndoShownInTurn(to string, at, prevSince, prevInTurn time.Time, open bool) bool {
	if !r.ClearWakeInFlightAt(to, at) || !open || !r.delivered || !r.inTurn.Equal(at) {
		return false
	}
	r.delivered, r.since, r.inTurn = false, prevSince, prevInTurn
	return true
}

// bindsAt reports whether a relay occurrence at at binds this route: held for a supervisory relay, routedAt for a
// standalone one.
func (r *Route) bindsAt(at time.Time, routed bool) bool {
	if r == nil {
		return false
	}
	if routed {
		return r.held.Equal(at)
	}
	return r.routedAt.Equal(at)
}

// BindsOccurrence reports whether the route is still the occurrence a deferred card pinned: a supervisory relay binds
// to its held time, any other relay to routedAt. The caller separately proves the card is the same occurrence via
// CreatedAt, since a card ID recurs across occurrences.
func (r *Route) BindsOccurrence(at time.Time, routed bool) bool {
	return r != nil && r.bindsAt(at, routed)
}

// BindsWake reports whether a relay occurrence at at for rung to still binds this route. A supervisory (CardRouted)
// relay binds to the rung's held time; a non-supervisory one binds to routedAt and the standalone window. The card-level
// claimed/told/expiry checks stay with the caller.
func (r *Route) BindsWake(to string, at time.Time, routed bool, now time.Time) bool {
	if r == nil || r.At() != to {
		return false
	}
	if routed {
		return r.held.Equal(at)
	}
	return r.routedAt.Equal(at) && !r.standaloneReleased && now.Before(r.StandaloneUntil())
}
