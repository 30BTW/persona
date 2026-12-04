package assistant

import (
	"context"
	"maps"
	"strings"
	"time"
)

const (
	supervisionHoldsKey         = "assistant.supervision_holds"
	supervisionStallsHandledKey = "assistant.supervision_stalls_handled"
)

// supervisionStallRef identifies one stalled or no_progress stretch delivered in a supervision round.
type supervisionStallRef struct {
	Todo    string `json:"todo"`
	Kind    string `json:"kind"`
	Key     string `json:"key"`
	Machine string `json:"machine,omitempty"`
	Session string `json:"session,omitempty"`
}

type handledStall struct {
	Key string    `json:"key"`
	At  time.Time `json:"at"`
}

type supervisionHold struct {
	At           time.Time             `json:"at"`
	Machine      string                `json:"machine,omitempty"`
	RelayID      string                `json:"relay_id,omitempty"`
	PushReleased bool                  `json:"push_released,omitempty"` // the next input may already have started
	Visible      bool                  `json:"visible,omitempty"`
	Stalled      []supervisionStallRef `json:"stalled,omitempty"`
}

// supervisionEnd carries a turn's hold to the push and channel decisions after the active hold has been cleared.
type supervisionEnd struct {
	key      string
	hold     supervisionHold
	retained bool // the turn still had background work when it stopped
}

type supervisionEndKey struct{}

func (h supervisionHold) active(now time.Time) bool {
	return !h.At.IsZero() && now.Sub(h.At) <= superviseHoldMax
}

// loadSupervisionHoldsLocked reads the manager's hold document before its first use. supervise.mu is held.
func (s *Service) loadSupervisionHoldsLocked(ctx context.Context) error {
	b := &s.supervise
	if b.holdsLoaded {
		return nil
	}
	var holds map[string]supervisionHold
	if st := s.store(); st != nil {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := st.Setting(cctx, supervisionHoldsKey, &holds); err != nil {
			s.logf("supervise: load push holds: %v", err)
			return err
		}
	}
	if holds == nil {
		holds = make(map[string]supervisionHold)
	}
	b.holds, b.holdsLoaded = holds, true
	return nil
}

// saveSupervisionHoldsLocked serializes each whole-document write with the in-memory transition.
// A failed write remains dirty so the next change or supervision sweep can retry it.
func (s *Service) saveSupervisionHoldsLocked(ctx context.Context) error {
	b := &s.supervise
	if !b.holdsDirty {
		return nil
	}
	if st := s.store(); st != nil {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := st.PutSetting(cctx, supervisionHoldsKey, b.holds); err != nil {
			s.logf("supervise: save push holds: %v", err)
			return err
		}
	}
	b.holdsDirty = false
	return nil
}

// expireSupervisionHolds drops orphaned entries on startup and during the supervision sweep.
func (s *Service) expireSupervisionHolds(ctx context.Context, now time.Time) bool {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	loaded := b.holdsLoaded
	if s.loadSupervisionHoldsLocked(ctx) != nil {
		return false
	}
	changed := !loaded && len(b.holds) > 0
	for id, h := range b.holds {
		if !h.active(now) {
			delete(b.holds, id)
			b.holdsDirty = true
			changed = true
		}
	}
	for id, pending := range b.pendingHolds {
		if !pending.active(now) {
			delete(b.pendingHolds, id)
		}
	}
	_ = s.saveSupervisionHoldsLocked(ctx)
	return changed
}

// stallRefsOf extracts the stalled and no_progress signal stretches carried by a supervision relay message.
func stallRefsOf(msg relayMsg) []supervisionStallRef {
	signals, ok := decodeDigestSignals(msg.Signals)
	if !ok || len(signals) == 0 {
		return nil
	}
	var out []supervisionStallRef
	for _, g := range signals {
		if (g.Kind == sigStalled || g.Kind == sigNoProgress) && g.Todo != "" && g.Session != "" && g.Key != "" {
			out = append(out, supervisionStallRef{
				Todo:    g.Todo,
				Kind:    g.Kind,
				Key:     g.Key,
				Machine: g.Machine,
				Session: g.Session,
			})
		}
	}
	return out
}

func stalledHandledMapKey(todoID, kind, session string) string {
	return todoID + "|" + kind + "|" + session
}

