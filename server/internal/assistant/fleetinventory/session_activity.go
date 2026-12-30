package fleetinventory

import (
	"context"
	"math"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// ReceiptStore is the optional read-receipt half of the store.
type ReceiptStore interface {
	SeenTimes(ctx context.Context) (map[[2]string]time.Time, error)
	MarkSeen(ctx context.Context, machine, session string, at time.Time) error
}

// EngagementStore is the optional open/message engagement half of the store.
type EngagementStore interface {
	RecordSessionOpened(ctx context.Context, machine, session string, at time.Time, openEMA float64) error
	RecordSessionUserMessage(ctx context.Context, machine, session string, at time.Time) error
	SessionEngagements(ctx context.Context) (map[[2]string]db.SessionEngagement, error)
}

// ActivityHost gives the list owner its lazily resolved store, the missing-table sentinel and the service logger.
type ActivityHost interface {
	Receipts() ReceiptStore
	MissingTable(error) bool
	Logf(format string, args ...any)
}

const (
	openEMAHalfLife  = 7 * 24 * time.Hour
	openEMADampenFor = 5 * time.Minute
)

// nextOpenEMA updates the 7-day decayed visit counter with 5-minute repeat dampening per session (#18806).
func nextOpenEMA(prev float64, prevAt, now time.Time) float64 {
	if prev < 0 || math.IsNaN(prev) || math.IsInf(prev, 0) {
		prev = 0
	}
	if prevAt.IsZero() || prev == 0 {
		return prev + 1
	}
	elapsed := now.Sub(prevAt)
	if elapsed < openEMADampenFor {
		return prev
	}
	decayed := prev * math.Pow(2, -elapsed.Hours()/openEMAHalfLife.Hours())
	return decayed + 1
}

// LoadSeen reads the receipt table once, merging receipts marked meanwhile. It reports whether this call loaded it;
// a failed read is retried by the next call.
func (l *SessionList) LoadSeen(ctx context.Context, h ActivityHost) bool {
	l.mu.Lock()
	loaded := l.seenLoaded
	l.mu.Unlock()
	if loaded {
		return false
	}
	st := h.Receipts()
	if st == nil {
		return false
	}
	m, err := st.SeenTimes(ctx)
	if err != nil {
		if h.MissingTable(err) {
			l.mu.Lock()
			l.seenLoaded = true
			l.mu.Unlock()
		} else {
			h.Logf("load seen times: %v", err)
		}
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.seenLoaded { // another call read them meanwhile
		return false
	}
	for k, v := range l.seen { // a receipt marked meanwhile is newer
		m[k] = v
	}
	l.seen = m
	l.seenLoaded = true
	l.seenRev.Add(1)
	return true
}

// LoadEngagement reads the engagement table once, merging in-memory updates recorded before the load.
func (l *SessionList) LoadEngagement(ctx context.Context, h ActivityHost) bool {
	l.mu.Lock()
	loaded := l.engagementLoaded
	l.mu.Unlock()
	if loaded {
		return false
	}
	st, ok := h.Receipts().(EngagementStore)
	if !ok {
		return false
	}
	m, err := st.SessionEngagements(ctx)
	if err != nil {
		if h.MissingTable(err) {
			l.mu.Lock()
			l.engagementLoaded = true
			l.mu.Unlock()
		} else {
			h.Logf("load session engagements: %v", err)
		}
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.engagementLoaded {
		return false
	}
	for k, mem := range l.engagement {
		dbRec := m[k]
		if mem.SeenAt.After(dbRec.SeenAt) {
			dbRec.SeenAt = mem.SeenAt
		}
		if mem.LastOpenedAt.After(dbRec.LastOpenedAt) {
			dbRec.LastOpenedAt = mem.LastOpenedAt
			dbRec.OpenEMA = mem.OpenEMA
		}
		if mem.LastUserMsgAt.After(dbRec.LastUserMsgAt) {
			dbRec.LastUserMsgAt = mem.LastUserMsgAt
		}
		m[k] = dbRec
	}
	l.engagement = m
	l.engagementLoaded = true
	l.seenRev.Add(1)
	return true
}

// MarkRead records a receipt at the later of now and the supplied time; an older stored value wins and nothing is
// written then. The store write happens outside the list lock.
func (l *SessionList) MarkRead(ctx context.Context, h ActivityHost, machine, session string, at time.Time) time.Time {
	if machine == "" || session == "" {
		return time.Time{}
	}
	l.mu.Lock()
	if l.seen == nil {
		l.seen = map[[2]string]time.Time{}
	}
	key := [2]string{machine, session}
	now, updated := archiveread.ReceiptTime(time.Now(), at, l.seen[key])
	if updated {
		l.seen[key] = now
		l.seenRev.Add(1)
	}
	l.mu.Unlock()
	if updated {
		if st := h.Receipts(); st != nil {
			if err := st.MarkSeen(context.WithoutCancel(ctx), machine, session, now); err != nil && !h.MissingTable(err) {
				h.Logf("mark seen: %v", err)
			}
		}
	}
	return now
}

// MarkArchiveRead marks every receipt id an archived row resolves to, in order, without holding the lock across them.
func (l *SessionList) MarkArchiveRead(ctx context.Context, h ActivityHost, row proto.Session) {
	for _, id := range archiveread.ReceiptIDs(row, archiveread.SessionIDOf(row)) {
		l.MarkRead(ctx, h, row.MachineID, id, row.UpdatedAt)
	}
}

// Opened records a user open event, decaying the EMA and moving the open time forward; it writes the store outside
// the lock even when the time did not advance.
func (l *SessionList) Opened(ctx context.Context, h ActivityHost, machine, session string, now time.Time) {
	if machine == "" || session == "" {
		return
	}
	key := [2]string{machine, session}
	l.mu.Lock()
	if l.engagement == nil {
		l.engagement = map[[2]string]db.SessionEngagement{}
	}
	rec := l.engagement[key]
	rec.OpenEMA = nextOpenEMA(rec.OpenEMA, rec.LastOpenedAt, now)
	if now.After(rec.LastOpenedAt) {
		rec.LastOpenedAt = now
	}
	l.engagement[key] = rec
	l.seenRev.Add(1)
	openEMA := rec.OpenEMA
	l.mu.Unlock()
	if st, ok := h.Receipts().(EngagementStore); ok {
		if err := st.RecordSessionOpened(context.WithoutCancel(ctx), machine, session, now, openEMA); err != nil && !h.MissingTable(err) {
			h.Logf("record session opened: %v", err)
		}
	}
}

// UserMessage moves last-open and last-user-message times forward and persists the row; it does not touch receipts
// or the open EMA.
func (l *SessionList) UserMessage(ctx context.Context, h ActivityHost, machine, session string, now time.Time) {
	if machine == "" || session == "" {
		return
	}
	key := [2]string{machine, session}
	l.mu.Lock()
	if l.engagement == nil {
		l.engagement = map[[2]string]db.SessionEngagement{}
	}
	rec := l.engagement[key]
	if now.After(rec.LastOpenedAt) {
		rec.LastOpenedAt = now
	}
	if now.After(rec.LastUserMsgAt) {
		rec.LastUserMsgAt = now
	}
	l.engagement[key] = rec
	l.seenRev.Add(1)
	l.mu.Unlock()
	if st, ok := h.Receipts().(EngagementStore); ok {
		if err := st.RecordSessionUserMessage(context.WithoutCancel(ctx), machine, session, now); err != nil && !h.MissingTable(err) {
			h.Logf("record session user message: %v", err)
		}
	}
}

// SeenAt returns the receipt time for a session.
func (l *SessionList) SeenAt(machine, session string) time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.seen[[2]string{machine, session}]
}

// SeenReady reports whether the receipt table loaded at least once.
func (l *SessionList) SeenReady() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.seenLoaded
}

// LastUserMessage returns the last user message time and whether engagement loaded.
func (l *SessionList) LastUserMessage(machine, session string) (at time.Time, loaded bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.engagement[[2]string{machine, session}].LastUserMsgAt, l.engagementLoaded
}

// LatestUserMessage returns the latest last-user-message time over the given keys.
func (l *SessionList) LatestUserMessage(keys [][2]string) time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return MaxUserMsgAt(l.engagement, keys)
}

