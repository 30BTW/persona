package fullclient

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// Focus sync for the full views (docs/integrations/terminal.md "Focus synchronization"). herdr's focus (workspace, tab,
// pane) is one state shared by all its clients, and its events do not say which client moved it. This package
//
//   - reports every change to the hub (herdr.focus.changed) with where it came from: the focus Persona asked for itself
//     ("persona", the requesting view's client id), a full client of this node that had just been typed or clicked into
//     ("client", that client's id), or anything else ("other": the computer's own window, another tool);
//   - moves the focus when a view asks (herdr.client.focus), for the page's sidebar and palette.
//
// The attribution is a heuristic (a client with real input within focusWindow before the change), because herdr gives
// nothing better: herdr 0.9.5's focus events carry only the ids that became focused.

const (
	// focusSettle: a focus change sends three events in a burst; the snapshot is read once after they have arrived.
	focusSettle = 30 * time.Millisecond
	// focusWindow: input to a full client this recent is taken for the cause of a focus change.
	focusWindow = 1500 * time.Millisecond
	// focusSelfTTL: how long a focus Persona asked for is remembered, to tell its echo from a change made elsewhere.
	focusSelfTTL = 3 * time.Second
)

// focusBook is the bookkeeping of focus sync (Views.focus; the zero value is ready).
type focusBook struct {
	mu    sync.Mutex
	last  host.FocusState
	known bool                // last has been read once; the first read is the baseline, not a change
	self  map[string]selfMark // pane -> the focus Persona asked for there
	queue map[string]string   // client id -> the session or pane address it asked for last (latest wins)
	wake  chan struct{}
	run   sync.Once
}

type selfMark struct {
	client string
	until  time.Time
}

// inputNoise is what a full client's input carries that no person did: focus in / out of the page, and the answers
// xterm gives to herdr's questions (colours, scheme, kitty keyboard, device attributes, sizes). mouseReport is one SGR
// mouse report, whose motion with no button down (herdr turns on any-motion reporting) is noise too. Only the rest
// counts as the user acting.
var (
	inputNoise  = lazyre.New(`\x1b\[[IO]|\x1b\[\?[\d;]*(?:\$y|[nuc])|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b\[\d+(?:;\d+)*t`)
	mouseReport = lazyre.New(`\x1b\[<(\d+);\d+;\d+M`)
)

// inputIsActivity reports whether bytes typed into a full client are the user doing something (keys, a click, a drag,
// the wheel), not the mouse passing over it or the page answering herdr.
func inputIsActivity(b []byte) bool {
	b = inputNoise.ReplaceAll(b, nil)
	b = mouseReport.ReplaceAllFunc(b, func(m []byte) []byte {
		code, _ := strconv.Atoi(string(mouseReport.FindSubmatch(m)[1]))
		if code&32 != 0 && code&3 == 3 && code&64 == 0 { // motion, no button
			return nil
		}
		return m
	})
	return len(b) > 0
}

// markActive notes that the user acted in this client.
func (f *client) markActive(b []byte) {
	if !inputIsActivity(b) {
		return
	}
	f.mu.Lock()
	f.activeAt = time.Now()
	f.mu.Unlock()
}

// focusSource says where a focus change to pane came from (see above); client is the full client's id for "persona"
// (who asked) and "client" (who acted), else empty.
func (v *Views) focusSource(pane string, now time.Time) (source, clientID string) {
	v.focus.mu.Lock()
	m, ok := v.focus.self[pane]
	if ok {
		delete(v.focus.self, pane)
	}
	v.focus.mu.Unlock()
	if ok && now.Before(m.until) {
		return "persona", m.client
	}
	var best *client
	var bestAt time.Time
	for _, f := range v.all() {
		f.mu.Lock()
		at := f.activeAt
		f.mu.Unlock()
		if !at.IsZero() && now.Sub(at) <= focusWindow && at.After(bestAt) {
			best, bestAt = f, at
		}
	}
	if best != nil {
		return "client", best.id
	}
	return "other", ""
}