// loadStallsHandledLocked reads handled stall stretches before first use. supervise.mu is held.
func (s *Service) loadStallsHandledLocked(ctx context.Context) error {
	b := &s.supervise
	if b.stallsHandledLoaded {
		return nil
	}
	var handled map[string]handledStall
	if st := s.store(); st != nil {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := st.Setting(cctx, supervisionStallsHandledKey, &handled); err != nil {
			s.logf("supervise: load handled stalls: %v", err)
			return err
		}
	}
	if handled == nil {
		handled = make(map[string]handledStall)
	}
	b.stallsHandled, b.stallsHandledLoaded = handled, true
	return nil
}

func (s *Service) saveStallsHandledLocked(ctx context.Context) error {
	b := &s.supervise
	if !b.stallsHandledDirty {
		return nil
	}
	if st := s.store(); st != nil {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := st.PutSetting(cctx, supervisionStallsHandledKey, b.stallsHandled); err != nil {
			s.logf("supervise: save handled stalls: %v", err)
			return err
		}
	}
	b.stallsHandledDirty = false
	return nil
}

// markStalledHandledLocked durably records that the supervisor handled these stalled/no_progress stretches.
// supervise.mu is held.
func (s *Service) markStalledHandledLocked(ctx context.Context, refs []supervisionStallRef, now time.Time) error {
	if len(refs) == 0 {
		return nil
	}
	if err := s.loadStallsHandledLocked(ctx); err != nil {
		return err
	}
	b := &s.supervise
	previous := maps.Clone(b.stallsHandled)
	changed := false
	at := now.UTC()
	for _, ref := range refs {
		if ref.Todo == "" || ref.Kind == "" || ref.Session == "" || ref.Key == "" {
			continue
		}
		k := stalledHandledMapKey(ref.Todo, ref.Kind, ref.Session)
		if cur, ok := b.stallsHandled[k]; ok && cur.Key == ref.Key {
			continue
		}
		b.stallsHandled[k] = handledStall{Key: ref.Key, At: at}
		changed = true
	}
	if !changed {
		return nil
	}
	b.stallsHandledDirty = true
	if err := s.saveStallsHandledLocked(ctx); err != nil {
		b.stallsHandled = previous
		b.stallsHandledDirty = false
		return err
	}
	return nil
}

// stalledHandled reports whether the supervisor already handled this exact stalled or no_progress stretch.
// The second return is false when persisted handling state could not be read; callers stopping an Agent fail safe.
func (s *Service) stalledHandled(ctx context.Context, todoID, kind, session, key string) (handled, known bool) {
	if todoID == "" || kind == "" || session == "" || key == "" {
		return false, true
	}
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := s.loadStallsHandledLocked(ctx); err != nil {
		return false, false
	}
	entry, ok := b.stallsHandled[stalledHandledMapKey(todoID, kind, session)]
	return ok && entry.Key == key, true
}

// pruneHandledStalls drops handled stall markers for closed or deleted todos.
func (s *Service) pruneHandledStalls(ctx context.Context, openIDs map[string]bool) {
	if openIDs == nil {
		return
	}
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	if s.loadStallsHandledLocked(ctx) != nil || len(b.stallsHandled) == 0 {
		return
	}
	changed := false
	for k := range b.stallsHandled {
		todoID, _, _ := strings.Cut(k, "|")
		if !openIDs[todoID] {
			delete(b.stallsHandled, k)
			changed = true
		}
	}
	if changed {
		b.stallsHandledDirty = true
		_ = s.saveStallsHandledLocked(ctx)
	}
}

// holdPushes records a supervision wake before dispatch so that even its first tool call can see the hold.
func (s *Service) holdPushes(ctx context.Context, id string) error {
	_, err := s.holdPushesFor(ctx, id, supervisionHold{})
	return err
}

// holdPushesFor records the supervision delivery and the stalled stretches that it covers.
func (s *Service) holdPushesFor(ctx context.Context, id string, hold supervisionHold) (time.Time, error) {
	b := &s.supervise
	b.mu.Lock()
	if err := s.loadSupervisionHoldsLocked(ctx); err != nil {
		b.mu.Unlock()
		return time.Time{}, err
	}
	previous, existed := b.holds[id]
	hold.At = time.Now().UTC()
	// A retry keeps the delivery ID even if a node already took the first send.
	// Keep decisions made during that delivery while replacing its attempt timestamp.
	if hold.RelayID != "" {
		for _, prior := range [...]supervisionHold{previous, b.pendingHolds[id]} {
			if prior.RelayID == hold.RelayID && prior.active(hold.At) {
				hold.PushReleased = hold.PushReleased || prior.PushReleased
				hold.Visible = hold.Visible || prior.Visible
			}
		}
	}
	b.holds[id] = hold
	b.holdsDirty = true
	if err := s.saveSupervisionHoldsLocked(ctx); err != nil {
		if existed {
			b.holds[id] = previous
		} else {
			delete(b.holds, id)
		}
		b.mu.Unlock()
		return time.Time{}, err
	}
	delete(b.sideLinks, id)
	delete(b.pendingHolds, id)
	b.mu.Unlock()
	s.publish(ctx)
	return hold.At, nil
}

