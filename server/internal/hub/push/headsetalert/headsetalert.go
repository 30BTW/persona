// Package headsetalert decides which screen rings first while the owner wears a headset.
//
// A headset that declares Feature and FormFactor in client_hello reports every 15 seconds whether it is worn
// (wearing_state). A report is good for 45 seconds at most; off_head, unknown and a closed socket end it at once.
// While a headset is worn and can draw a card, a new card is leased to it:
//
//   - Only the headset gets the card. Everything else (phone pushes and sockets, offline rings, web push) waits up to
//     2 seconds for the receipt of its first drawn frame (interaction_seen, engagement "shown").
//   - A receipt in time holds the others for 15 seconds, or 60 seconds in all once the owner opened the card
//     ("engaged"), and tells desktops to mute their banner (alert_lease, phase "held").
//   - Without a receipt, when the hold runs out, or when the headset is taken off or disconnects, the lease is
//     released and the others ring at once.
//   - A resolved card, or one the owner put off ("deferred"), ends the lease and nothing rings.
//
// A card with less than a minute left is never leased: everything rings together.
//
//persona:layer library
package headsetalert

import (
	"encoding/json"
	"maps"
	"strings"
	"sync"
	"time"
)

const (
	// Feature is what a headset that reports wearing_state declares in client_hello.
	Feature = "xr_presence_v1"
	// FormFactor is the device_form_factor of a headset.
	FormFactor = "xr"

	reportTTL = 45 * time.Second
	shownWait = 2 * time.Second
	holdFor   = 15 * time.Second
	holdMax   = time.Minute
	lastCall  = time.Minute // a card with less time left than this rings everywhere, so no hold outlasts its card

	phaseHeld     = "held"
	phaseReleased = "released"
	phaseEnded    = "ended"
)

// IsHeadset reports whether a client_hello's device_form_factor names a headset.
func IsHeadset(formFactor string) bool {
	return strings.EqualFold(strings.TrimSpace(formFactor), FormFactor)
}

// Arbiter holds which headsets are worn and the cards leased to them, for connections of type C. The zero value is
// ready to use. Callbacks run after its lock is released, so they may take the caller's own locks.
type Arbiter[C comparable] struct {
	mu       sync.Mutex
	headsets map[owner[C]]*headset[C]
	leases   map[occurrence]*lease[C]
}

// owner names a headset by its device credential, which outlives a reconnect, or by its connection without one.
type owner[C comparable] struct {
	device string
	conn   C
}

type headset[C comparable] struct {
	conn   C
	seq    int64
	at     time.Time
	worn   bool
	expiry *time.Timer
}

type occurrence struct {
	id        string
	createdAt int64
}

type lease[C comparable] struct {
	headset   owner[C]
	conn      C
	id        string
	createdAt time.Time
	startedAt time.Time
	timer     *time.Timer
	send      func([]byte)
	ring      func(C)
}

func ownerOf[C comparable](conn C, device string) owner[C] {
	if device != "" {
		return owner[C]{device: device}
	}
	return owner[C]{conn: conn}
}

// Wearing takes a headset's wearing_state frame. One older than the last (seq) is ignored.
func (a *Arbiter[C]) Wearing(conn C, device string, frame []byte) {
	var in struct {
		State      string `json:"state"`
		CanPresent bool   `json:"can_present"`
		Seq        int64  `json:"seq"`
		TTLMS      int64  `json:"ttl_ms"`
	}
	if json.Unmarshal(frame, &in) != nil {
		return
	}
	ttl := reportTTL
	if in.TTLMS > 0 && in.TTLMS < ttl.Milliseconds() {
		ttl = time.Duration(in.TTLMS) * time.Millisecond
	}
	key := ownerOf(conn, device)
	a.mu.Lock()
	h := a.headsets[key]
	if h == nil || h.conn != conn {
		if a.headsets == nil {
			a.headsets = map[owner[C]]*headset[C]{}
		}
		if h != nil && h.expiry != nil {
			h.expiry.Stop()
		}
		h = &headset[C]{conn: conn}
		a.headsets[key] = h
	}
	if in.Seq > 0 {
		if in.Seq <= h.seq {
			a.mu.Unlock()
			return
		}
		h.seq = in.Seq
	}
	if h.expiry != nil {
		h.expiry.Stop()
		h.expiry = nil
	}
	h.at = time.Now()
	h.worn = in.CanPresent && strings.EqualFold(strings.TrimSpace(in.State), "on_head")
	if h.worn {
		at := h.at
		h.expiry = time.AfterFunc(ttl, func() { a.lapsed(key, h, at) })
		a.mu.Unlock()
		return
	}
	released := a.takeLocked(func(l *lease[C]) bool { return l.headset == key })
	a.mu.Unlock()
	release(released)
}

// lapsed ends the report made at, unless a newer one replaced it.
func (a *Arbiter[C]) lapsed(key owner[C], h *headset[C], at time.Time) {
	a.mu.Lock()
	if a.headsets[key] != h || !h.at.Equal(at) {
		a.mu.Unlock()
		return
	}
	h.worn, h.expiry = false, nil
	released := a.takeLocked(func(l *lease[C]) bool { return l.headset == key })
	a.mu.Unlock()
	release(released)
}

// Gone forgets a closed connection and releases the cards it held.
func (a *Arbiter[C]) Gone(conn C) {
	a.mu.Lock()
	maps.DeleteFunc(a.headsets, func(_ owner[C], h *headset[C]) bool {
		if h.conn != conn {
			return false
		}
		if h.expiry != nil {
			h.expiry.Stop()
		}
		return true
	})
	released := a.takeLocked(func(l *lease[C]) bool { return l.conn == conn })
	a.mu.Unlock()
	release(released)
}

