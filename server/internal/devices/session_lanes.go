package devices

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// errLaneNotDispatched marks a context cancellation or deadline that fired while waiting to acquire a per-session
// write lane, before any RPC left the manager. Held-message delivery treats it as heldNotSent (never heldUnclear).
var errLaneNotDispatched = errors.New("lane wait ended before dispatch")

type laneWaitError struct{ err error }

func (e laneWaitError) Error() string        { return e.err.Error() }
func (e laneWaitError) Unwrap() error        { return e.err }
func (e laneWaitError) Is(target error) bool { return target == errLaneNotDispatched }

// sessionLane classifies a session-scoped write into one of the three manager-side ordering lanes (#12604):
//   - message: FIFO, one in flight per session, op-id deduplication while active, waits behind non-steerable external turns;
//   - control: bypasses the message lane so interrupts/answers/modes apply immediately while still verifying target freshness;
//   - lifecycle: waits for active message and control operations to finish and runs exclusively for that session.
type sessionLane struct{ v uint8 }

var (
	sessionLaneNone      = sessionLane{0}
	sessionLaneMessage   = sessionLane{1}
	sessionLaneControl   = sessionLane{2}
	sessionLaneLifecycle = sessionLane{3}
)

const maxSettledInteractions = 64

type laneWaiter struct {
	lane  sessionLane
	opID  string
	ready chan struct{}
}

type sessionLaneEntry struct {
	msgActive       bool
	msgOpID         string
	ctrlActive      int
	lifeActive      bool
	msgQueue        []*laneWaiter
	ctrlQueue       []*laneWaiter
	lifeQueue       []*laneWaiter
	activeOpIDs     map[string]struct{}
	externalWorking bool
	steerable       bool
	inflightIx      map[string]struct{}
	settledIx       map[string]struct{}
	settledOrder    []string
}

func (e *sessionLaneEntry) idle() bool {
	return !e.msgActive && e.ctrlActive == 0 && !e.lifeActive &&
		len(e.msgQueue) == 0 && len(e.ctrlQueue) == 0 && len(e.lifeQueue) == 0
}

func (e *sessionLaneEntry) hasRetainedState() bool {
	return e.externalWorking || len(e.settledIx) > 0 || len(e.inflightIx) > 0
}

func (e *sessionLaneEntry) reset() {
	e.msgActive = false
	e.msgOpID = ""
	e.ctrlActive = 0
	e.lifeActive = false
	e.msgQueue = e.msgQueue[:0]
	e.ctrlQueue = e.ctrlQueue[:0]
	e.lifeQueue = e.lifeQueue[:0]
	clear(e.activeOpIDs)
	e.externalWorking = false
	e.steerable = false
	clear(e.inflightIx)
	clear(e.settledIx)
	e.settledOrder = e.settledOrder[:0]
}

var sessionLanePool = sync.Pool{
	New: func() any { return &sessionLaneEntry{} },
}

// sessionLanes orders per-session writes on one Machine across message, control and lifecycle lanes (#12604).
// Its mutex is strictly a leaf lock (never acquires Machine.mu or performs IO).
type sessionLanes struct {
	mu       sync.Mutex
	sessions map[string]*sessionLaneEntry
}

func laneForMethod(method string) sessionLane {
	switch method {
	case "session.send", proto.MethodSessionSendUnseen, "session.send_once", "session.a2a.send", "session.send.a2a_idle",
		"session.queue.edit", "session.queue.send_now":
		return sessionLaneMessage
	case "session.interrupt", "codex.answer", "session.modes", "session.speed", "session.ultracode",
		"session.rewind", "session.keys", "session.rename":
		return sessionLaneControl
	case "session.close", nodeproto.MethodSessionClear, "session.archive", "session.unarchive", "session.retire", "session.retire_guarded",
		"session.stop", nodeproto.StopIfIdle, "session.attach", "session.a2a.wake":
		return sessionLaneLifecycle
	default:
		if devicewire.IsSessionStart(method) {
			return sessionLaneLifecycle // only when resume_session_id is non-empty (checked in parseLaneTarget)
		}
		return sessionLaneNone
	}
}