// SeenForIDs returns receipts whose session id is in ids, across machines.
func (l *SessionList) SeenForIDs(ids []string) map[[2]string]time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return FilterSeenByID(l.seen, ids)
}

// ActivityRevision is the monotonic revision bumped by seen/engagement loads and updates.
func (l *SessionList) ActivityRevision() uint64 {
	return l.seenRev.Load()
}

// HighlightActivity returns the combined engagement and seen map for the highlights endpoint; loads are attempted
// first, and a failed load still reflects known in-memory values.
func (l *SessionList) HighlightActivity(ctx context.Context, h ActivityHost) map[[2]string]db.SessionEngagement {
	l.LoadSeen(ctx, h)
	l.LoadEngagement(ctx, h)
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make(map[[2]string]db.SessionEngagement, max(len(l.engagement), len(l.seen)))
	for k, rec := range l.engagement {
		out[k] = rec
	}
	for k, seenAt := range l.seen {
		rec := out[k]
		if seenAt.After(rec.SeenAt) {
			rec.SeenAt = seenAt
		}
		out[k] = rec
	}
	return out
}

// ObserveClients replaces the clients set and returns the previous viewing slice and online flag. The input viewing
// slice is copied so the old and new values never share a writable backing array.
func (l *SessionList) ObserveClients(c assistantwire.Clients) (previousViewing []assistantwire.SessionRef, wasOnline bool) {
	viewing := append([]assistantwire.SessionRef(nil), c.Viewing...)
	l.mu.Lock()
	defer l.mu.Unlock()
	previousViewing = l.clients.Viewing
	wasOnline = l.clients.AppOnline
	l.clients = assistantwire.Clients{
		Viewing:         viewing,
		Elicitation:     c.Elicitation,
		ElicitationPush: c.ElicitationPush,
		AppOnline:       c.AppOnline,
		DesktopActive:   c.DesktopActive,
	}
	return previousViewing, wasOnline
}

// Viewing reports whether a client currently views the session.
func (l *SessionList) Viewing(machine, session string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, ref := range l.clients.Viewing {
		if ref.MachineID == machine && ref.SessionID == session {
			return true
		}
	}
	return false
}

// DesktopActive reports whether a desktop client is active.
func (l *SessionList) DesktopActive() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.clients.DesktopActive
}

// ElicitationChannels returns the direct and push channels. The caller applies quiet/muted restrictions to push.
func (l *SessionList) ElicitationChannels() (direct, push bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.clients.Elicitation, l.clients.ElicitationPush
}
