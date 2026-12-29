package app

import (
	"context"
	"slices"
	"sync"
)

type saveWaiter struct {
	wantGen uint64
	done    bool
	err     error
}

// RegSnapshot captures a device's push registration identity and monotonic
// generation atomically so deferred saves and revocations fence against the
// exact registration that produced them. All fields are unexported.
type RegSnapshot struct {
	credential   string
	credentialID string
	epoch        uint64
	present      bool
}

// NewRegSnapshot constructs a snapshot for an active push device registration.
func NewRegSnapshot(credential, credentialID string, epoch uint64) RegSnapshot {
	return RegSnapshot{
		credential:   credential,
		credentialID: credentialID,
		epoch:        epoch,
		present:      true,
	}
}

// Present reports whether s captured an active push registration.
func (s RegSnapshot) Present() bool { return s.present }

// MatchesCredential reports whether s belongs to credential.
func (s RegSnapshot) MatchesCredential(credential string) bool {
	return s.present && credential != "" && (s.credential == credential || s.credentialID == credential)
}

// OlderThan reports whether s came from a strictly earlier registration epoch than other.
func (s RegSnapshot) OlderThan(other RegSnapshot) bool {
	return s.present && other.present && s.epoch < other.epoch
}

// Stale reports whether s has been revoked or superseded by the device's
// current registration state, evaluated against an atomic snapshot read by the caller.
func (s RegSnapshot) Stale(
	isRevoked func(string) bool,
	currentPresent bool,
	currentCred, currentCredID string,
	currentEpoch uint64,
) bool {
	if !s.present {
		return false
	}
	if isRevoked != nil && (isRevoked(s.credential) || isRevoked(s.credentialID)) {
		return true
	}
	if !currentPresent {
		return true
	}
	if currentCred != s.credential || currentCredID != s.credentialID {
		return true
	}
	return s.credential == "" && s.credentialID == "" && currentEpoch != s.epoch
}

// SaveTicket identifies one enqueued per-device save handed back to the caller
// for flushing outside the subsystem's state mutex.
type SaveTicket struct {
	device string
	devMu  *sync.Mutex
	waiter *saveWaiter
}

// DeviceSaves serializes coalesced durable writes per device across snapshot
// pauses and revocations:
//   - Concurrent mutations for the same device coalesce onto the latest snapshot
//     and serialize through a per-device mutex so a resumed older save can never
//     overwrite a newer mutation.
//   - Every waiter receives the error from the save attempt that persisted its
//     own generation (never masked by a later generation's nil result).
//   - Invalidate removes the device's pending snapshot, advances its generation
//     so an in-flight or resumed save skips writing stale state, and returns the
//     per-device mutex so revocation can drain any active save call.
//   - A write acknowledged while the gate was paused stays protected until it is
//     persisted, like another waiter, so a later canceled caller cannot drop it.
//
// Lock order is strictly caller.mu -> mu (leaf) and devMu -> quiesce.mu -> mu.
// All fields are unexported.
type DeviceSaves[T any] struct {
	mu       sync.Mutex
	latest   map[string]T
	dirty    map[string]bool
	deferred map[string]bool
	gen      map[string]uint64
	devMu    map[string]*sync.Mutex
	waiters  map[string][]*saveWaiter
}

func (s *DeviceSaves[T]) devLockLocked(device string) *sync.Mutex {
	if s.devMu == nil {
		s.devMu = map[string]*sync.Mutex{}
	}
	m := s.devMu[device]
	if m == nil {
		m = &sync.Mutex{}
		s.devMu[device] = m
	}
	return m
}

// DeviceLock returns device's serialization mutex (creating it if absent).
func (s *DeviceSaves[T]) DeviceLock(device string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.devLockLocked(device)
}

// Generation reports device's current save generation.
func (s *DeviceSaves[T]) Generation(device string) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gen[device]
}

// WaiterCount reports how many callers are currently waiting on device saves.
func (s *DeviceSaves[T]) WaiterCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.waiters)
}

// Enqueue records value as device's latest state, advances its generation,
// marks it dirty for persistence, and returns a SaveTicket for Flush.
// Callers may invoke Enqueue while holding their own state mutex to preserve
// strict update order between in-memory state and persistence snapshots.
func (s *DeviceSaves[T]) Enqueue(device string, value T) SaveTicket {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.latest == nil {
		s.latest = map[string]T{}
	}
	if s.dirty == nil {
		s.dirty = map[string]bool{}
	}
	if s.gen == nil {
		s.gen = map[string]uint64{}
	}
	if s.waiters == nil {
		s.waiters = map[string][]*saveWaiter{}
	}
	s.latest[device] = value
	s.dirty[device] = true
	s.gen[device]++
	w := &saveWaiter{wantGen: s.gen[device]}
	s.waiters[device] = append(s.waiters[device], w)
	return SaveTicket{device: device, devMu: s.devLockLocked(device), waiter: w}
}

// Invalidate drops any queued snapshot for device, advances its generation so
// any in-flight or resumed Flush skips persisting stale state, and returns
// device's serialization mutex (if created) so callers can drain an active
// persist call outside their own lock.
func (s *DeviceSaves[T]) Invalidate(device string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.latest, device)
	delete(s.dirty, device)
	delete(s.deferred, device)
	if s.gen == nil {
		s.gen = map[string]uint64{}
	}
	s.gen[device]++
	return s.devMu[device]
}