// Worn is the connection of the headset the owner wears, the one that reported last when there are several, or the
// zero C.
func (a *Arbiter[C]) Worn() C {
	a.mu.Lock()
	defer a.mu.Unlock()
	conn, _ := a.wornLocked()
	return conn
}

func (a *Arbiter[C]) wornLocked() (conn C, key owner[C]) {
	var at time.Time
	for k, h := range a.headsets {
		if h.worn && (at.IsZero() || h.at.After(at)) {
			conn, key, at = h.conn, k, h.at
		}
	}
	return conn, key
}

// Offer leases a card to the worn headset. show sends it there and says whether the headset's socket took it; send
// tells the clients about the lease (alert_lease); ring alerts everything else, should the lease be released. False
// means the card is not leased, and the caller alerts as if there were no headset.
func (a *Arbiter[C]) Offer(id string, createdAt, expiresAt time.Time, show func(C) bool, send func([]byte), ring func(C)) bool {
	var none C
	now := time.Now()
	key := occurrence{id, createdAt.UnixNano()}
	a.mu.Lock()
	conn, headset := a.wornLocked()
	if id == "" || conn == none || a.leases[key] != nil || !expiresAt.IsZero() && expiresAt.Sub(now) < lastCall {
		a.mu.Unlock()
		return false
	}
	l := &lease[C]{headset: headset, conn: conn, id: id, createdAt: createdAt, startedAt: now, send: send, ring: ring}
	if a.leases == nil {
		a.leases = map[occurrence]*lease[C]{}
	}
	a.leases[key] = l
	a.waitLocked(l, shownWait)
	a.mu.Unlock()
	if show(conn) {
		return true
	}
	// Released meanwhile: everything else rang already.
	return len(a.take(func(x *lease[C]) bool { return x == l })) == 0
}

// waitLocked releases l after d, instead of when it was to be released before.
func (a *Arbiter[C]) waitLocked(l *lease[C], d time.Duration) {
	if l.timer != nil {
		l.timer.Stop()
	}
	var timer *time.Timer
	timer = time.AfterFunc(d, func() { release(a.take(func(x *lease[C]) bool { return x == l && x.timer == timer })) })
	l.timer = timer
}

// Seen takes a client's interaction_seen frame as the receipt for a card leased to it.
func (a *Arbiter[C]) Seen(conn C, device string, frame []byte) {
	var in struct {
		ID         string    `json:"interaction_id"`
		CreatedAt  time.Time `json:"created_at"`
		Engagement string    `json:"engagement"`
	}
	if json.Unmarshal(frame, &in) != nil {
		return
	}
	key := ownerOf(conn, device)
	mine := func(l *lease[C]) bool {
		return l.headset == key && l.id == in.ID && (in.CreatedAt.IsZero() || l.createdAt.Equal(in.CreatedAt))
	}
	now := time.Now()
	hold := now.Add(holdFor)
	switch strings.ToLower(strings.TrimSpace(in.Engagement)) {
	case "deferred":
		end(a.take(mine))
		return
	case "engaged":
		hold = now.Add(holdMax) // cut to the whole lease's limit below
	case "", "shown":
	default:
		return
	}
	a.mu.Lock()
	var l *lease[C]
	for _, x := range a.leases {
		if mine(x) && (l == nil || x.startedAt.After(l.startedAt)) {
			l = x
		}
	}
	if l == nil {
		a.mu.Unlock()
		return
	}
	if limit := l.startedAt.Add(holdMax); hold.After(limit) {
		hold = limit
	}
	a.waitLocked(l, hold.Sub(now))
	a.mu.Unlock()
	l.tell(phaseHeld, hold)
}

// End ends a resolved or withdrawn card's lease: nothing else rings. A zero createdAt is any occurrence of id.
func (a *Arbiter[C]) End(id string, createdAt time.Time) {
	end(a.take(func(l *lease[C]) bool {
		return l.id == id && (createdAt.IsZero() || l.createdAt.IsZero() || l.createdAt.Equal(createdAt))
	}))
}

func (a *Arbiter[C]) take(which func(*lease[C]) bool) []*lease[C] {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.takeLocked(which)
}

// takeLocked removes the leases which picks. Whoever took a lease settles it, once.
func (a *Arbiter[C]) takeLocked(which func(*lease[C]) bool) []*lease[C] {
	var out []*lease[C]
	maps.DeleteFunc(a.leases, func(_ occurrence, l *lease[C]) bool {
		if !which(l) {
			return false
		}
		l.timer.Stop()
		out = append(out, l)
		return true
	})
	return out
}

func release[C comparable](leases []*lease[C]) {
	for _, l := range leases {
		l.tell(phaseReleased, time.Time{})
		l.ring(l.conn)
	}
}

func end[C comparable](leases []*lease[C]) {
	for _, l := range leases {
		l.tell(phaseEnded, time.Time{})
	}
}

// tell sends the lease's state. A desktop mutes its banner, and keeps its list, while the headset holds the card.
func (l *lease[C]) tell(phase string, until time.Time) {
	msg := map[string]any{"type": "alert_lease", "interaction_id": l.id, "phase": phase, "mute_mac_banner": phase == phaseHeld}
	if !l.createdAt.IsZero() {
		msg["created_at"] = l.createdAt.UTC().Format(time.RFC3339Nano)
	}
	if !until.IsZero() {
		msg["until"] = until.UTC().Format(time.RFC3339Nano)
	}
	if b, err := json.Marshal(msg); err == nil {
		l.send(b)
	}
}
