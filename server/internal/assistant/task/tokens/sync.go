package tokens

import (
	"context"
	"maps"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Row is the token-relevant projection of one node session. Its fields are private; Rows is the only constructor
// and the read-only accessors expose what the root's expected-token calculation needs.
type Row struct {
	sessionID, status, paneID, spaceKind string
}

// SessionID returns the node session id.
func (r Row) SessionID() string { return r.sessionID }

// Status returns the session status.
func (r Row) Status() string { return r.status }

// PaneID returns the pane id.
func (r Row) PaneID() string { return r.paneID }

// SpaceKind returns the pane space kind.
func (r Row) SpaceKind() string { return r.spaceKind }

// Rows projects sessions into token rows; a nil input still yields a non-nil empty slice.
func Rows(list []proto.Session) []Row {
	out := make([]Row, 0, len(list))
	for i := range list { // by index: a range value copies every (large) session it passes
		out = append(out, Row{sessionID: list[i].SessionID, status: list[i].Status, paneID: list[i].PaneID,
			spaceKind: list[i].SpaceKind})
	}
	return out
}

type machine struct {
	mu           sync.Mutex
	sessions     []Row // nil: no list from the current connection
	dirty        bool
	sending      bool
	last         map[string]map[string]string
	told         bool      // last was acknowledged on this connection
	mayHaveMarks bool      // a nonempty write can apply even if its reply is lost
	connected    time.Time // when the node's current connection began
}

// Sync is the single owner of the token-sync tables and their machine locks.
type Sync struct {
	tokensMu sync.Mutex
	tokens   map[string]*machine
	linked   map[[2]string]string

	runCtx   func() context.Context
	list     func(context.Context, string, time.Time) ([]proto.Session, error)
	expected func(string, []Row) map[string]map[string]string
	send     func(context.Context, string, map[string]map[string]string) error
	logf     func(string, ...any)
	start    func(func())
}

// New binds the synchronization dependencies from the service assembly. start launches each reconcile loop; the
// assembly supplies the production goroutine, and test fixtures replace it with a WaitGroup-tracked launcher.
func New(
	run func() context.Context,
	list func(context.Context, string, time.Time) ([]proto.Session, error),
	expected func(string, []Row) map[string]map[string]string,
	send func(context.Context, string, map[string]map[string]string) error,
	logf func(string, ...any),
	start func(func()),
) Sync {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return Sync{
		tokens:   map[string]*machine{},
		linked:   map[[2]string]string{},
		runCtx:   run,
		list:     list,
		expected: expected,
		send:     send,
		logf:     logf,
		start:    start,
	}
}

func (s *Sync) machineOf(machineID string) *machine {
	s.tokensMu.Lock()
	defer s.tokensMu.Unlock()
	if s.tokens == nil {
		s.tokens = map[string]*machine{}
	}
	m := s.tokens[machineID]
	if m == nil {
		m = &machine{}
		s.tokens[machineID] = m
	}
	return m
}

func sameTokens(a, b map[string]map[string]string) bool {
	return maps.EqualFunc(a, b, maps.Equal[map[string]string])
}

func cloneRows(list []Row) []Row {
	if list == nil {
		return nil
	}
	out := make([]Row, len(list))
	copy(out, list)
	return out
}

// cloneTokens returns a two-level independent copy of the expected token map.
func cloneTokens(in map[string]map[string]string) map[string]map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]map[string]string, len(in))
	for k, inner := range in {
		copied := make(map[string]string, len(inner))
		for kk, vv := range inner {
			copied[kk] = vv
		}
		out[k] = copied
	}
	return out
}

// Reconcile updates one machine's desired list and runs at most one send loop for it. A new connection forgets its
// predecessor's list and acknowledgement; a nil list reuses the current one or reads it live.
func (s *Sync) Reconcile(machineID string, at time.Time, sessions []Row) {
	m := s.machineOf(machineID)
	m.mu.Lock()
	if !at.IsZero() {
		if at.Before(m.connected) {
			m.mu.Unlock()
			return
		}
		if !at.Equal(m.connected) {
			m.connected, m.sessions, m.told = at, nil, false
		}
	}
	if sessions != nil {
		m.sessions = cloneRows(sessions)
	}
	m.dirty = true
	if m.sending {
		m.mu.Unlock()
		return
	}
	m.sending = true
	m.mu.Unlock()

	s.start(func() {
		for {
			m.mu.Lock()
			if !m.dirty {
				m.sending = false
				m.mu.Unlock()
				return
			}
			m.dirty = false
			list, connected := m.sessions, m.connected
			m.mu.Unlock()
			if list == nil {
				ctx, cancel := context.WithTimeout(s.runCtx(), 10*time.Second)
				got, err := s.list(ctx, machineID, connected)
				cancel()
				if err != nil {
					s.logf("todos: list sessions on %s for token sync: %v", machineID, err)
					continue
				}
				list = Rows(got)
			}

			expected := s.expected(machineID, cloneRows(list))

			m.mu.Lock()
			if !connected.Equal(m.connected) {
				m.mu.Unlock()
				continue // a newer connection already queued its own snapshot
			}
			if m.sessions == nil && !connected.IsZero() {
				m.sessions = list
			}
			expected = cloneTokens(expected)
			same := m.told && sameTokens(m.last, expected)
			if same || (len(expected) == 0 && !m.mayHaveMarks) {
				m.mu.Unlock()
				continue
			}
			m.mayHaveMarks = m.mayHaveMarks || len(expected) > 0
			m.mu.Unlock()

			ctx, cancel := context.WithTimeout(s.runCtx(), 10*time.Second)
			err := s.send(ctx, machineID, cloneTokens(expected))
			cancel()
			if err != nil {
				s.logf("todos: sync tokens to %s failed: %v", machineID, err)
			}
			m.mu.Lock()
			if err == nil && connected.Equal(m.connected) {
				m.last, m.told, m.mayHaveMarks = expected, true, len(expected) > 0
			} else {
				m.told = false
			}
			m.mu.Unlock()
		}
	})
}

// LinksChanged compares the current active-session link map with the last synchronized one, replaces it with an
// independent copy and reconciles every machine whose links appeared, changed or disappeared.
func (s *Sync) LinksChanged(now map[[2]string]string) {
	next := maps.Clone(now)
	if next == nil {
		next = map[[2]string]string{}
	}
	s.tokensMu.Lock()
	machines := map[string]bool{}
	for key, v := range next {
		if s.linked[key] != v {
			machines[key[0]] = true
		}
	}
	for key := range s.linked {
		if _, ok := next[key]; !ok {
			machines[key[0]] = true
		}
	}
	s.linked = next
	s.tokensMu.Unlock()
	for id := range machines {
		s.Reconcile(id, time.Time{}, nil)
	}
}