type laneTarget struct {
	lane           sessionLane
	sessionID      string
	opID           string
	expectedTurnID string
	interactionID  string
}

// scanJSONString returns the index immediately after the closing quote of a JSON string starting at raw[start]=='"',
// whether any escape sequence was seen, and whether the string is well-formed.
func scanJSONString(raw []byte, start int) (end int, escaped bool, ok bool) {
	if start >= len(raw) || raw[start] != '"' {
		return start, false, false
	}
	for i := start + 1; i < len(raw); i++ {
		switch raw[i] {
		case '\\':
			escaped = true
			i++ // skip escaped byte
			if i >= len(raw) {
				return i, escaped, false
			}
		case '"':
			return i + 1, escaped, true
		}
	}
	return len(raw), escaped, false
}

// skipJSONValue advances past one complete JSON value starting at raw[i].
func skipJSONValue(raw []byte, i int) (int, bool) {
	n := len(raw)
	for i < n && isJSONSpace(raw[i]) {
		i++
	}
	if i >= n {
		return i, false
	}
	switch raw[i] {
	case '"':
		end, _, ok := scanJSONString(raw, i)
		return end, ok
	case '{', '[':
		depth := 0
		for i < n {
			switch raw[i] {
			case '"':
				end, _, ok := scanJSONString(raw, i)
				if !ok {
					return end, false
				}
				i = end
				continue
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					return i + 1, true
				}
			}
			i++
		}
		return n, false
	default:
		for i < n && raw[i] != ',' && raw[i] != '}' && raw[i] != ']' && !isJSONSpace(raw[i]) {
			i++
		}
		return i, true
	}
}

func isJSONSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

// matchKeyASCII compares JSON object key bytes against an all-lowercase ASCII field name, reporting whether it matched
// case-insensitively and whether it was an exact lowercase match (matching encoding/json's exact-over-fold precedence).
func matchKeyASCII(b []byte, lower string) (matched bool, exact bool) {
	if len(b) != len(lower) {
		return false, false
	}
	exact = true
	for i := range b {
		c := b[i]
		if c == lower[i] {
			continue
		}
		if c >= 'A' && c <= 'Z' && c+('a'-'A') == lower[i] {
			exact = false
			continue
		}
		return false, false
	}
	return true, exact
}

func parseLaneTargetFallback(method string, lane sessionLane, params json.RawMessage) laneTarget {
	var p struct {
		SessionID       string `json:"session_id"`
		ResumeSessionID string `json:"resume_session_id"`
		ClientMsgID     string `json:"client_msg_id"`
		OpID            string `json:"op_id"`
		ExpectedTurnID  string `json:"expected_turn_id"`
		ID              string `json:"id"`
	}
	if json.Unmarshal(params, &p) != nil {
		return laneTarget{}
	}
	sid := p.SessionID
	if devicewire.IsSessionStart(method) {
		sid = p.ResumeSessionID
	}
	if sid == "" {
		return laneTarget{}
	}
	t := laneTarget{
		lane:           lane,
		sessionID:      sid,
		expectedTurnID: p.ExpectedTurnID,
	}
	if lane == sessionLaneMessage {
		if p.ClientMsgID != "" {
			t.opID = p.ClientMsgID
		} else {
			t.opID = p.OpID
		}
	}
	if method == "codex.answer" {
		t.interactionID = p.ID
	}
	return t
}

