package meeting

// Multi-role meeting event bus and unified egress arbiter.
//
// A Feishu meeting is held by exactly one physical placeholder bot (single
// active lease + monotonic generation, avoiding Feishu 121007). Logical role
// agents (minutes, technical review, action tracking, ...) register on the
// same meeting, receive filtered inbound events through a bounded per-role
// queue (slow or failing roles never block the meeting loop or each other),
// and publish every message/card/summary only through the single egress
// arbiter bound to that physical bot and lease generation.
//
// Empty Roles configuration keeps the existing single-bot behavior unchanged.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

const (
	BusEventCaption       = "caption"
	BusEventTranscript    = "transcript"
	BusEventParticipant   = "participant"
	BusEventShare         = "share"
	BusEventMessage       = "message"
	BusEventManualControl = "manual_control"

	EgressKindMessage = "message"
	EgressKindCard    = "card"
	EgressKindSummary = "summary"

	defaultRoleQueueSize      = 64
	defaultEgressQueueSize    = 256
	defaultEgressGlobalEvery  = 250 * time.Millisecond
	defaultEgressSendTimeout  = 15 * time.Second
	maxEgressTextRunes        = 4000
	maxRoleWakeKeywords       = 16
	egressEchoFingerprintSalt = "feishu-meeting-egress-v1"

	maxEgressIdempotencyEntries = 512
	egressIdempotencyTTL        = 30 * time.Minute
	maxEgressJobRegistry        = 512
	egressJobRegistryTTL        = 30 * time.Minute
	maxTerminalLeaseGens        = 512
	terminalLeaseTTL            = 30 * time.Minute
	defaultEgressSummaryWait    = defaultEgressSendTimeout + time.Second
)

var (
	ErrStaleEgressLease      = errors.New("stale meeting lease generation for egress")
	ErrTerminalEgress        = errors.New("meeting session is terminal; egress rejected")
	ErrRoleNotRegistered     = errors.New("logical role agent is not registered for this meeting")
	ErrInvalidEgressRequest  = errors.New("invalid egress request")
	ErrEgressQueueFull       = errors.New("meeting egress queue is full")
	ErrDuplicateSummary      = errors.New("meeting summary already claimed or sent")
	ErrMeetingBusClosed      = errors.New("meeting event bus is closed")
	ErrMeetingRoleIDRequired = errors.New("meeting role id is required")
)

// RoleSpec describes one logical role agent attached to a physical bot meeting.
type RoleSpec struct {
	ID              string
	Name            string
	DisplayName     string
	SignaturePrefix string
	EventTypes      []string
	WakeKeywords    []string
	Priority        int
	MinInterval     time.Duration
	QueueSize       int
}

// MeetingRoleAgent handles inbound meeting bus events for one logical role.
// Implementations run on the role's own worker goroutine; a blocked or
// panicking agent never blocks the physical meeting loop or other roles.
type MeetingRoleAgent interface {
	HandleMeetingEvent(ctx context.Context, ev MeetingBusEvent) error
}

// RoleFunc adapts a function to MeetingRoleAgent.
type RoleFunc func(context.Context, MeetingBusEvent) error

// HandleMeetingEvent implements MeetingRoleAgent.
func (f RoleFunc) HandleMeetingEvent(ctx context.Context, ev MeetingBusEvent) error {
	return f(ctx, ev)
}

// MeetingBusEvent is one generation-fenced, non-terminal-filtered inbound event
// fanned out to subscribed logical role agents.
type MeetingBusEvent struct {
	Seq           uint64
	MeetingID     string
	Generation    uint64
	Type          string
	ActivityType  string
	Speaker       string
	SpeakerOpenID string
	Text          string
	IsChat        bool
	Mentions      []store.TranscriptMention
	At            time.Time
	ManualAction  string
	Detail        string
}

// EgressRequest is a logical role's outbound speech/card/summary request.
// Every request carries the physical bot lease token; stale generations and
// terminal meetings are rejected fail-closed.
type EgressRequest struct {
	Token          LeaseToken
	RoleID         string
	Kind           string
	Text           string
	IdempotencyKey string
	Priority       int
}

// EgressReceipt is the result returned by SubmitEgress/WaitEgress.
type EgressReceipt struct {
	JobID          string
	RoleID         string
	Kind           string
	IdempotencyKey string
	Priority       int
	State          string // queued | sent | canceled | failed | rejected | duplicate
	OriginalState  string
	Text           string
	Duplicate      bool
	Err            string
}

// RoleBusStats reports per-role inbound fanout counters.
type RoleBusStats struct {
	RoleID    string
	Delivered uint64
	Dropped   uint64
	Handled   uint64
	Failed    uint64
	Blocked   bool
}

// MeetingBusStats is a point-in-time snapshot of bus and arbiter counters.
type MeetingBusStats struct {
	Published            uint64
	Dropped              uint64
	Roles                []RoleBusStats
	EgressQueued         uint64
	EgressSent           uint64
	EgressCanceled       uint64
	EgressFailed         uint64
	EgressStaleRejected  uint64
	EgressTerminalReject uint64
	EgressDuplicate      uint64
	EgressEchoSuppressed uint64
	EgressSummarySent    uint64
	EgressInFlight       int64
	Terminal             bool
	Generation           uint64
}

func roleSpecFromConfig(cfg store.MeetingRoleConfig) RoleSpec {
	return RoleSpec{
		ID:              strings.ToLower(strings.TrimSpace(cfg.ID)),
		Name:            strings.TrimSpace(cfg.Name),
		DisplayName:     strings.TrimSpace(cfg.DisplayName),
		SignaturePrefix: strings.TrimSpace(cfg.SignaturePrefix),
		EventTypes:      append([]string(nil), cfg.EventTypes...),
		WakeKeywords:    append([]string(nil), cfg.WakeKeywords...),
		Priority:        cfg.Priority,
		MinInterval:     time.Duration(cfg.MinIntervalMs) * time.Millisecond,
		QueueSize:       cfg.QueueSize,
	}
}