// Pending returns SaveTickets (with no waiter) for every device currently
// holding a deferred dirty snapshot ready to flush on resume.
func (s *DeviceSaves[T]) Pending() []SaveTicket {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.dirty) == 0 {
		return nil
	}
	out := make([]SaveTicket, 0, len(s.dirty))
	for device := range s.dirty {
		out = append(out, SaveTicket{device: device, devMu: s.devLockLocked(device)})
	}
	return out
}

func (s *DeviceSaves[T]) removeWaiter(device string, w *saveWaiter) {
	s.mu.Lock()
	list := s.waiters[device]
	if i := slices.Index(list, w); i >= 0 {
		list = slices.Delete(list, i, i+1)
		if len(list) == 0 {
			delete(s.waiters, device)
		} else {
			s.waiters[device] = list
		}
	}
	s.mu.Unlock()
}

func waiterResult(w *saveWaiter) error {
	if w != nil && w.done {
		return w.err
	}
	return nil
}

// Flush drains all pending generations for ticket.device under its per-device
// mutex, respecting gate pause/resume and skipping stale or revoked snapshots.
// isStale is optional and runs outside s.mu against the exact snapshot value
// about to be persisted; if a newer generation arrives concurrently, Flush
// continues draining it instead of dropping the newer write.
func (s *DeviceSaves[T]) Flush(
	ctx context.Context,
	gate WriteGate,
	ticket SaveTicket,
	isStale func(value T) bool,
	persist func(ctx context.Context, value T) error,
) error {
	if ticket.waiter != nil {
		defer s.removeWaiter(ticket.device, ticket.waiter)
	}
	if persist == nil || ticket.devMu == nil {
		return nil
	}
	ticket.devMu.Lock()
	defer ticket.devMu.Unlock()

	first := true
	for {
		s.mu.Lock()
		if !s.dirty[ticket.device] {
			err := waiterResult(ticket.waiter)
			s.mu.Unlock()
			return err
		}
		v, ok := s.latest[ticket.device]
		gen := s.gen[ticket.device]
		delete(s.dirty, ticket.device)
		s.mu.Unlock()
		if !ok {
			s.mu.Lock()
			err := waiterResult(ticket.waiter)
			s.mu.Unlock()
			return err
		}
		release, admitted := gate.AcquireOrDefer(ctx, func() {
			s.mu.Lock()
			if s.gen[ticket.device] == gen {
				if s.dirty == nil {
					s.dirty = map[string]bool{}
				}
				s.dirty[ticket.device] = true
				if s.deferred == nil {
					s.deferred = map[string]bool{}
				}
				s.deferred[ticket.device] = true
			}
			s.mu.Unlock()
		})
		if !admitted {
			s.mu.Lock()
			err := waiterResult(ticket.waiter)
			s.mu.Unlock()
			return err
		}
		// Re-check staleness and revocation after acquiring the write gate so a
		// revoked or superseded snapshot never lands in storage, while allowing
		// any newer generation (e.g. from a re-paired credential) to continue.
		s.mu.Lock()
		_, stillPresent := s.latest[ticket.device]
		genCurrent := stillPresent && s.gen[ticket.device] == gen
		hasOtherWaiter := s.deferred[ticket.device]
		for _, w := range s.waiters[ticket.device] {
			if !w.done && w != ticket.waiter && w.wantGen <= gen {
				hasOtherWaiter = true
				break
			}
		}
		s.mu.Unlock()
		if !genCurrent {
			release()
			if !stillPresent {
				s.mu.Lock()
				err := waiterResult(ticket.waiter)
				s.mu.Unlock()
				return err
			}
			first = false
			continue
		}
		if isStale != nil && isStale(v) {
			release()
			s.mu.Lock()
			for _, w := range s.waiters[ticket.device] {
				if !w.done && gen >= w.wantGen {
					w.done = true
					w.err = nil
				}
			}
			if s.gen[ticket.device] == gen {
				delete(s.latest, ticket.device)
				delete(s.deferred, ticket.device)
				err := waiterResult(ticket.waiter)
				s.mu.Unlock()
				return err
			}
			_, stillPresent = s.latest[ticket.device]
			if !stillPresent {
				err := waiterResult(ticket.waiter)
				s.mu.Unlock()
				return err
			}
			s.mu.Unlock()
			first = false
			continue
		}
		// Only bind persist to the caller's context on its first attempt for its
		// own uncoalesced generation; when draining a newer or shared generation
		// on behalf of other waiters, detach cancellation so one canceled caller
		// cannot fail and drop another caller's live write.
		baseCtx := context.Background()
		if ctx != nil {
			if first && !hasOtherWaiter && (ticket.waiter == nil || gen == ticket.waiter.wantGen) {
				baseCtx = ctx
			} else {
				baseCtx = context.WithoutCancel(ctx)
			}
		}
		first = false
		err := persist(baseCtx, v)
		release()
		s.mu.Lock()
		delete(s.deferred, ticket.device)
		for _, w := range s.waiters[ticket.device] {
			if !w.done && gen >= w.wantGen {
				w.done = true
				w.err = err
			}
		}
		s.mu.Unlock()
	}
}