// parseLaneTarget inspects only top-level JSON object keys in one zero-allocation pass matching encoding/json's
// case-insensitive key rules (with exact-case precedence) and falling back to json.Unmarshal when any top-level key
// uses JSON escapes, so nested objects, message text, or alternate key spellings cannot bypass lane classification.
func parseLaneTarget(method string, params json.RawMessage) laneTarget {
	lane := laneForMethod(method)
	if lane == sessionLaneNone || len(params) == 0 {
		return laneTarget{}
	}
	isStart := devicewire.IsSessionStart(method)
	needAnswerID := method == "codex.answer"

	var sid, clientMsgID, opID, expectedTurnID, interactionID string
	var sidExact, clientMsgExact, opExact, turnExact, ixExact bool
	i, n := 0, len(params)
	for i < n && isJSONSpace(params[i]) {
		i++
	}
	if i >= n || params[i] != '{' {
		return laneTarget{}
	}
	i++
	for i < n {
		for i < n && (isJSONSpace(params[i]) || params[i] == ',') {
			i++
		}
		if i >= n || params[i] == '}' {
			break
		}
		if params[i] != '"' {
			return laneTarget{}
		}
		keyEnd, keyEscaped, ok := scanJSONString(params, i)
		if !ok {
			return laneTarget{}
		}
		if keyEscaped {
			return parseLaneTargetFallback(method, lane, params)
		}
		keyBytes := params[i+1 : keyEnd-1]
		i = keyEnd
		for i < n && isJSONSpace(params[i]) {
			i++
		}
		if i >= n || params[i] != ':' {
			return laneTarget{}
		}
		i++
		for i < n && isJSONSpace(params[i]) {
			i++
		}
		if i >= n {
			return laneTarget{}
		}
		var dst *string
		var exactFlag *bool
		var isExact bool
		if isStart {
			if m, ex := matchKeyASCII(keyBytes, "resume_session_id"); m {
				dst, exactFlag, isExact = &sid, &sidExact, ex
			}
		} else {
			if m, ex := matchKeyASCII(keyBytes, "session_id"); m {
				dst, exactFlag, isExact = &sid, &sidExact, ex
			}
		}
		if dst == nil {
			switch {
			case lane == sessionLaneMessage:
				if m, ex := matchKeyASCII(keyBytes, "client_msg_id"); m {
					dst, exactFlag, isExact = &clientMsgID, &clientMsgExact, ex
				} else if m, ex := matchKeyASCII(keyBytes, "op_id"); m {
					dst, exactFlag, isExact = &opID, &opExact, ex
				}
			case lane == sessionLaneControl:
				if m, ex := matchKeyASCII(keyBytes, "expected_turn_id"); m {
					dst, exactFlag, isExact = &expectedTurnID, &turnExact, ex
				} else if needAnswerID {
					if m, ex := matchKeyASCII(keyBytes, "id"); m {
						dst, exactFlag, isExact = &interactionID, &ixExact, ex
					}
				}
			}
		}
		if dst != nil && params[i] == '"' {
			valEnd, valEscaped, ok := scanJSONString(params, i)
			if !ok {
				return laneTarget{}
			}
			if isExact || !*exactFlag {
				if !valEscaped {
					*dst = string(params[i+1 : valEnd-1])
				} else {
					var unescaped string
					if json.Unmarshal(params[i:valEnd], &unescaped) == nil {
						*dst = unescaped
					}
				}
				if isExact {
					*exactFlag = true
				}
			}
			i = valEnd
			continue
		}
		next, ok := skipJSONValue(params, i)
		if !ok {
			return laneTarget{}
		}
		i = next
	}

	if sid == "" {
		return laneTarget{}
	}
	t := laneTarget{
		lane:           lane,
		sessionID:      sid,
		expectedTurnID: expectedTurnID,
		interactionID:  interactionID,
	}
	if lane == sessionLaneMessage {
		if clientMsgID != "" {
			t.opID = clientMsgID
		} else {
			t.opID = opID
		}
	}
	return t
}

func (l *sessionLanes) entryLocked(sid string) *sessionLaneEntry {
	if l.sessions == nil {
		l.sessions = map[string]*sessionLaneEntry{}
	}
	e := l.sessions[sid]
	if e == nil {
		e = sessionLanePool.Get().(*sessionLaneEntry)
		l.sessions[sid] = e
	}
	return e
}

func (l *sessionLanes) maybeReclaimLocked(sid string, e *sessionLaneEntry) {
	if e.idle() && !e.hasRetainedState() {
		delete(l.sessions, sid)
		e.reset()
		sessionLanePool.Put(e)
	}
}

