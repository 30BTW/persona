package resident

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// ApprovalTiming is the process-long permission ledger's TTL policy. Tests may
// shorten the idle abandonment window through the package variables; the
// values are read per operation so an override takes effect for the ledger
// instance every Node generation shares.
var (
	// PermDoneTTL retains settled permission results and completion receipts
	// briefly so a racing renewal poll or early turn/tool completion observes
	// the final outcome instead of opening a duplicate card.
	PermDoneTTL = 2 * time.Minute
	// PermIdleTTL cancels an unanswered plugin permission card when no renewal
	// arrives (Claude aborted the hook without emitting PostToolUse or
	// turn.complete).
	PermIdleTTL = 90 * time.Second
)

// PermID scopes a plugin permission request to one live Claude process and
// session so two concurrent processes generating the same req_id in the same
// millisecond never collide. It is comparable and used as a map key.
type PermID struct {
	sessionID string
	pid       int
	reqID     string
}

// NewPermID builds the ledger key for one (session, Claude process, request).
func NewPermID(sessionID string, pid int, reqID string) PermID {
	return PermID{sessionID: sessionID, pid: pid, reqID: reqID}
}

// SessionID returns the key's session.
func (i PermID) SessionID() string { return i.sessionID }

// PID returns the key's Claude process id.
func (i PermID) PID() int { return i.pid }

// ReqID returns the plugin request id.
func (i PermID) ReqID() string { return i.reqID }

// PermRequest is the node-free projection of one POST /permission request the
// ledger needs to open or join a card. Its fields stay unexported: the
// application ratchet counts exported-field records, and the node adapter is
// the only constructor.
type PermRequest struct {
	sessionID string
	pid       int
	reqID     string
	toolUseID string
	toolName  string
	agentID   string
	permKey   string
}

// NewPermRequest builds a permission ledger request.
func NewPermRequest(sessionID string, pid int, reqID, toolUseID, toolName, agentID, permKey string) PermRequest {
	return PermRequest{
		sessionID: sessionID, pid: pid, reqID: reqID, toolUseID: toolUseID,
		toolName: toolName, agentID: agentID, permKey: permKey,
	}
}

// Perm is one pending or settled Claude plugin permission request. It owns the
// renewable long-poll signal, the idle abandonment timer and the cancellation
// handle of the ask arm.
//
// A Perm outlives every Node generation: a reconnect re-arms the same Perm
// under the new Connection while preserving its stable interaction identity.
// Its state machine is the extracted, generation-aware form of the former
// node-root ccPluginPerm.
type Perm struct {
	id        PermID
	reqID     string
	sessionID string
	pid       int
	toolUseID string
	toolName  string
	agentID   string
	permKey   string
	createdAt time.Time
	decided   *atomic.Bool

	mu        sync.Mutex
	waiters   int
	idleTimer *time.Timer
	cancel    context.CancelFunc

	// arm is the epoch of the running or last ask goroutine. Re-arming after a
	// node-gone retry increments it and installs a fresh ready signal.
	arm uint64
	// armLive reports that an ask goroutine is current for arm. A reconnect
	// poll must not start a second arm while one is still live.
	armLive bool
	// retry signals that the last arm ended because its Connection went away;
	// the entry is still unanswered and the next poll re-arms it.
	retry bool

	done     bool
	doneAt   time.Time
	action   string // "decide", "passthrough", or "retry"
	decision map[string]any
	ready    chan struct{}
	// readyClosed says the current ready channel was already closed by this
	// arm's finish/retry/cancel. ReopenForNextGeneration replaces the channel
	// and clears it, so a terminal cancel racing a retry can never close twice.
	readyClosed bool
}

func newPerm(req PermRequest, now time.Time) *Perm {
	return &Perm{
		id:        NewPermID(req.sessionID, req.pid, req.reqID),
		reqID:     req.reqID,
		sessionID: req.sessionID,
		pid:       req.pid,
		toolUseID: req.toolUseID,
		toolName:  req.toolName,
		agentID:   req.agentID,
		permKey:   req.permKey,
		createdAt: now,
		decided:   &atomic.Bool{},
		arm:       1,
		armLive:   true,
		ready:     make(chan struct{}),
	}
}

// ID returns the ledger key.
func (p *Perm) ID() PermID { return p.id }

// ReqID returns the plugin request id.
func (p *Perm) ReqID() string { return p.reqID }

// SessionID returns the Claude session id.
func (p *Perm) SessionID() string { return p.sessionID }