func normalizeRoleSpec(spec RoleSpec) RoleSpec {
	spec.ID = strings.ToLower(strings.TrimSpace(spec.ID))
	spec.Name = strings.TrimSpace(spec.Name)
	spec.DisplayName = strings.TrimSpace(spec.DisplayName)
	spec.SignaturePrefix = strings.TrimSpace(spec.SignaturePrefix)
	if spec.Priority < 0 {
		spec.Priority = 0
	}
	if spec.Priority > 3 {
		spec.Priority = 3
	}
	if spec.QueueSize <= 0 {
		spec.QueueSize = defaultRoleQueueSize
	}
	if spec.QueueSize > store.MaxMeetingRoleQueueSize {
		spec.QueueSize = store.MaxMeetingRoleQueueSize
	}
	types := make([]string, 0, len(spec.EventTypes))
	seen := map[string]bool{}
	for _, raw := range spec.EventTypes {
		t := strings.ToLower(strings.TrimSpace(raw))
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		types = append(types, t)
	}
	spec.EventTypes = types
	keywords := make([]string, 0, len(spec.WakeKeywords))
	for _, raw := range spec.WakeKeywords {
		k := strings.TrimSpace(raw)
		if k == "" {
			continue
		}
		keywords = append(keywords, k)
		if len(keywords) >= maxRoleWakeKeywords {
			break
		}
	}
	spec.WakeKeywords = keywords
	return spec
}

func effectiveSignaturePrefix(spec RoleSpec) string {
	if p := strings.TrimSpace(spec.SignaturePrefix); p != "" {
		return p
	}
	if n := strings.TrimSpace(spec.DisplayName); n != "" {
		return "[" + n + "] "
	}
	if n := strings.TrimSpace(spec.Name); n != "" {
		return "[" + n + "] "
	}
	if id := strings.TrimSpace(spec.ID); id != "" {
		return "[" + id + "] "
	}
	return ""
}

func signRoleText(spec RoleSpec, text string) string {
	body := strings.TrimSpace(text)
	prefix := strings.TrimSpace(effectiveSignaturePrefix(spec))
	if prefix == "" {
		return body
	}
	if !strings.HasSuffix(prefix, ":") && !strings.HasSuffix(prefix, "|") {
		prefix += " "
	}
	if strings.HasPrefix(body, prefix) {
		return body
	}
	return prefix + body
}