func (l *sessionLanes) hasActiveOpLocked(e *sessionLaneEntry, opID string) bool {
	if opID == "" {
		return false
	}
	if e.msgActive && e.msgOpID == opID {
		return true
	}
	_, ok := e.activeOpIDs[opID]
	return ok
}

func (l *sessionLanes) addActiveOpLocked(e *sessionLaneEntry, opID string) {
	if opID == "" {
		return
	}
	if e.activeOpIDs == nil {
		e.activeOpIDs = map[string]struct{}{}
	}
	e.activeOpIDs[opID] = struct{}{}
}

func (l *sessionLanes) removeActiveOpLocked(e *sessionLaneEntry, opID string) {
	if opID == "" {
		return
	}
	delete(e.activeOpIDs, opID)
}

func (l *sessionLanes) dispatchLocked(e *sessionLaneEntry) {
	if e.lifeActive {
		return
	}
	if len(e.lifeQueue) > 0 {
		if !e.msgActive && e.ctrlActive == 0 {
			w := e.lifeQueue[0]
			e.lifeQueue = e.lifeQueue[1:]
			e.lifeActive = true
			close(w.ready)
		}
		return
	}
	if len(e.ctrlQueue) > 0 {
		for _, w := range e.ctrlQueue {
			e.ctrlActive++
			close(w.ready)
		}
		e.ctrlQueue = e.ctrlQueue[:0]
	}
	if !e.msgActive && len(e.msgQueue) > 0 && !(e.externalWorking && !e.steerable) {
		w := e.msgQueue[0]
		e.msgQueue = e.msgQueue[1:]
		e.msgActive = true
		e.msgOpID = w.opID
		close(w.ready)
	}
}

func (l *sessionLanes) claimInteractionLocked(e *sessionLaneEntry, interactionID string) error {
	if interactionID == "" {
		return nil
	}
	if _, settled := e.settledIx[interactionID]; settled {
		return &rpc.Error{
			Code:    proto.CodeStaleInteraction,
			Message: "interaction has already been answered",
			Data:    json.RawMessage(`{"delivered":"none"}`),
		}
	}
	if _, inflight := e.inflightIx[interactionID]; inflight {
		return &rpc.Error{
			Code:    proto.CodeStaleInteraction,
			Message: "interaction answer is already in flight",
			Data:    json.RawMessage(`{"delivered":"none"}`),
		}
	}
	if e.inflightIx == nil {
		e.inflightIx = map[string]struct{}{}
	}
	e.inflightIx[interactionID] = struct{}{}
	return nil
}

func (l *sessionLanes) acquire(ctx context.Context, t laneTarget) error {
	if t.lane == sessionLaneNone || t.sessionID == "" {
		return nil
	}

	l.mu.Lock()
	e := l.entryLocked(t.sessionID)
	switch t.lane {
	case sessionLaneMessage:
		if l.hasActiveOpLocked(e, t.opID) {
			l.maybeReclaimLocked(t.sessionID, e)
			l.mu.Unlock()
			return &rpc.Error{
				Code:    proto.CodeDuplicateOp,
				Message: "a message with this op_id is already in flight for this session",
				Data:    json.RawMessage(`{"delivered":"none"}`),
			}
		}
		if !e.msgActive && !e.lifeActive && len(e.lifeQueue) == 0 && len(e.msgQueue) == 0 && !(e.externalWorking && !e.steerable) {
			e.msgActive = true
			e.msgOpID = t.opID
			l.mu.Unlock()
			return nil
		}
		l.addActiveOpLocked(e, t.opID)
		w := &laneWaiter{lane: sessionLaneMessage, opID: t.opID, ready: make(chan struct{})}
		e.msgQueue = append(e.msgQueue, w)
		l.mu.Unlock()
		return l.waitGrant(ctx, t, w)

	case sessionLaneControl:
		if !e.lifeActive && len(e.lifeQueue) == 0 {
			if err := l.claimInteractionLocked(e, t.interactionID); err != nil {
				l.maybeReclaimLocked(t.sessionID, e)
				l.mu.Unlock()
				return err
			}
			e.ctrlActive++
			l.mu.Unlock()
			return nil
		}
		w := &laneWaiter{lane: sessionLaneControl, ready: make(chan struct{})}
		e.ctrlQueue = append(e.ctrlQueue, w)
		l.mu.Unlock()
		if err := l.waitGrant(ctx, t, w); err != nil {
			return err
		}
		if t.interactionID != "" {
			l.mu.Lock()
			if cur := l.sessions[t.sessionID]; cur != nil {
				if err := l.claimInteractionLocked(cur, t.interactionID); err != nil {
					if cur.ctrlActive > 0 {
						cur.ctrlActive--
					}
					l.dispatchLocked(cur)
					l.maybeReclaimLocked(t.sessionID, cur)
					l.mu.Unlock()
					return err
				}
			}
			l.mu.Unlock()
		}
		return nil

	case sessionLaneLifecycle:
		if !e.msgActive && e.ctrlActive == 0 && !e.lifeActive && len(e.lifeQueue) == 0 {
			e.lifeActive = true
			l.mu.Unlock()
			return nil
		}
		w := &laneWaiter{lane: sessionLaneLifecycle, ready: make(chan struct{})}
		e.lifeQueue = append(e.lifeQueue, w)
		l.mu.Unlock()
		return l.waitGrant(ctx, t, w)
	}

	l.mu.Unlock()
	return nil
}