// PID returns the Claude process id.
func (p *Perm) PID() int { return p.pid }

// ToolUseID returns the tool-use identity, when known.
func (p *Perm) ToolUseID() string { return p.toolUseID }

// ToolName returns the tool being authorized.
func (p *Perm) ToolName() string { return p.toolName }

// AgentID returns the Claude agent id.
func (p *Perm) AgentID() string { return p.agentID }

// PermKey returns the canonical permission key used by terminal-hook dedupe.
func (p *Perm) PermKey() string { return p.permKey }

// CreatedAt returns when the request was first observed.
func (p *Perm) CreatedAt() time.Time { return p.createdAt }

// Decided returns the terminal-decision marker shared with the hook authorizer
// context. hooks.TerminalDecision is an alias for atomic.Bool, so the returned
// pointer is the same type the node adapter puts in the ask context.
func (p *Perm) Decided() *atomic.Bool { return p.decided }

// AttachCancel records the ask arm's cancellation. It returns false when the
// entry already reached a terminal outcome before its goroutine started.
func (p *Perm) AttachCancel(cancel context.CancelFunc) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.done {
		return false
	}
	p.cancel = cancel
	return true
}

// closeReadyLocked closes the current wait signal exactly once. Caller holds p.mu.
func (p *Perm) closeReadyLocked() {
	if !p.readyClosed {
		p.readyClosed = true
		close(p.ready)
	}
}

// Finish records a final outcome and wakes every long-poll waiting on this arm.
// It is idempotent for the same arm; a re-armed entry has a fresh ready channel.
func (p *Perm) Finish(action string, decision map[string]any) {
	p.mu.Lock()
	if p.done {
		p.mu.Unlock()
		return
	}
	p.done = true
	p.doneAt = time.Now()
	p.action = action
	p.decision = decision
	p.armLive = false
	if p.idleTimer != nil {
		p.idleTimer.Stop()
		p.idleTimer = nil
	}
	p.closeReadyLocked()
	p.mu.Unlock()
}

// FinishRetry ends the current arm after its Connection vanished without an
// answer. It wakes waiters with the retry action but leaves the entry open so
// the next generation's poll re-arms it under the same interaction identity.
func (p *Perm) FinishRetry() {
	p.mu.Lock()
	if p.done {
		p.mu.Unlock()
		return
	}
	p.armLive = false
	p.retry = true
	p.action = "retry"
	if p.idleTimer != nil {
		p.idleTimer.Stop()
		p.idleTimer = nil
	}
	p.closeReadyLocked()
	p.mu.Unlock()
}

// ReopenForNextGeneration installs a fresh wait signal after a retry arm and
// marks the entry ready for a new ask goroutine. It returns false when the
// entry has a live arm or a terminal outcome, in which case the caller must not
// start another ask.
func (p *Perm) ReopenForNextGeneration() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.done || p.armLive || !p.retry {
		return false
	}
	p.arm++
	p.armLive = true
	p.retry = false
	p.action = ""
	p.decision = nil
	p.ready = make(chan struct{})
	p.readyClosed = false
	return true
}

// CancelAsPassthrough cancels the ask as though the terminal or the node
// decided to hand the call back to Claude.
func (p *Perm) CancelAsPassthrough() { p.CancelWithReason(false) }

// CancelWithReason settles the entry as passthrough and cancels the live ask.
// A verified computer-side approval (terminal=true) also marks the shared
// terminal-decision flag so the card history records answered_by terminal.
func (p *Perm) CancelWithReason(terminal bool) {
	p.mu.Lock()
	alreadyDone := p.done
	cancel := p.cancel
	if !alreadyDone {
		if terminal && p.decided != nil {
			p.decided.Store(true)
		}
		p.done = true
		p.doneAt = time.Now()
		p.action = "passthrough"
		p.decision = nil
		p.armLive = false
		if p.idleTimer != nil {
			p.idleTimer.Stop()
			p.idleTimer = nil
		}
		p.closeReadyLocked()
	}
	p.mu.Unlock()
	if !alreadyDone && cancel != nil {
		cancel()
	}
}

// Outcome returns the current action, decision and terminal flag.
func (p *Perm) Outcome() (action string, decision map[string]any, done bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.action, p.decision, p.done
}

// Ready returns the signal closed when the current arm finishes or asks for a
// retry. Callers must obtain it after acquiring the entry for the arm they wait
// on; ReopenForNextGeneration replaces it for a later arm.
func (p *Perm) Ready() <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ready
}