// releasePushes runs before a competing input reaches the node. Give up the
// conversation-wide push hold while keeping the exact relay eligible to finish.
func (s *Service) releasePushes(ctx context.Context, id string) error {
	key := s.supervisionHoldKey(ctx, id)
	b := &s.supervise
	b.mu.Lock()
	if err := s.loadSupervisionHoldsLocked(ctx); err != nil {
		b.mu.Unlock()
		return err
	}
	now := time.Now()
	hold, held := b.holds[key]
	changed := held && !hold.PushReleased
	if changed {
		if hold.RelayID != "" && hold.active(now) {
			hold.PushReleased = true
			b.holds[key] = hold
		} else {
			delete(b.holds, key) // older holds have no exact delivery identity
		}
		b.holdsDirty = true
	}
	if pending, ok := b.pendingHolds[key]; ok {
		if pending.active(now) {
			pending.PushReleased = true
			b.pendingHolds[key] = pending
		} else {
			delete(b.pendingHolds, key)
		}
	}
	delete(b.sideLinks, key)
	err := s.saveSupervisionHoldsLocked(ctx)
	b.mu.Unlock()
	if changed {
		s.publish(ctx)
	}
	return err
}

func (s *Service) discardSupervisionHold(ctx context.Context, id string) error {
	_, err := s.clearSupervisionHold(ctx, s.supervisionHoldKey(ctx, id), time.Time{})
	return err
}

// clearSupervisionHold takes the ended turn's hold, leaving any hold installed after its end.
// A zero end time discards the whole hold, including any side-supervision links.
func (s *Service) clearSupervisionHold(ctx context.Context, id string, endedAt time.Time) (supervisionHold, error) {
	b := &s.supervise
	b.mu.Lock()
	if err := s.loadSupervisionHoldsLocked(ctx); err != nil {
		b.mu.Unlock()
		return supervisionHold{}, err
	}
	h, held := b.holds[id]
	if pending, ok := b.pendingHolds[id]; ok && (endedAt.IsZero() || !pending.At.After(endedAt)) {
		delete(b.pendingHolds, id)
	}
	if endedAt.IsZero() {
		delete(b.sideLinks, id)
	} else if h.At.After(endedAt) {
		h, held = supervisionHold{}, false
	}
	if held {
		delete(b.holds, id)
		b.holdsDirty = true
	}
	err := s.saveSupervisionHoldsLocked(ctx)
	b.mu.Unlock()
	if held {
		s.publish(ctx)
	}
	if !h.active(time.Now()) {
		h = supervisionHold{}
	}
	return h, err
}

func (s *Service) endSupervisionTurn(ctx context.Context, id string, at time.Time, continuing bool) supervisionEnd {
	key := s.supervisionHoldKey(ctx, id)
	if !continuing {
		hold, _ := s.clearSupervisionHold(ctx, key, at)
		return supervisionEnd{key: key, hold: hold}
	}
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	if hold := b.holds[key]; hold.active(at) && !hold.At.After(at) {
		return supervisionEnd{key: key, hold: hold, retained: true}
	}
	return supervisionEnd{}
}

// endedSupervisionMatches verifies a released hold against the completion's
// transcript. The node can run the queued input without reporting a stop in between.
func (s *Service) endedSupervisionMatches(ctx context.Context, id string, end supervisionEnd) bool {
	return !end.hold.At.IsZero() && (!end.hold.PushReleased || s.supervisionTurnIsCurrent(ctx, id, end.hold))
}

// supervising reports whether the current supervision round holds the conversation's pushes.
func (s *Service) supervising(id string) bool {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	hold := b.holds[id]
	return !hold.PushReleased && hold.active(time.Now())
}

func (s *Service) heldConversations() []string {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	out := make([]string, 0, len(b.holds))
	for id, hold := range b.holds {
		if !hold.PushReleased && hold.active(now) {
			out = append(out, id)
		}
	}
	return out
}