func (l *sessionLanes) waitGrant(ctx context.Context, t laneTarget, w *laneWaiter) error {
	select {
	case <-w.ready:
		return nil
	case <-ctx.Done():
		l.mu.Lock()
		// Check whether our slot was already granted right before acquiring l.mu.
		select {
		case <-w.ready:
			l.mu.Unlock()
			if t.lane == sessionLaneControl {
				// Queued control waiters claim inflightIx only after waitGrant succeeds; release ctrlActive only.
				t.interactionID = ""
			}
			l.release(t, false)
			return laneWaitError{err: ctx.Err()}
		default:
		}
		if e := l.sessions[t.sessionID]; e != nil {
			switch w.lane {
			case sessionLaneMessage:
				e.msgQueue = removeWaiter(e.msgQueue, w)
				l.removeActiveOpLocked(e, w.opID)
			case sessionLaneControl:
				e.ctrlQueue = removeWaiter(e.ctrlQueue, w)
			case sessionLaneLifecycle:
				e.lifeQueue = removeWaiter(e.lifeQueue, w)
			}
			l.dispatchLocked(e)
			l.maybeReclaimLocked(t.sessionID, e)
		}
		l.mu.Unlock()
		return laneWaitError{err: ctx.Err()}
	}
}

func removeWaiter(q []*laneWaiter, target *laneWaiter) []*laneWaiter {
	idx := slices.Index(q, target)
	if idx < 0 {
		return q
	}
	return slices.Delete(q, idx, idx+1)
}

func (l *sessionLanes) release(t laneTarget, settled bool) {
	l.mu.Lock()
	e := l.sessions[t.sessionID]
	if e != nil {
		switch t.lane {
		case sessionLaneMessage:
			e.msgActive = false
			if e.msgOpID == t.opID {
				e.msgOpID = ""
			}
			l.removeActiveOpLocked(e, t.opID)
		case sessionLaneControl:
			if e.ctrlActive > 0 {
				e.ctrlActive--
			}
			if t.interactionID != "" {
				delete(e.inflightIx, t.interactionID)
				if settled {
					if e.settledIx == nil {
						e.settledIx = map[string]struct{}{}
					}
					if _, exists := e.settledIx[t.interactionID]; !exists {
						if len(e.settledOrder) >= maxSettledInteractions {
							oldest := e.settledOrder[0]
							delete(e.settledIx, oldest)
							e.settledOrder = e.settledOrder[1:]
						}
						e.settledIx[t.interactionID] = struct{}{}
						e.settledOrder = append(e.settledOrder, t.interactionID)
					}
				}
			}
		case sessionLaneLifecycle:
			e.lifeActive = false
		}
		l.dispatchLocked(e)
		l.maybeReclaimLocked(t.sessionID, e)
	}
	l.mu.Unlock()
}