// EnterWait counts one renewable long-poll and cancels any idle timer while a
// poll is attached.
func (p *Perm) EnterWait() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.waiters++
	if p.idleTimer != nil {
		p.idleTimer.Stop()
		p.idleTimer = nil
	}
}

// LeaveWait drops one poll and arms the idle abandonment timer once no poll
// remains.
func (p *Perm) LeaveWait() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.waiters > 0 {
		p.waiters--
	}
	if p.waiters == 0 && !p.done && p.idleTimer == nil {
		ttl := PermIdleTTL
		p.idleTimer = time.AfterFunc(ttl, func() { p.CancelAsPassthrough() })
	}
}

// PermCompleteRequest matches a permission-done receipt against open entries.
// All fields are unexported; NewPermCompleteRequest is the adapter constructor.
type PermCompleteRequest struct {
	sessionID    string
	pid          int
	reqID        string
	reqIDs       []string
	toolUseID    string
	agentID      string
	toolName     string
	permKey      string
	turnComplete bool
}

// NewPermCompleteRequest builds a completion receipt projection.
func NewPermCompleteRequest(sessionID string, pid int, reqID string, reqIDs []string, toolUseID, agentID, toolName, permKey string, turnComplete bool) PermCompleteRequest {
	return PermCompleteRequest{
		sessionID: sessionID, pid: pid, reqID: reqID, reqIDs: reqIDs,
		toolUseID: toolUseID, agentID: agentID, toolName: toolName,
		permKey: permKey, turnComplete: turnComplete,
	}
}

// PermLedger is the process-long authority for Claude plugin permission
// requests: open entries, recently completed request ids and recently completed
// tool-use ids. Every Node generation in a Resident process shares one ledger,
// so a reconnect or in-process window switch finds the same pending request
// and interaction identity instead of a fresh empty table.
//
// Lock order: the ledger mutex is taken first; entry mutexes are taken while
// the ledger lock is held for snapshot scans, matching the former registry
// lock -> entry lock order. No blocking wait or RPC happens under either lock.
type PermLedger struct {
	mu             sync.Mutex
	perms          map[PermID]*Perm
	completedReqs  map[PermID]time.Time
	completedTools map[string]time.Time
}

// NewPermLedger returns an empty ledger.
func NewPermLedger() *PermLedger { return &PermLedger{} }

// Acquire is the idempotent entry point for a /permission poll. It returns the
// entry to wait on, startAsk reporting whether the caller must spawn the ask
// goroutine for this arm, and alreadyDone reporting a request whose completion
// receipt is still inside the retention window (the caller answers
// passthrough immediately).
//
// A live arm never gets a second ask goroutine. An arm that ended in retry
// because its Connection was lost is reopened exactly once here and the caller
// starts the replacement ask under the current Node.
func (l *PermLedger) Acquire(req PermRequest, now time.Time) (entry *Perm, startAsk, alreadyDone bool) {
	id := NewPermID(req.sessionID, req.pid, req.reqID)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pruneLocked(now)
	if existing, ok := l.perms[id]; ok {
		existing.mu.Lock()
		done := existing.done
		retry := existing.retry
		armLive := existing.armLive
		existing.mu.Unlock()
		switch {
		case done:
			// A settled entry inside its retention window replays the outcome.
			return existing, false, false
		case retry && !armLive:
			if existing.ReopenForNextGeneration() {
				return existing, true, false
			}
			return existing, false, false
		default:
			// A live arm owns the card; this renewal only waits.
			return existing, false, false
		}
	}
	if at, ok := l.completedReqs[id]; ok && now.Sub(at) <= PermDoneTTL {
		return nil, false, true
	}
	if req.toolUseID != "" {
		key := req.sessionID + "\x00" + req.toolUseID
		if at, ok := l.completedTools[key]; ok && now.Sub(at) <= PermDoneTTL {
			return nil, false, true
		}
	}
	if l.perms == nil {
		l.perms = map[PermID]*Perm{}
	}
	entry = newPerm(req, now)
	l.perms[id] = entry
	return entry, true, false
}

// Lookup returns the open entry for a key, or nil. Test and routing helpers use
// it; production polling goes through Acquire.
func (l *PermLedger) Lookup(id PermID) *Perm {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.perms[id]
}