// WatchFocus keeps the focus stream of the host that has one open, reopening it with a backoff, and reports each
// change to the hub, until ctx ends. Only a host that is a host.Focuser has it (herdr).
func (m *Manager) WatchFocus(ctx context.Context) {
	f, ok := m.link.hosts.Get(host.Herdr).(host.Focuser)
	if !ok {
		return
	}
	backoff := time.Second
	for ctx.Err() == nil {
		started := time.Now()
		m.focusStream(ctx, f)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > time.Minute {
			backoff = time.Second
		}
		select {
		case <-ctx.Done():
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

// focusStream is one subscription: a change (or the stream starting, to cover the gap before it) is read once the
// burst of events is over.
func (m *Manager) focusStream(ctx context.Context, f host.Focuser) {
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	kick := make(chan struct{}, 1)
	go func() {
		for {
			select {
			case <-sctx.Done():
				return
			case <-kick:
			}
			select {
			case <-sctx.Done():
				return
			case <-time.After(focusSettle):
			}
			select { // what came meanwhile is in the same read
			case <-kick:
			default:
			}
			m.reportFocus(sctx, f)
		}
	}()
	_ = f.WatchFocus(sctx, func() {
		select {
		case kick <- struct{}{}:
		default:
		}
	})
}

// focusChange is herdr.focus.changed's payload. ClientID and SessionID are left out where there is none.
type focusChange struct {
	ClientID    string `json:"client_id,omitempty"`
	PaneID      string `json:"pane_id"`
	SessionID   string `json:"session_id,omitempty"`
	Source      string `json:"source"`
	TabID       string `json:"tab_id"`
	WorkspaceID string `json:"workspace_id"`
}

// reportFocus reads the focus and tells the hub when it is not the one last reported. The first read only sets the
// baseline: nothing changed yet.
func (m *Manager) reportFocus(ctx context.Context, f host.Focuser) {
	st, err := f.Focused(ctx)
	if err != nil || st.Pane == "" {
		return
	}
	b := &m.views.focus
	b.mu.Lock()
	same := b.known && b.last == st
	first := !b.known
	b.last, b.known = st, true
	b.mu.Unlock()
	if same || first || m.link.peer == nil {
		return
	}
	source, id := m.views.focusSource(st.Pane, time.Now())
	m.link.notify("herdr.focus.changed", focusChange{ClientID: id, PaneID: st.Pane, SessionID: m.site.SessionOfPane(st.Pane),
		Source: source, TabID: st.Slot, WorkspaceID: st.Space})
}

// requestFocus queues a view's wish to show a session or pane (the hub's herdr.client.focus). Requests of one view
// replace each other: when the user clicks through the sidebar quickly only the last one is worth focusing.
func (m *Manager) requestFocus(params json.RawMessage) {
	var p struct {
		ClientID  string `json:"client_id"`
		SessionID string `json:"session_id"`
	}
	if json.Unmarshal(params, &p) != nil || p.SessionID == "" || len(p.SessionID) > 256 || m.views.of(p.ClientID) == nil {
		return
	}
	q := &m.views.focus
	q.mu.Lock()
	if q.queue == nil {
		q.queue, q.wake = map[string]string{}, make(chan struct{}, 1)
	}
	q.queue[p.ClientID] = p.SessionID
	q.mu.Unlock()
	q.run.Do(func() { go m.focusWorker() })
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// focusWorker moves the focus for the queued requests, one at a time and in the order they came.
func (m *Manager) focusWorker() {
	q := &m.views.focus
	for range q.wake {
		q.mu.Lock()
		todo := q.queue
		q.queue = map[string]string{}
		q.mu.Unlock()
		for id, address := range todo {
			if m.views.of(id) != nil { // a view that ended meanwhile asks for nothing
				m.focusSession(id, address)
			}
		}
	}
}

// focusSession focuses the pane of a session (or "pane:" address) for a view. The focus is remembered as Persona's own
// until its echo has come back, so the hub tells the page that this is not a change to follow.
func (m *Manager) focusSession(clientID, id string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pane, err := m.site.Pane(ctx, id)
	if err != nil || strings.TrimSpace(pane) == "" {
		return
	}
	h, ref := m.link.hosts.Pane(pane)
	f, ok := h.(host.Focuser)
	if !ok {
		return
	}
	session, _ := herdr.SplitID(ref.ID)
	// A view's client shows one herdr server (its session's): a pane of another cannot be shown there, and what the
	// user types would go to a pane they do not see. The view ends; opening it again attaches to the pane's.
	if fc := m.views.of(clientID); fc != nil && ref.Kind == host.Herdr && session != fc.session {
		go fc.stop("this pane is in another herdr session: open the full view again to show it", true)
		return
	}
	// Focus comes back from the own herdr server only (host.Focuser's WatchFocus): a pane of a named session (#2196)
	// gets no echo to mark.
	if session != "" && ref.Kind == host.Herdr {
		_ = f.FocusPane(ctx, ref)
		return
	}
	b := &m.views.focus
	b.mu.Lock()
	if b.self == nil {
		b.self = map[string]selfMark{}
	}
	b.self[ref.ID] = selfMark{client: clientID, until: time.Now().Add(focusSelfTTL)}
	b.mu.Unlock()
	if err := f.FocusPane(ctx, ref); err != nil {
		b.mu.Lock()
		delete(b.self, ref.ID)
		b.mu.Unlock()
	}
}