func sessionSupportsSteering(s *proto.Session) bool {
	// Steering only applies to an active working turn; a blocked turn waits for its approval/answer first.
	if s.Status != proto.StatusWorking {
		return false
	}
	if s.SourceKind == "codex_app_server" {
		return true
	}
	if lease := s.RouteLease(); lease != nil && lease.Holder.Kind == proto.SessionRouteAppServer {
		return true
	}
	return false
}

// observeSessions updates tracked external-turn metadata from a node session list, wakes any message waiters whose
// external turn just ended, and reclaims settled-interaction state for sessions that have left the node's list.
// Touches zero entries for ordinary single-route rows with no active lane.
func (l *sessionLanes) observeSessions(list []proto.Session) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.sessions) == 0 {
		hasExternal := false
		for i := range list {
			if list[i].ExternalTurn() {
				hasExternal = true
				break
			}
		}
		if !hasExternal {
			return
		}
	}
	seen := map[string]bool{}
	for i := range list {
		s := &list[i]
		sid := s.SessionID
		ext := s.ExternalTurn() && (s.Status == proto.StatusWorking || s.Status == proto.StatusBlocked)
		e := l.sessions[sid]
		if e == nil && !ext {
			continue
		}
		seen[sid] = true
		if e == nil {
			e = l.entryLocked(sid)
		}
		e.externalWorking = ext
		e.steerable = sessionSupportsSteering(s)
		l.dispatchLocked(e)
		l.maybeReclaimLocked(sid, e)
	}
	for sid, e := range l.sessions {
		if !seen[sid] {
			if e.externalWorking {
				e.externalWorking = false
				l.dispatchLocked(e)
			}
			clear(e.settledIx)
			e.settledOrder = e.settledOrder[:0]
			l.maybeReclaimLocked(sid, e)
		}
	}
}

// clearExternal releases any message-lane waiters waiting on an external turn and drops retained settled-interaction
// state when a machine's connection truly ends.
func (l *sessionLanes) clearExternal() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for sid, e := range l.sessions {
		if e.externalWorking {
			e.externalWorking = false
			l.dispatchLocked(e)
		}
		clear(e.settledIx)
		e.settledOrder = e.settledOrder[:0]
		l.maybeReclaimLocked(sid, e)
	}
}

func (m *Machine) cachedSessionStatus(sessionID string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.sessions {
		if m.sessions[i].SessionID == sessionID {
			return m.sessions[i].Status
		}
	}
	return ""
}

// callWithSessionLane resolves any session alias to its canonical session ID, acquires the appropriate per-session
// lane (message, control or lifecycle), checks control target freshness against the machine's live session status, and
// runs callWithRouteFence inside the lane so single stale_route retries preserve ordering (#12604).
func (m *Machine) callWithSessionLane(
	ctx context.Context,
	method string,
	baseParams json.RawMessage,
	invoke func(params json.RawMessage) error,
) (json.RawMessage, routeWriteMeta, error) {
	target := parseLaneTarget(method, baseParams)
	if target.lane == sessionLaneNone {
		return m.callWithRouteFence(ctx, method, baseParams, invoke)
	}
	target.sessionID = m.canonicalSessionID(target.sessionID)
	if err := m.lanes.acquire(ctx, target); err != nil {
		return baseParams, routeWriteMeta{}, err
	}
	settled := false
	defer func() {
		m.lanes.release(target, settled)
	}()
	if target.lane == sessionLaneControl && target.expectedTurnID != "" {
		switch m.cachedSessionStatus(target.sessionID) {
		case proto.StatusDone, proto.StatusIdle, proto.StatusOffline:
			return baseParams, routeWriteMeta{}, &rpc.Error{
				Code:    proto.CodeTurnOverBackground,
				Message: "the turn named by expected_turn_id is no longer running",
				Data:    json.RawMessage(`{"delivered":"none"}`),
			}
		}
	}
	params, meta, err := m.callWithRouteFence(ctx, method, baseParams, invoke)
	if err == nil && target.lane == sessionLaneControl && target.interactionID != "" {
		settled = true
	}
	return params, meta, err
}