// pruneLocked removes expired settled entries and completion receipts.
func (l *PermLedger) pruneLocked(now time.Time) {
	for id, p := range l.perms {
		p.mu.Lock()
		expired := p.done && now.Sub(p.doneAt) > PermDoneTTL
		p.mu.Unlock()
		if expired {
			delete(l.perms, id)
		}
	}
	for id, at := range l.completedReqs {
		if now.Sub(at) > PermDoneTTL {
			delete(l.completedReqs, id)
		}
	}
	for k, at := range l.completedTools {
		if now.Sub(at) > PermDoneTTL {
			delete(l.completedTools, k)
		}
	}
}

// Complete records completion receipts and returns the distinct open entries
// matching the receipt, oldest first. The caller cancels each returned entry
// outside the ledger lock so cancellation never runs under it.
func (l *PermLedger) Complete(req PermCompleteRequest, now time.Time) []*Perm {
	var matched []*Perm
	seen := map[PermID]bool{}
	add := func(p *Perm) {
		if p != nil && !seen[p.id] {
			seen[p.id] = true
			matched = append(matched, p)
		}
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	l.pruneLocked(now)
	recordReq := func(rid string) {
		if !validPermReqID(rid) {
			return
		}
		if l.completedReqs == nil {
			l.completedReqs = map[PermID]time.Time{}
		}
		l.completedReqs[NewPermID(req.sessionID, req.pid, rid)] = now
	}
	if req.reqID != "" {
		recordReq(req.reqID)
	}
	for _, rid := range req.reqIDs {
		recordReq(rid)
	}
	if req.toolUseID != "" {
		if l.completedTools == nil {
			l.completedTools = map[string]time.Time{}
		}
		l.completedTools[req.sessionID+"\x00"+req.toolUseID] = now
	}
	if req.reqID != "" {
		add(l.perms[NewPermID(req.sessionID, req.pid, req.reqID)])
	}
	for _, rid := range req.reqIDs {
		add(l.perms[NewPermID(req.sessionID, req.pid, rid)])
	}
	if req.toolUseID != "" {
		for _, p := range l.perms {
			if p.sessionID == req.sessionID && p.pid == req.pid && p.toolUseID == req.toolUseID {
				add(p)
			}
		}
	}
	if req.turnComplete && req.reqID == "" && len(req.reqIDs) == 0 {
		for _, p := range l.perms {
			if p.sessionID == req.sessionID && p.pid == req.pid && p.agentID == req.agentID {
				add(p)
			}
		}
	}
	if len(matched) == 0 && req.toolName != "" && req.reqID == "" && len(req.reqIDs) == 0 {
		var unpaired []*Perm
		for _, p := range l.perms {
			if p.sessionID == req.sessionID && p.pid == req.pid && p.toolUseID == "" && p.permKey == req.permKey {
				_, _, done := p.Outcome()
				if !done {
					unpaired = append(unpaired, p)
				}
			}
		}
		if len(unpaired) == 1 {
			add(unpaired[0])
		}
	}
	sortPermsByCreated(matched)
	return matched
}

// CancelSession returns every open entry for one session and process. The
// caller cancels the returned entries after releasing the ledger lock.
func (l *PermLedger) CancelSession(sessionID string, pid int) []*Perm {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []*Perm
	for _, p := range l.perms {
		if p.sessionID == sessionID && (pid <= 0 || p.pid == pid) {
			out = append(out, p)
		}
	}
	return out
}

// HasActive reports whether sessionID currently has an unanswered permission.
func (l *PermLedger) HasActive(sessionID string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, p := range l.perms {
		if p.sessionID != sessionID {
			continue
		}
		_, _, done := p.Outcome()
		if !done {
			return true
		}
	}
	return false
}

// CoversAsk reports whether an active AskUserQuestion request already covers
// (sessionID, toolUseID).
func (l *PermLedger) CoversAsk(sessionID, toolUseID string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, p := range l.perms {
		if p.sessionID != sessionID || p.toolName != askToolName {
			continue
		}
		_, _, done := p.Outcome()
		if done {
			continue
		}
		if p.toolUseID == "" || (toolUseID != "" && p.toolUseID == toolUseID) {
			return true
		}
	}
	return false
}

// Len returns the number of open entries (tests and diagnostics).
func (l *PermLedger) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.perms)
}

// NewPermForTest builds an unresolved entry for white-box tests. Production
// code constructs entries only through Acquire.
func NewPermForTest(req PermRequest, now time.Time) *Perm { return newPerm(req, now) }

// SeedForTest inserts p directly into the ledger for white-box tests.
func (l *PermLedger) SeedForTest(p *Perm) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.perms == nil {
		l.perms = map[PermID]*Perm{}
	}
	l.perms[p.id] = p
}
