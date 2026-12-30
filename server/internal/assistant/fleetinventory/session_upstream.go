package fleetinventory

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/turnerr"
)

const (
	upstreamStallAfter = 2
	upstreamStreakKeep = 48 * time.Hour
	// quietSlack is how much later than the verdict's a row's time may be and still be the same turn, where the node
	// gives no Rev.
	quietSlack = 2 * time.Second
)

// upstreamStreak is the consecutive no-work upstream failure book for one session.
type upstreamStreak struct {
	rev        int64
	seen       time.Time
	text       string
	turnErr    string
	count      int
	sawWorking bool
	at         time.Time
}

func (u upstreamStreak) sameErrorText(c proto.Session) bool {
	if u.turnErr != "" {
		if cur := strings.TrimSpace(c.TurnError); cur != "" {
			return cur == u.turnErr
		}
	}
	return c.LastText == u.text
}

// holdsRow reports whether c is still stopped on the same failed turn u recorded.
func (u upstreamStreak) holdsRow(c proto.Session) bool {
	if u.rev != 0 && c.Rev != 0 && c.Rev == u.rev && !u.sawWorking {
		return true
	}
	if u.sawWorking {
		return false
	}
	if c.UpdatedAt.Before(u.seen) || c.UpdatedAt.After(u.seen.Add(quietSlack)) {
		return false
	}
	return u.sameErrorText(c)
}

// NoteUpstream updates the streak for a raw row. Working rows mark that a new turn ran; only done/idle rows carry a
// failure verdict, which is classified outside the lock.
func (l *SessionList) NoteUpstream(machine string, c proto.Session, now time.Time) {
	ref := [2]string{machine, c.SessionID}
	if c.Status == proto.StatusWorking {
		l.mu.Lock()
		if prev, had := l.upstream[ref]; had && !prev.sawWorking {
			prev.sawWorking = true
			prev.at = now
			l.upstream[ref] = prev
		}
		l.mu.Unlock()
		return
	}
	if c.Status != proto.StatusDone && c.Status != proto.StatusIdle {
		return
	}
	text, ok := turnerr.GatewayOrUpstreamTurnFailure(c)
	l.mu.Lock()
	defer l.mu.Unlock()
	if !ok {
		delete(l.upstream, ref)
		return
	}
	if l.upstream == nil {
		l.upstream = map[[2]string]upstreamStreak{}
	}
	for k, v := range l.upstream {
		if now.Sub(v.at) > upstreamStreakKeep {
			delete(l.upstream, k)
		}
	}
	prev, had := l.upstream[ref]
	if had && prev.holdsRow(c) {
		prev.rev = c.Rev
		prev.at = now
		l.upstream[ref] = prev
		return
	}
	if c.TurnErrorAfterWork && !modelretry.AccountExhausted(text) {
		delete(l.upstream, ref)
		return
	}
	n := 1
	if had {
		n = prev.count + 1
	}
	l.upstream[ref] = upstreamStreak{
		rev:     c.Rev,
		seen:    c.UpdatedAt,
		text:    c.LastText,
		turnErr: strings.TrimSpace(c.TurnError),
		count:   n,
		at:      now,
	}
}

// PruneUpstream drops the machine's removed sessions and expired streaks.
func (l *SessionList) PruneUpstream(machine string, list []proto.Session) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.upstream) == 0 {
		return
	}
	hasForMachine := false
	for k := range l.upstream {
		if k[0] == machine {
			hasForMachine = true
			break
		}
	}
	if !hasForMachine {
		return
	}
	listed := make(map[string]bool, len(list))
	for _, c := range list {
		listed[c.SessionID] = true
	}
	now := time.Now()
	for k, v := range l.upstream {
		if now.Sub(v.at) > upstreamStreakKeep || (k[0] == machine && !listed[k[1]]) {
			delete(l.upstream, k)
		}
	}
}

// UpstreamMarks is the machine's small snapshot of non-expired streaks.
type UpstreamMarks struct {
	byID map[string]upstreamStreak
}

// UpstreamMarks returns a copy of the machine's current marks and clears expired entries.
func (l *SessionList) UpstreamMarks(machine string) UpstreamMarks {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.upstream) == 0 {
		return UpstreamMarks{}
	}
	var out map[string]upstreamStreak
	now := time.Now()
	for k, v := range l.upstream {
		if now.Sub(v.at) > upstreamStreakKeep {
			delete(l.upstream, k)
			continue
		}
		if k[0] == machine {
			if out == nil {
				out = map[string]upstreamStreak{}
			}
			out[k[1]] = v
		}
	}
	return UpstreamMarks{byID: out}
}

// Apply marks a row upstream-unavailable when its streak reached the threshold and the row is still on that turn.
func (v UpstreamMarks) Apply(c *proto.Session) {
	if c.TurnError == "" || (c.State != proto.StateUnread && c.State != proto.StateIdle) {
		return
	}
	u, ok := v.byID[c.SessionID]
	if !ok || u.count < upstreamStallAfter || !u.holdsRow(*c) {
		return
	}
	if c.TurnErrorCode == "" || (c.TurnErrorCode == proto.TurnErrorModelRoute && modelretry.UpstreamServerError(c.TurnError)) {
		c.TurnErrorCode = proto.TurnErrorUpstreamUnavailable
	}
}

// UpstreamAttempts returns the streak count when it still applies, else the node-given or default count.
func (l *SessionList) UpstreamAttempts(machine string, c proto.Session) int {
	l.mu.Lock()
	u, ok := l.upstream[[2]string{machine, c.SessionID}]
	l.mu.Unlock()
	if ok && u.holdsRow(c) && u.count >= upstreamStallAfter {
		return u.count
	}
	if c.TurnErrorCode == proto.TurnErrorUpstreamUnavailable && !modelretry.AccountExhausted(c.TurnError) {
		return upstreamStallAfter
	}
	return 1
}