func roleMatchesEvent(spec RoleSpec, ev MeetingBusEvent) bool {
	if len(spec.EventTypes) > 0 {
		matched := false
		for _, t := range spec.EventTypes {
			if t == "*" || t == ev.Type {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	if len(spec.WakeKeywords) > 0 {
		if ev.Type == BusEventManualControl {
			return true
		}
		haystack := strings.ToLower(strings.TrimSpace(ev.Text))
		if haystack == "" {
			return false
		}
		for _, kw := range spec.WakeKeywords {
			if kw != "" && strings.Contains(haystack, strings.ToLower(strings.TrimSpace(kw))) {
				return true
			}
		}
		return false
	}
	return true
}

type roleEndpoint struct {
	spec  RoleSpec
	agent MeetingRoleAgent

	mu    sync.Mutex
	queue chan MeetingBusEvent
	ctx   context.Context
	stop  context.CancelFunc

	delivered atomic.Uint64
	dropped   atomic.Uint64
	handled   atomic.Uint64
	failed    atomic.Uint64
	blocked   atomic.Bool
}

func (ep *roleEndpoint) currentAgent() MeetingRoleAgent {
	ep.mu.Lock()
	defer ep.mu.Unlock()
	return ep.agent
}

func (ep *roleEndpoint) run(bus *meetingEventBus) {
	for {
		select {
		case <-ep.ctx.Done():
			return
		case ev, ok := <-ep.queue:
			if !ok {
				return
			}
			agent := ep.currentAgent()
			if agent == nil {
				// Declarative config role without a registered handler: the
				// endpoint still owns a queue and can publish egress.
				continue
			}
			ep.blocked.Store(true)
			func() {
				defer func() {
					if r := recover(); r != nil {
						ep.failed.Add(1)
						bus.failed.Add(1)
						bus.logf("feishu-bots [%s]: meeting %s role %s panicked: %v",
							bus.sess.bot.ID, bus.sess.record.MeetingID, ep.spec.ID, r)
					}
					ep.blocked.Store(false)
				}()
				if err := agent.HandleMeetingEvent(ep.ctx, ev); err != nil {
					ep.failed.Add(1)
					bus.failed.Add(1)
					bus.logf("feishu-bots [%s]: meeting %s role %s handler error: %v",
						bus.sess.bot.ID, bus.sess.record.MeetingID, ep.spec.ID, err)
					return
				}
				ep.handled.Add(1)
				bus.handled.Add(1)
			}()
		}
	}
}

type meetingEventBus struct {
	mgr  *Manager
	sess *activeSession

	mu       sync.Mutex
	roles    map[string]*roleEndpoint
	closed   bool
	terminal bool
	seq      atomic.Uint64

	published atomic.Uint64
	dropped   atomic.Uint64
	handled   atomic.Uint64
	failed    atomic.Uint64
}

func newMeetingEventBus(mgr *Manager, sess *activeSession) *meetingEventBus {
	return &meetingEventBus{
		mgr:   mgr,
		sess:  sess,
		roles: map[string]*roleEndpoint{},
	}
}

func (b *meetingEventBus) logf(format string, args ...any) {
	if b != nil && b.mgr != nil && b.mgr.logf != nil {
		b.mgr.logf(format, args...)
	}
}

func (b *meetingEventBus) applyConfiguredRoles(roles []store.MeetingRoleConfig) {
	for _, cfg := range roles {
		spec := roleSpecFromConfig(cfg)
		if err := b.registerRole(spec, nil); err != nil {
			b.logf("feishu-bots [%s]: meeting %s role config %q rejected: %v",
				b.sess.bot.ID, b.sess.record.MeetingID, cfg.ID, err)
		}
	}
}

func (b *meetingEventBus) registerRole(spec RoleSpec, agent MeetingRoleAgent) error {
	if b == nil {
		return ErrMeetingBusClosed
	}
	spec = normalizeRoleSpec(spec)
	if spec.ID == "" {
		return ErrMeetingRoleIDRequired
	}
	b.mu.Lock()
	if b.closed || b.terminal {
		b.mu.Unlock()
		return ErrTerminalEgress
	}
	if prev := b.roles[spec.ID]; prev != nil {
		// Merge declarative config fields when a runtime registration only
		// supplies the handler and ID.
		if spec.Name == "" {
			spec.Name = prev.spec.Name
		}
		if spec.DisplayName == "" {
			spec.DisplayName = prev.spec.DisplayName
		}
		if spec.SignaturePrefix == "" {
			spec.SignaturePrefix = prev.spec.SignaturePrefix
		}
		if len(spec.EventTypes) == 0 {
			spec.EventTypes = append([]string(nil), prev.spec.EventTypes...)
		}
		if len(spec.WakeKeywords) == 0 {
			spec.WakeKeywords = append([]string(nil), prev.spec.WakeKeywords...)
		}
		if spec.Priority == 0 {
			spec.Priority = prev.spec.Priority
		}
		if spec.MinInterval == 0 {
			spec.MinInterval = prev.spec.MinInterval
		}
		if prev.spec.QueueSize > 0 && spec.QueueSize == defaultRoleQueueSize {
			spec.QueueSize = prev.spec.QueueSize
		}
		prev.stop()
		delete(b.roles, spec.ID)
	}
	ctx, stop := context.WithCancel(b.sess.ctx)
	ep := &roleEndpoint{
		spec:  spec,
		agent: agent,
		queue: make(chan MeetingBusEvent, spec.QueueSize),
		ctx:   ctx,
		stop:  stop,
	}
	b.roles[spec.ID] = ep
	b.mu.Unlock()
	go ep.run(b)
	return nil
}

func (b *meetingEventBus) unregisterRole(roleID string) bool {
	if b == nil {
		return false
	}
	roleID = strings.ToLower(strings.TrimSpace(roleID))
	b.mu.Lock()
	ep := b.roles[roleID]
	if ep != nil {
		ep.stop()
		delete(b.roles, roleID)
	}
	b.mu.Unlock()
	return ep != nil
}

func (b *meetingEventBus) roleSpec(roleID string) (RoleSpec, bool) {
	if b == nil {
		return RoleSpec{}, false
	}
	roleID = strings.ToLower(strings.TrimSpace(roleID))
	b.mu.Lock()
	defer b.mu.Unlock()
	ep := b.roles[roleID]
	if ep == nil {
		return RoleSpec{}, false
	}
	return ep.spec, true
}

func (b *meetingEventBus) publish(ev MeetingBusEvent) bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	if b.closed || b.terminal {
		b.mu.Unlock()
		return false
	}
	seq := b.seq.Add(1)
	ev.Seq = seq
	ev.MeetingID = b.sess.record.MeetingID
	ev.Generation = b.sess.leaseGen
	roles := make([]*roleEndpoint, 0, len(b.roles))
	for _, ep := range b.roles {
		roles = append(roles, ep)
	}
	b.mu.Unlock()

	sort.Slice(roles, func(i, j int) bool { return roles[i].spec.ID < roles[j].spec.ID })
	published := false
	for _, ep := range roles {
		if !roleMatchesEvent(ep.spec, ev) {
			continue
		}
		select {
		case ep.queue <- ev:
			ep.delivered.Add(1)
			published = true
		default:
			ep.dropped.Add(1)
			b.dropped.Add(1)
		}
	}
	if published {
		b.published.Add(1)
	}
	return published
}

func (b *meetingEventBus) closeTerminal() {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.terminal = true
	b.closed = true
	roles := make([]*roleEndpoint, 0, len(b.roles))
	for _, ep := range b.roles {
		roles = append(roles, ep)
	}
	b.mu.Unlock()
	for _, ep := range roles {
		ep.stop()
	}
}

func (b *meetingEventBus) close() {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.closed = true
	roles := make([]*roleEndpoint, 0, len(b.roles))
	for _, ep := range b.roles {
		roles = append(roles, ep)
	}
	b.mu.Unlock()
	for _, ep := range roles {
		ep.stop()
	}
}

func (b *meetingEventBus) snapshot() []RoleBusStats {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	eps := make([]*roleEndpoint, 0, len(b.roles))
	for _, ep := range b.roles {
		eps = append(eps, ep)
	}
	b.mu.Unlock()
	out := make([]RoleBusStats, 0, len(eps))
	for _, ep := range eps {
		out = append(out, RoleBusStats{
			RoleID:    ep.spec.ID,
			Delivered: ep.delivered.Load(),
			Dropped:   ep.dropped.Load(),
			Handled:   ep.handled.Load(),
			Failed:    ep.failed.Load(),
			Blocked:   ep.blocked.Load(),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RoleID < out[j].RoleID })
	return out
}

type egressJob struct {
	id         string
	req        EgressRequest
	roleSpec   RoleSpec
	rawText    string
	signedText string
	uuid       string
	priority   int
	isSummary  bool
	state      string
	receipt    EgressReceipt
	err        error
	seq        uint64
	done       chan struct{}
	doneOnce   sync.Once
}

func (j *egressJob) closeDone() {
	j.doneOnce.Do(func() { close(j.done) })
}

func (j *egressJob) snapshot() EgressReceipt {
	r := j.receipt
	r.State = j.state
	if j.err != nil {
		r.Err = j.err.Error()
	}
	return r
}

type seenEgressRecord struct {
	job *egressJob
	at  time.Time
}

type egressJobRecord struct {
	job *egressJob
	at  time.Time
	seq uint64
}

type egressArbiter struct {
	mgr  *Manager
	sess *activeSession

	mu             sync.Mutex
	wake           chan struct{}
	ctx            context.Context
	cancel         context.CancelFunc
	started        bool
	closed         bool
	terminal       bool
	terminalReason string
	queue          []*egressJob
	seen           map[string]*seenEgressRecord
	seq            uint64

	globalInterval time.Duration
	lastSendAt     time.Time
	lastRoleSendAt map[string]time.Time

	summaryClaimed     bool
	summarySent        bool
	summarySentText    string
	summaryInFlight    *egressJob
	summaryWaitTimeout time.Duration

	runDone     chan struct{}
	runDoneOnce sync.Once

	queued           atomic.Uint64
	sent             atomic.Uint64
	canceled         atomic.Uint64
	failed           atomic.Uint64
	staleRejected    atomic.Uint64
	terminalRejected atomic.Uint64
	duplicates       atomic.Uint64
	inFlight         atomic.Int64
	summarySentCnt   atomic.Uint64
}

func newEgressArbiter(mgr *Manager, sess *activeSession) *egressArbiter {
	ctx, cancel := context.WithCancel(context.Background())
	a := &egressArbiter{
		mgr:            mgr,
		sess:           sess,
		ctx:            ctx,
		cancel:         cancel,
		seen:           map[string]*seenEgressRecord{},
		lastRoleSendAt: map[string]time.Time{},
		wake:           make(chan struct{}, 1),
		runDone:        make(chan struct{}),
	}
	a.globalInterval = defaultEgressGlobalEvery
	if mgr != nil && mgr.egressGlobalInterval >= 0 {
		a.globalInterval = mgr.egressGlobalInterval
	}
	if sess != nil && sess.bot.Meeting.EgressIntervalMs > 0 {
		a.globalInterval = time.Duration(sess.bot.Meeting.EgressIntervalMs) * time.Millisecond
	}
	a.summaryWaitTimeout = defaultEgressSummaryWait
	if mgr != nil && mgr.egressSummaryWait > 0 {
		a.summaryWaitTimeout = mgr.egressSummaryWait
	}
	return a
}

// wakeLocked signals the single arbiter run loop without blocking. The
// buffered channel lets submit/state changes interrupt an idle wait or a
// per-role throttle timer so higher-priority work is reconsidered at once.
func (a *egressArbiter) wakeLocked() {
	if a == nil || a.wake == nil {
		return
	}
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

func (a *egressArbiter) signalRunDone() {
	a.runDoneOnce.Do(func() { close(a.runDone) })
}

func (a *egressArbiter) now() time.Time {
	if a != nil && a.mgr != nil && a.mgr.now != nil {
		return a.mgr.now()
	}
	return time.Now()
}

func egressUUID(meetingID, roleID, key string) string {
	sum := sha256.Sum256([]byte(egressEchoFingerprintSalt + "|" + meetingID + "|" + roleID + "|" + key))
	return "eg-" + hex.EncodeToString(sum[:12])
}

func (a *egressArbiter) startLocked() {
	if a.started || a.terminal || a.closed {
		return
	}
	a.started = true
	go func() {
		defer a.signalRunDone()
		a.run()
	}()
}

func (a *egressArbiter) submit(req EgressRequest, sess *activeSession) (EgressReceipt, error) {
	if a == nil || sess == nil {
		return EgressReceipt{}, ErrMeetingBusClosed
	}
	req.RoleID = strings.ToLower(strings.TrimSpace(req.RoleID))
	if req.RoleID == "" {
		return EgressReceipt{}, ErrMeetingRoleIDRequired
	}
	req.Kind = strings.ToLower(strings.TrimSpace(req.Kind))
	if req.Kind == "" {
		req.Kind = EgressKindMessage
	}
	switch req.Kind {
	case EgressKindMessage, EgressKindCard, EgressKindSummary:
	default:
		return EgressReceipt{}, fmt.Errorf("%w: unsupported kind %q", ErrInvalidEgressRequest, req.Kind)
	}
	if req.Priority < 0 || req.Priority > 3 {
		return EgressReceipt{}, fmt.Errorf("%w: priority %d out of range", ErrInvalidEgressRequest, req.Priority)
	}
	rawText := strings.TrimSpace(req.Text)
	if rawText == "" {
		return EgressReceipt{}, fmt.Errorf("%w: empty text", ErrInvalidEgressRequest)
	}
	if utf8.RuneCountInString(rawText) > maxEgressTextRunes {
		return EgressReceipt{}, fmt.Errorf("%w: text exceeds %d runes", ErrInvalidEgressRequest, maxEgressTextRunes)
	}
	roleSpec, ok := sess.bus.roleSpec(req.RoleID)
	if !ok {
		return EgressReceipt{}, ErrRoleNotRegistered
	}
	priority := req.Priority
	if priority == 0 {
		priority = roleSpec.Priority
	}
	signed := signRoleText(roleSpec, rawText)
	key := strings.TrimSpace(req.IdempotencyKey)
	if key == "" {
		sum := sha256.Sum256([]byte(req.RoleID + "|" + req.Kind + "|" + rawText))
		key = "auto:" + hex.EncodeToString(sum[:12])
	}
	meetingID := sess.recordSnapshot().MeetingID
	req.IdempotencyKey = key
	scopeKey := idempotencyScopeKey(req.RoleID, key)

	a.mu.Lock()
	if a.terminal || a.closed {
		a.terminalRejected.Add(1)
		a.mu.Unlock()
		return EgressReceipt{}, ErrTerminalEgress
	}
	now := a.now()
	a.pruneSeenLocked(now)
	if existing := a.seen[scopeKey]; existing != nil {
		// Idempotency: never send the same role-scoped key twice; return the original job state.
		receipt := existing.job.snapshot()
		receipt.State = "duplicate"
		receipt.OriginalState = existing.job.state
		receipt.Duplicate = true
		a.duplicates.Add(1)
		a.mu.Unlock()
		return receipt, nil
	}
	if len(a.queue) >= defaultEgressQueueSize {
		a.mu.Unlock()
		return EgressReceipt{}, ErrEgressQueueFull
	}
	if req.Kind == EgressKindSummary {
		if a.summaryClaimed || a.summarySent {
			a.mu.Unlock()
			return EgressReceipt{}, ErrDuplicateSummary
		}
		a.summaryClaimed = true
	}
	a.seq++
	id := store.NewID("ej")
	job := &egressJob{
		id:         id,
		req:        req,
		roleSpec:   roleSpec,
		rawText:    rawText,
		signedText: signed,
		uuid:       egressUUID(meetingID, req.RoleID, key),
		priority:   priority,
		isSummary:  req.Kind == EgressKindSummary,
		state:      "queued",
		seq:        a.seq,
		done:       make(chan struct{}),
		receipt: EgressReceipt{
			JobID:          id,
			RoleID:         req.RoleID,
			Kind:           req.Kind,
			IdempotencyKey: key,
			Priority:       priority,
			State:          "queued",
			Text:           signed,
		},
	}
	a.queue = append(a.queue, job)
	a.seen[scopeKey] = &seenEgressRecord{job: job, at: now}
	a.queued.Add(1)
	if a.mgr != nil {
		a.mgr.registerEgressJob(job)
	}
	a.startLocked()
	a.wakeLocked()
	receipt := job.snapshot()
	a.mu.Unlock()
	return receipt, nil
}

func idempotencyScopeKey(roleID, key string) string {
	return roleID + "\x00" + key
}

// pruneSeenLocked bounds the idempotency registry by TTL and capacity so a
// long meeting cannot grow it without bound.
func (a *egressArbiter) pruneSeenLocked(now time.Time) {
	cutoff := now.Add(-egressIdempotencyTTL)
	for key, rec := range a.seen {
		if rec.at.Before(cutoff) {
			delete(a.seen, key)
		}
	}
	for len(a.seen) >= maxEgressIdempotencyEntries {
		oldestKey := ""
		var oldest time.Time
		var oldestSeq uint64
		for key, rec := range a.seen {
			recSeq := rec.job.seq
			if oldestKey == "" || rec.at.Before(oldest) ||
				(rec.at.Equal(oldest) && recSeq < oldestSeq) {
				oldestKey = key
				oldest = rec.at
				oldestSeq = recSeq
			}
		}
		if oldestKey == "" {
			break
		}
		delete(a.seen, oldestKey)
	}
}

func (a *egressArbiter) pickLocked() *egressJob {
	if len(a.queue) == 0 {
		return nil
	}
	bestIdx := 0
	for i := 1; i < len(a.queue); i++ {
		cur := a.queue[i]
		best := a.queue[bestIdx]
		if cur.priority > best.priority || (cur.priority == best.priority && cur.seq < best.seq) {
			bestIdx = i
		}
	}
	job := a.queue[bestIdx]
	a.queue = append(a.queue[:bestIdx], a.queue[bestIdx+1:]...)
	return job
}

func (a *egressArbiter) nextWaitLocked(now time.Time) time.Duration {
	if len(a.queue) == 0 {
		return 0
	}
	bestIdx := 0
	for i := 1; i < len(a.queue); i++ {
		cur := a.queue[i]
		best := a.queue[bestIdx]
		if cur.priority > best.priority || (cur.priority == best.priority && cur.seq < best.seq) {
			bestIdx = i
		}
	}
	next := a.queue[bestIdx]
	var wait time.Duration
	if a.globalInterval > 0 && !a.lastSendAt.IsZero() {
		if d := a.globalInterval - now.Sub(a.lastSendAt); d > wait {
			wait = d
		}
	}
	if interval := next.roleSpec.MinInterval; interval > 0 {
		if last := a.lastRoleSendAt[next.req.RoleID]; !last.IsZero() {
			if d := interval - now.Sub(last); d > wait {
				wait = d
			}
		}
	}
	return wait
}

func (a *egressArbiter) run() {
	for {
		a.mu.Lock()
		for {
			if a.terminal || a.closed {
				a.mu.Unlock()
				return
			}
			if len(a.queue) == 0 {
				a.mu.Unlock()
				select {
				case <-a.wake:
				case <-a.ctx.Done():
					return
				}
				a.mu.Lock()
				continue
			}
			wait := a.nextWaitLocked(a.now())
			if wait <= 0 {
				break
			}
			a.mu.Unlock()
			timer := time.NewTimer(wait)
			select {
			case <-timer.C:
			case <-a.wake:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
			case <-a.ctx.Done():
				timer.Stop()
				return
			}
			a.mu.Lock()
		}
		job := a.pickLocked()
		if job == nil {
			a.mu.Unlock()
			continue
		}
		if job.isSummary {
			a.summaryInFlight = job
		}
		a.inFlight.Add(1)
		a.mu.Unlock()

		// Revalidate the lease generation and terminal state immediately
		// before the single physical outbound call (fail-closed).
		validateErr := a.validateBeforeSend(job)
		if validateErr != nil {
			a.completeJob(job, "rejected", validateErr)
			a.inFlight.Add(-1)
			continue
		}

		now := a.now()
		a.sess.recordEgressEcho(job.signedText, job.rawText, job.req.RoleID, job.req.IdempotencyKey, now)
		sctx, cancel := context.WithTimeout(a.ctx, defaultEgressSendTimeout)
		err := a.sess.client.BotMeetingMessage(sctx, a.sess.recordSnapshot().MeetingID, job.signedText, job.uuid)
		cancel()
		if err != nil {
			a.mu.Lock()
			terminal := a.terminal
			a.mu.Unlock()
			if terminal {
				a.completeJob(job, "canceled", ErrTerminalEgress)
			} else {
				a.completeJob(job, "failed", err)
			}
		} else {
			a.completeJob(job, "sent", nil)
		}
		a.inFlight.Add(-1)
	}
}

func (a *egressArbiter) validateBeforeSend(job *egressJob) error {
	if a == nil || a.mgr == nil {
		return ErrStaleEgressLease
	}
	if a.sess == nil {
		return ErrStaleEgressLease
	}
	a.sess.mu.Lock()
	finalized := a.sess.finalized || a.sess.detached
	a.sess.mu.Unlock()
	if finalized {
		return ErrTerminalEgress
	}
	sess, err := a.mgr.validateEgressLease(job.req.Token)
	if err != nil {
		return err
	}
	if sess != a.sess {
		return ErrStaleEgressLease
	}
	a.mu.Lock()
	terminal := a.terminal
	a.mu.Unlock()
	if terminal {
		return ErrTerminalEgress
	}
	return nil
}

func (a *egressArbiter) completeJob(job *egressJob, state string, err error) {
	now := a.now()
	a.mu.Lock()
	if job.state != "queued" {
		// Already canceled by beginTerminal/close; keep the terminal verdict
		// unless the physical send actually succeeded before cancellation.
		if state == "sent" {
			job.state = "sent"
			job.err = nil
		}
	} else {
		job.state = state
		job.err = err
	}
	if job.isSummary && a.summaryInFlight == job {
		a.summaryInFlight = nil
	}
	switch job.state {
	case "sent":
		a.sent.Add(1)
		a.lastSendAt = now
		a.lastRoleSendAt[job.req.RoleID] = now
		if job.isSummary {
			a.summarySent = true
			if text := strings.TrimSpace(job.rawText); text != "" {
				a.summarySentText = text
			}
			a.summarySentCnt.Add(1)
		}
	case "canceled":
		a.canceled.Add(1)
	case "failed":
		a.failed.Add(1)
	case "rejected":
		if errors.Is(err, ErrTerminalEgress) {
			a.terminalRejected.Add(1)
		} else {
			a.staleRejected.Add(1)
		}
	}
	if job.isSummary && job.state != "sent" {
		// A failed, canceled or rejected in-flight summary frees the single
		// summary slot so authoritative finalization can deliver the fallback.
		a.summaryClaimed = false
	}
	job.receipt.State = job.state
	if job.err != nil {
		job.receipt.Err = job.err.Error()
	}
	job.closeDone()
	a.wakeLocked()
	a.mu.Unlock()
}

func (a *egressArbiter) beginTerminal(reason string) {
	if a == nil {
		return
	}
	a.mu.Lock()
	if a.terminal {
		a.mu.Unlock()
		return
	}
	a.terminal = true
	a.terminalReason = strings.TrimSpace(reason)
	for _, job := range a.queue {
		if job.state != "queued" {
			continue
		}
		job.state = "canceled"
		job.err = ErrTerminalEgress
		job.receipt.State = "canceled"
		job.receipt.Err = ErrTerminalEgress.Error()
		if job.isSummary {
			a.summaryClaimed = false
		}
		a.canceled.Add(1)
		job.closeDone()
	}
	a.queue = nil
	waitSummary := a.summaryInFlight
	timeout := a.summaryWaitTimeout
	if timeout <= 0 {
		timeout = defaultEgressSummaryWait
	}
	a.cancel()
	a.wakeLocked()
	a.mu.Unlock()

	if waitSummary != nil {
		// Bounded wait for an in-flight role summary to finish completeJob so
		// a canceled/failed send releases summaryClaimed before finalization
		// decides whether to send the single authoritative fallback summary.
		timer := time.NewTimer(timeout)
		select {
		case <-waitSummary.done:
		case <-timer.C:
			if a.mgr != nil && a.mgr.logf != nil {
				a.mgr.logf("feishu-bots [%s]: meeting %s timed out waiting %s for in-flight summary job %s",
					a.sess.bot.ID, a.sess.record.MeetingID, timeout, waitSummary.id)
			}
		}
		timer.Stop()
	}
}

func (a *egressArbiter) claimAuthoritativeSummary() bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.summarySent || a.summaryClaimed {
		return false
	}
	a.summaryClaimed = true
	return true
}

// sentAuthoritativeSummaryText returns the raw body of the role summary that
// already owns the meeting's single authoritative summary slot, if any.
func (a *egressArbiter) sentAuthoritativeSummaryText() string {
	if a == nil {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.summarySentText
}

func (a *egressArbiter) close() {
	if a == nil {
		return
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return
	}
	a.closed = true
	for _, job := range a.queue {
		if job.state != "queued" {
			continue
		}
		job.state = "canceled"
		job.err = ErrMeetingBusClosed
		job.receipt.State = "canceled"
		job.receipt.Err = ErrMeetingBusClosed.Error()
		if job.isSummary {
			a.summaryClaimed = false
		}
		a.canceled.Add(1)
		job.closeDone()
	}
	a.queue = nil
	a.seen = map[string]*seenEgressRecord{}
	started := a.started
	a.cancel()
	a.wakeLocked()
	a.mu.Unlock()
	if !started {
		a.signalRunDone()
	}
}

func (a *egressArbiter) snapshot() MeetingBusStats {
	if a == nil {
		return MeetingBusStats{}
	}
	a.mu.Lock()
	stats := MeetingBusStats{
		EgressQueued:         a.queued.Load(),
		EgressSent:           a.sent.Load(),
		EgressCanceled:       a.canceled.Load(),
		EgressFailed:         a.failed.Load(),
		EgressStaleRejected:  a.staleRejected.Load(),
		EgressTerminalReject: a.terminalRejected.Load(),
		EgressDuplicate:      a.duplicates.Load(),
		EgressSummarySent:    a.summarySentCnt.Load(),
		EgressInFlight:       a.inFlight.Load(),
		Terminal:             a.terminal,
		Generation:           a.sess.leaseGen,
	}
	if a.sess != nil {
		stats.EgressEchoSuppressed = a.sess.egressEchoSuppressed.Load()
	}
	a.mu.Unlock()
	return stats
}

// recordEgressEcho registers the full-chain echo fingerprint for one physical
// bot outbound message: both the role-signed text and the raw role text are
// stored in the session-wide echo registry so no logical role (including other
// roles) can be re-triggered by the physical bot's receipt.
func (sess *activeSession) recordEgressEcho(signedText, rawText, roleID, key string, now time.Time) {
	if sess == nil {
		return
	}
	normSigned := normalizeWakeText(signedText)
	normRaw := normalizeWakeText(rawText)
	sess.mu.Lock()
	if normSigned != "" {
		sess.recordSentEchoLocked(normSigned, now)
	}
	if normRaw != "" && normRaw != normSigned {
		sess.recordSentEchoLocked(normRaw, now)
	}
	sess.mu.Unlock()
}

// registerEgressJob records a job in the manager-level registry so callers can
// wait for its receipt even after the session transitions to terminal.
func (m *Manager) registerEgressJob(job *egressJob) {
	if m == nil || job == nil {
		return
	}
	now := m.now()
	m.egressMu.Lock()
	if m.egressJobs == nil {
		m.egressJobs = map[string]*egressJobRecord{}
	}
	cutoff := now.Add(-egressJobRegistryTTL)
	for id, rec := range m.egressJobs {
		if rec.at.Before(cutoff) {
			delete(m.egressJobs, id)
		}
	}
	for len(m.egressJobs) >= maxEgressJobRegistry {
		oldestID := ""
		var oldest time.Time
		var oldestSeq uint64
		for id, rec := range m.egressJobs {
			if oldestID == "" || rec.at.Before(oldest) ||
				(rec.at.Equal(oldest) && rec.seq < oldestSeq) {
				oldestID = id
				oldest = rec.at
				oldestSeq = rec.seq
			}
		}
		if oldestID == "" {
			break
		}
		delete(m.egressJobs, oldestID)
	}
	m.egressJobSeq++
	m.egressJobs[job.id] = &egressJobRecord{job: job, at: now, seq: m.egressJobSeq}
	m.egressMu.Unlock()
}

// WaitEgress waits for a submitted egress job and returns its final receipt.
func (m *Manager) WaitEgress(ctx context.Context, jobID string) (EgressReceipt, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	m.egressMu.Lock()
	rec := m.egressJobs[jobID]
	m.egressMu.Unlock()
	if rec == nil || rec.job == nil {
		return EgressReceipt{}, fmt.Errorf("egress job %q not found", jobID)
	}
	job := rec.job
	select {
	case <-job.done:
	case <-ctx.Done():
		return EgressReceipt{}, ctx.Err()
	}
	return job.snapshot(), nil
}

// validateEgressLease returns the active session for a valid lease token, or
// ErrTerminalEgress for a generation that finalized, or ErrStaleEgressLease.
func (m *Manager) validateEgressLease(token LeaseToken) (*activeSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	sess := m.sessionForTokenLocked(token)
	if sess != nil && m.tokenMatchesLocked(token, sess) {
		return sess, nil
	}
	if token.Generation > 0 {
		now := m.now()
		m.pruneTerminalLeaseGensLocked(now)
		if _, ok := m.terminalLeaseGens[token.Generation]; ok {
			return nil, ErrTerminalEgress
		}
	}
	return nil, ErrStaleEgressLease
}

func (m *Manager) pruneTerminalLeaseGensLocked(now time.Time) {
	cutoff := now.Add(-terminalLeaseTTL)
	for gen, at := range m.terminalLeaseGens {
		if at.Before(cutoff) {
			delete(m.terminalLeaseGens, gen)
		}
	}
	for len(m.terminalLeaseGens) >= maxTerminalLeaseGens {
		oldestGen := uint64(0)
		var oldest time.Time
		for gen, at := range m.terminalLeaseGens {
			if oldestGen == 0 || at.Before(oldest) ||
				(at.Equal(oldest) && gen < oldestGen) {
				oldestGen = gen
				oldest = at
			}
		}
		if oldestGen == 0 {
			break
		}
		delete(m.terminalLeaseGens, oldestGen)
	}
}

func (m *Manager) markLeaseTerminal(gen uint64) {
	if m == nil || gen == 0 {
		return
	}
	now := m.now()
	m.mu.Lock()
	if m.terminalLeaseGens == nil {
		m.terminalLeaseGens = map[uint64]time.Time{}
	}
	m.pruneTerminalLeaseGensLocked(now)
	m.terminalLeaseGens[gen] = now
	m.mu.Unlock()
}

// RegisterRoleAgent registers or updates a logical role agent on an active
// meeting. The lease token's generation is validated; stale generations fail
// closed with ErrStaleEgressLease, terminal meetings with ErrTerminalEgress.
func (m *Manager) RegisterRoleAgent(token LeaseToken, spec RoleSpec, agent MeetingRoleAgent) error {
	sess, err := m.validateEgressLease(token)
	if err != nil {
		return err
	}
	if sess.bus == nil {
		return ErrMeetingBusClosed
	}
	return sess.bus.registerRole(spec, agent)
}

// UnregisterRoleAgent removes a logical role agent from an active meeting.
func (m *Manager) UnregisterRoleAgent(token LeaseToken, roleID string) error {
	sess, err := m.validateEgressLease(token)
	if err != nil {
		return err
	}
	if sess.bus == nil {
		return ErrMeetingBusClosed
	}
	if !sess.bus.unregisterRole(roleID) {
		return ErrRoleNotRegistered
	}
	return nil
}

// SubmitEgress routes one logical role outbound request through the unified
// physical-bot egress arbiter. Stale lease generations and terminal meetings
// fail closed; duplicate idempotency keys return a duplicate receipt without
// sending again.
func (m *Manager) SubmitEgress(req EgressRequest) (EgressReceipt, error) {
	sess, err := m.validateEgressLease(req.Token)
	if err != nil {
		return EgressReceipt{}, err
	}
	if sess.arbiter == nil {
		return EgressReceipt{}, ErrMeetingBusClosed
	}
	sess.mu.Lock()
	finalized := sess.finalized || sess.detached
	sess.mu.Unlock()
	if finalized {
		return EgressReceipt{}, ErrTerminalEgress
	}
	return sess.arbiter.submit(req, sess)
}

// PublishManualControl injects a generation-fenced manual-control event into
// the meeting event bus. It is non-terminal: it never ends the meeting.
func (m *Manager) PublishManualControl(token LeaseToken, action, detail string) error {
	sess, err := m.validateEgressLease(token)
	if err != nil {
		return err
	}
	if sess.bus == nil {
		return ErrMeetingBusClosed
	}
	sess.mu.Lock()
	finalized := sess.finalized || sess.detached
	sess.mu.Unlock()
	if finalized {
		return ErrTerminalEgress
	}
	sess.bus.publish(MeetingBusEvent{
		Type:         BusEventManualControl,
		ManualAction: strings.TrimSpace(action),
		Detail:       strings.TrimSpace(detail),
		At:           m.now().UTC(),
	})
	return nil
}

// MeetingBusStats returns bus and egress arbiter counters for the meeting
// bound to token.
func (m *Manager) MeetingBusStats(token LeaseToken) (MeetingBusStats, error) {
	sess, err := m.validateEgressLease(token)
	if err != nil {
		return MeetingBusStats{}, err
	}
	stats := sess.arbiter.snapshot()
	if sess.bus != nil {
		stats.Published = sess.bus.published.Load()
		stats.Dropped = sess.bus.dropped.Load()
		stats.Roles = sess.bus.snapshot()
	}
	return stats, nil
}

func isParticipantActivity(activityType string) bool {
	lower := strings.ToLower(strings.TrimSpace(activityType))
	if lower == "" {
		return false
	}
	for _, marker := range []string{
		"participant", "member", "attendee", "guest",
		"join", "joined", "joining", "leave", "leaves", "leaving", "left",
		"exit", "exited",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func busEventTypeForActivity(ev feishu.MeetingActivityEvent) string {
	kind := strings.ToLower(strings.TrimSpace(ev.ActivityType))
	if ev.IsSubActivity || feishu.IsSubActivityType(ev.ActivityType) {
		if isParticipantActivity(kind) {
			return BusEventParticipant
		}
		return BusEventShare
	}
	if ev.IsChat {
		return BusEventMessage
	}
	switch {
	case strings.Contains(kind, "caption"), strings.Contains(kind, "subtitle"):
		return BusEventCaption
	case strings.Contains(kind, "transcript"):
		return BusEventTranscript
	case isParticipantActivity(kind):
		return BusEventParticipant
	case strings.Contains(kind, "share"), strings.Contains(kind, "presenter"):
		return BusEventShare
	default:
		return BusEventCaption
	}
}

func (m *Manager) publishBusActivity(sess *activeSession, ev feishu.MeetingActivityEvent, entry *transcriptEntry) {
	if sess == nil || sess.bus == nil {
		return
	}
	sess.mu.Lock()
	finalized := sess.finalized || sess.detached
	sess.mu.Unlock()
	if finalized {
		return
	}
	busEv := MeetingBusEvent{
		Type:          busEventTypeForActivity(ev),
		ActivityType:  ev.ActivityType,
		Speaker:       strings.TrimSpace(ev.SpeakerName),
		SpeakerOpenID: strings.TrimSpace(ev.SpeakerOpenID),
		Text:          strings.TrimSpace(ev.Text),
		IsChat:        ev.IsChat,
		At:            m.now().UTC(),
	}
	if !ev.Timestamp.IsZero() {
		busEv.At = ev.Timestamp.UTC()
	}
	for _, mt := range ev.Mentions {
		name := strings.TrimSpace(mt.Name)
		oid := strings.TrimSpace(mt.OpenID)
		if name != "" && feishu.ValidOpenID(oid) {
			busEv.Mentions = append(busEv.Mentions, store.TranscriptMention{Name: name, OpenID: oid})
		}
	}
	if entry != nil {
		busEv.Speaker = entry.Speaker
		busEv.SpeakerOpenID = entry.SpeakerOpenID
		busEv.Text = entry.Text
		busEv.IsChat = entry.IsChat
		busEv.Mentions = append([]store.TranscriptMention(nil), entry.Mentions...)
		busEv.At = entry.At
	}
	sess.bus.publish(busEv)
}
