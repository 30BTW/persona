// Package meeting coordinates automatic and invite-driven Feishu VC meeting
// attendance across multiple bots, enforcing single-bot-per-meeting arbitration
// (Feishu allows only one bot per meeting at a time, error 121007), ingesting
// real-time vc.bot.meeting_activity_v1 events with deduplicated polling fallback,
// answering explicit wake-triggered read-only in-meeting questions inside a
// dedicated per-meeting non-main Persona conversation, and summarizing meetings
// on leave.
package meeting

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/proactive"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

const (
	defaultPollInterval    = 5 * time.Second
	defaultQAPollInterval  = 500 * time.Millisecond
	calendarRefreshLead    = 5 * time.Minute
	dedupFingerprintWindow = 15 * time.Second
	dedupRetentionWindow   = 30 * time.Minute
	maxDedupEntries        = 4000
	echoRetentionWindow    = 30 * time.Minute
	maxEchoEntries         = 64

	externalEventRetention   = 24 * time.Hour
	maxExternalEventEntries  = 2000
	codeMeetingAlreadyHasBot = 121007 // Feishu allows only one bot per meeting at a time

	maxInitialTranscriptLines = 120
	maxInitialTranscriptChars = 12000
	maxFollowUpTranscriptChar = 8000
	maxMeetingReplyRunes      = 800
	qaTurnTimeout             = 90 * time.Second

	maxMeetingDuration      = 24 * time.Hour
	statePersistEveryNLines = 10
	statePersistMinInterval = 15 * time.Second
	pollErrorLogMinInterval = 60 * time.Second
	defaultSummaryPollEvery = 2 * time.Second
	maxPersistedErrorRunes  = 400
	maxEndReasonRunes       = 128

	// Poll-driven meeting end confirmation thresholds: require consecutive confirmations
	// before calling BotLeaveMeeting + finalize so a single transient Feishu VC poll glitch
	// (especially right after Hub rolling restart recovery) never causes premature leave.
	defaultPollEndConfirmCount = 2
	// Ambiguous/borderline VC error codes (e.g. 122001 "meeting status unexpected" or 20001)
	// or the very first immediate poll after restart recovery require one extra confirmation.
	defaultPollEndStrictConfirmCount = 3
	defaultPollEndConfirmDelay       = 2 * time.Second
	// Bounded empty-room grace: when the authoritative roster explicitly reports no human
	// participants (only the bot remains), leave after this bounded window instead of idling
	// until the 24h cap. Unknown/absent rosters never arm the grace timer.
	defaultEmptyRoomGrace      = 5 * time.Minute
	defaultEmptyRoomProbeEvery = 30 * time.Second

	// Bounded retry parameters for transient Hub errors (HTTP 502/503/504, launchers_pending,
	// connection refused/reset/EOF) during post-meeting summary generation.
	defaultSummaryRetryMaxAttempts = 5 // 1 initial + up to 4 retries (~75s total backoff budget)
	defaultSummaryRetryInitialWait = 5 * time.Second
	defaultSummaryRetryMaxWait     = 30 * time.Second

	missingVCPermissionHint = "请检查飞书开放平台权限：为该机器人开通 vc:meeting.meetingevent:read 权限，并订阅 vc.bot.meeting_activity_v1、vc.bot.meeting_ended_v1 事件后重新发布应用。"
)

// CalendarTokenRefresher refreshes an expiring/missing calendar user access token for bot
// using its persisted refresh token, returning the refreshed token pair.
type CalendarTokenRefresher func(ctx context.Context, bot store.BotConfig) (feishu.UserOAuthToken, error)

// ScanSummary summarizes one calendar auto-join scan pass across all bots.
type ScanSummary struct {
	EnabledAutoJoinBots int      `json:"enabled_auto_join_bots"`
	ScannedBots         int      `json:"scanned_bots"`
	Joined              int      `json:"joined"`
	RefreshedBots       int      `json:"refreshed_bots"`
	MissingAuthBots     []string `json:"missing_auth_bots,omitempty"`
	AuthErrorBots       []string `json:"auth_error_bots,omitempty"`
}

// BotScanStatus captures the last calendar scan outcome for one bot (redacted, safe for UI/MCP).
type BotScanStatus struct {
	LastScanAt time.Time `json:"last_scan_at,omitzero"`
	Status     string    `json:"status,omitempty"` // ok | missing_auth | auth_expired | error | joined
	Joined     int       `json:"joined,omitempty"`
	Detail     string    `json:"detail,omitempty"`
}

// Manager owns active meeting sessions across all configured bots.
type Manager struct {
	store *store.Store
	hub   *hub.Client
	logf  func(string, ...any)
	// reloadMeeting re-reads the current record by exact ID before a recovery
	// session is registered or a stale record is finalized, so an old snapshot
	// cannot reopen or overwrite a meeting that ended meanwhile.
	reloadMeeting func(botID, id string) (store.MeetingRecord, bool)

	now                     func() time.Time
	pollInterval            time.Duration
	qaPollInterval          time.Duration
	summaryPollEvery        time.Duration
	pollEndConfirmCount     int
	pollEndStrictConfirm    int
	pollEndConfirmDelay     time.Duration
	emptyRoomGrace          time.Duration
	emptyRoomProbeEvery     time.Duration
	summaryRetryMaxAttempts int
	summaryRetryInitialWait time.Duration
	summaryRetryMaxWait     time.Duration
	statePersistEveryN      int
	statePersistWindow      time.Duration
	pollErrLogWindow        time.Duration
	calendarRefresh         CalendarTokenRefresher
	calendarRefreshLocks    map[string]*sync.Mutex
	tokenRefusedCode        map[int]bool

	mu                 sync.Mutex
	shutdownCtx        context.Context                          // host/plugin lifecycle context; cancellation detaches watchLoops without leaving or finalizing
	activeByMeeting    map[string]*activeSession                // meetingNo or meetingID -> session
	activeByBot        map[string]map[string]*activeSession     // botID -> recordID -> session (1:N concurrent meetings per bot)
	leaseByMeeting     map[string]uint64                        // meetingNo or meetingID -> current lease generation
	joiningByMeeting   map[string]string                        // meetingNo or meetingID -> botID currently executing join RPC
	joiningByBot       map[string]map[string]struct{}           // botID -> set of reservation keys currently executing join RPC
	joiningSummaryChat map[string]string                        // lockKey -> pending summary_chat_id while join RPC is in flight
	joiningCancels     map[string]map[string]context.CancelFunc // botID -> reservation key -> cancel for in-flight join RPC
	botStopGeneration  map[string]uint64                        // botID -> increments on StopBot to fence in-flight joins
	seenExternalEvts   map[string]time.Time                     // external event_key -> processed at
	inFlightExtEvents  map[string]struct{}                      // external event_key currently being processed
	botIdentities      map[string]botIdentity                   // botID -> Feishu open_id & app_name
	lastScanByBot      map[string]BotScanStatus                 // botID -> most recent ScanAutoJoin status

	calendarMeetings  map[string][]feishu.CalendarMeeting // last successful scan, guarded by mu
	calendarWriteMu   sync.Mutex
	autoJoinInFlight  map[calendarOccurrence]struct{} // guarded by calendarWriteMu
	recoveryMu        sync.Mutex
	recoveryRunning   bool
	recoveryStartedAt time.Time

	// Multi-role meeting bus / unified egress arbiter settings and terminal fence.
	egressGlobalInterval time.Duration
	egressSummaryWait    time.Duration
	egressMu             sync.Mutex
	egressJobs           map[string]*egressJobRecord
	egressJobSeq         uint64
	terminalLeaseGens    map[uint64]time.Time
}

type botIdentity struct {
	openID  string
	appName string
}

type transcriptEntry struct {
	Speaker       string
	SpeakerOpenID string
	Mentions      []store.TranscriptMention
	Text          string
	IsChat        bool
	At            time.Time
}

// participantDirectory tracks observed participant name -> open_id mappings for
// one meeting while detecting duplicate-name ambiguity. A name mapped to two or
// more distinct open_ids is marked ambiguous and excluded from RenderCardMentions
// so the original @Name text is preserved instead of pinging the wrong person.
type participantDirectory struct {
	byName map[string]string
	ambig  map[string]bool
}

func newParticipantDirectory() *participantDirectory {
	return &participantDirectory{
		byName: map[string]string{},
		ambig:  map[string]bool{},
	}
}

func (d *participantDirectory) record(name, openID, botOpenID string) {
	if d == nil {
		return
	}
	n := strings.TrimSpace(name)
	id := strings.TrimSpace(openID)
	if n == "" || !feishu.ValidOpenID(id) {
		return
	}
	if botOpenID != "" && strings.EqualFold(id, strings.TrimSpace(botOpenID)) {
		return
	}
	if d.ambig[n] {
		return
	}
	if prev, exists := d.byName[n]; exists {
		if prev != id {
			delete(d.byName, n)
			d.ambig[n] = true
		}
		return
	}
	d.byName[n] = id
}

func (d *participantDirectory) clone() *participantDirectory {
	cp := newParticipantDirectory()
	if d == nil {
		return cp
	}
	for k, v := range d.byName {
		cp.byName[k] = v
	}
	for k, v := range d.ambig {
		cp.ambig[k] = v
	}
	return cp
}

func (d *participantDirectory) resolvedMap(botOpenID string) map[string]string {
	if d == nil || len(d.byName) == 0 {
		return nil
	}
	botID := strings.TrimSpace(botOpenID)
	out := make(map[string]string, len(d.byName))
	for k, v := range d.byName {
		if d.ambig[k] || !feishu.ValidOpenID(v) {
			continue
		}
		if botID != "" && strings.EqualFold(v, botID) {
			continue
		}
		out[k] = v
	}
	return out
}

func buildDirectoryFromEntries(entries []transcriptEntry, botOpenID string) *participantDirectory {
	dir := newParticipantDirectory()
	for _, e := range entries {
		dir.record(e.Speaker, e.SpeakerOpenID, botOpenID)
		for _, mt := range e.Mentions {
			dir.record(mt.Name, mt.OpenID, botOpenID)
		}
	}
	return dir
}

type fingerprintRecord struct {
	at         time.Time
	source     string
	hadEventID bool
}

type sentEchoRecord struct {
	norm string
	at   time.Time
}

// globalLeaseGeneration is monotonic across Manager instances in the process so
// a lease token minted before a hot-standby handover or recovery can never match
// a later session, even when a fresh Manager is constructed.
var globalLeaseGeneration atomic.Uint64

// LeaseToken is the generation-fenced identity of one physical bot's meeting lease.
// Commands bound to a stale generation (late push events, delayed leave instructions,
// or a hot-standby handover race) are rejected by the manager.
type LeaseToken struct {
	BotID      string
	MeetingID  string
	MeetingNo  string
	Generation uint64
}

type activeSession struct {
	record    store.MeetingRecord
	ctx       context.Context
	cancel    context.CancelFunc
	client    *feishu.Client
	bot       store.BotConfig
	meetingNo string
	leaseGen  uint64

	mu                     sync.Mutex
	persistMu              sync.Mutex // serializes transcript JSONL appends and state.json writes for this session
	botOpenID              string
	botAppName             string
	transcript             []transcriptEntry
	participants           *participantDirectory
	seenEventIDs           map[string]time.Time
	seenFingerprints       map[string]fingerprintRecord
	sentReplies            []sentEchoRecord
	qaSession              *hub.SessionRef
	lastSentTranscript     int
	qaInFlight             bool
	lastQATriggerAt        time.Time
	lastSavedLinesCount    int
	lastSavedAt            time.Time
	needsInitialStateFlush bool
	loggedFirstActivity    bool
	lastPollErrText        string
	lastPollErrLogAt       time.Time
	hasPollError           bool
	endReason              string
	endConfirmed           bool // polling confirmed the end, unlike a leave by the bot itself
	detached               bool
	finalized              bool
	endingConfirming       bool
	endingReason           string
	endingSource           string
	endingSignals          int
	endingStrict           bool
	liveActivitySeq        uint64
	wakeCh                 chan struct{}
	finalizeDone           chan struct{}

	bus     *meetingEventBus
	arbiter *egressArbiter

	runtimeCloseOnce     sync.Once
	egressEchoSuppressed atomic.Uint64

	qaWG sync.WaitGroup
}

// closeBusArbiter idempotently stops the meeting event bus role workers and
// the egress arbiter worker. It is called from watchLoop teardown, detach and
// StopBot so a detached session never leaks an arbiter goroutine blocked on
// its condition variable.
func (sess *activeSession) closeBusArbiter() {
	if sess == nil {
		return
	}
	sess.runtimeCloseOnce.Do(func() {
		if sess.bus != nil {
			sess.bus.close()
		}
		if sess.arbiter != nil {
			sess.arbiter.close()
		}
	})
}

func (sess *activeSession) setEndReason(reason string) {
	reason = sanitizeEndReason(reason)
	if reason == "" {
		return
	}
	sess.mu.Lock()
	if sess.endReason == "" {
		sess.endReason = reason
	}
	sess.mu.Unlock()
}

func (sess *activeSession) currentEndReason() string {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return sess.endReason
}

func (sess *activeSession) wake() {
	if sess == nil || sess.wakeCh == nil {
		return
	}
	select {
	case sess.wakeCh <- struct{}{}:
	default:
	}
}

// noteEndingSignalLocked records an end signal. Only authoritative observations
// (successful poll responses or classified poll API errors) advance endingSignals;
// a push event merely enters EndingConfirming and wakes the authority recheck.
func (sess *activeSession) noteEndingSignalLocked(source, reason string, authoritative, strict bool) (signals int, strictNow bool, pendingReason string) {
	if !sess.endingConfirming {
		sess.endingConfirming = true
		sess.endingSignals = 0
		sess.endingStrict = false
		sess.endingReason = sanitizeEndReason(reason)
		sess.endingSource = strings.TrimSpace(source)
	} else {
		if sess.endingReason == "" {
			sess.endingReason = sanitizeEndReason(reason)
		}
		if sess.endingSource == "" {
			sess.endingSource = strings.TrimSpace(source)
		}
	}
	if authoritative {
		sess.endingSignals++
		if strict {
			sess.endingStrict = true
		}
	}
	return sess.endingSignals, sess.endingStrict, sess.endingReason
}

func (sess *activeSession) clearEndingConfirmLocked() (had bool, reason string) {
	had = sess.endingConfirming
	reason = sess.endingReason
	sess.endingConfirming = false
	sess.endingReason = ""
	sess.endingSource = ""
	sess.endingSignals = 0
	sess.endingStrict = false
	return had, reason
}

func (sess *activeSession) clearEndingConfirm() (had bool, reason string) {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return sess.clearEndingConfirmLocked()
}

// requestEnding enters EndingConfirming for a non-authoritative push signal and
// wakes watchLoop to run the authoritative poll recheck. It never cancels the
// session context directly.
func (sess *activeSession) requestEnding(source, reason string) bool {
	if sess == nil {
		return false
	}
	sess.mu.Lock()
	if sess.finalized || sess.detached {
		sess.mu.Unlock()
		return false
	}
	sess.noteEndingSignalLocked(source, reason, false, false)
	sess.mu.Unlock()
	sess.wake()
	return true
}

func (sess *activeSession) markLiveActivityLocked() {
	sess.liveActivitySeq++
}

func (sess *activeSession) liveActivitySnapshot() uint64 {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return sess.liveActivitySeq
}

func (sess *activeSession) endingState() (confirming bool, signals int, strict bool, reason string) {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return sess.endingConfirming, sess.endingSignals, sess.endingStrict, sess.endingReason
}

func (sess *activeSession) closeFinalizeDone() {
	if sess == nil || sess.finalizeDone == nil {
		return
	}
	select {
	case <-sess.finalizeDone:
	default:
		close(sess.finalizeDone)
	}
}

func (sess *activeSession) recordSnapshot() store.MeetingRecord {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return sess.record
}

// NewManager creates a multi-bot meeting coordinator.
func NewManager(st *store.Store, hc *hub.Client, logf func(string, ...any)) *Manager {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &Manager{
		store:                   st,
		hub:                     hc,
		logf:                    logf,
		reloadMeeting:           st.FindMeeting,
		now:                     time.Now,
		pollInterval:            defaultPollInterval,
		qaPollInterval:          defaultQAPollInterval,
		summaryPollEvery:        defaultSummaryPollEvery,
		pollEndConfirmCount:     defaultPollEndConfirmCount,
		pollEndStrictConfirm:    defaultPollEndStrictConfirmCount,
		pollEndConfirmDelay:     defaultPollEndConfirmDelay,
		emptyRoomGrace:          defaultEmptyRoomGrace,
		emptyRoomProbeEvery:     defaultEmptyRoomProbeEvery,
		summaryRetryMaxAttempts: defaultSummaryRetryMaxAttempts,
		summaryRetryInitialWait: defaultSummaryRetryInitialWait,
		summaryRetryMaxWait:     defaultSummaryRetryMaxWait,
		statePersistEveryN:      statePersistEveryNLines,
		statePersistWindow:      statePersistMinInterval,
		pollErrLogWindow:        pollErrorLogMinInterval,
		calendarRefreshLocks:    map[string]*sync.Mutex{},
		calendarMeetings:        map[string][]feishu.CalendarMeeting{},
		tokenRefusedCode: map[int]bool{
			99991661: true,
			99991663: true,
			99991664: true,
			99991668: true,
			99991677: true,
		},
		activeByMeeting:      map[string]*activeSession{},
		activeByBot:          map[string]map[string]*activeSession{},
		leaseByMeeting:       map[string]uint64{},
		joiningByMeeting:     map[string]string{},
		joiningByBot:         map[string]map[string]struct{}{},
		joiningSummaryChat:   map[string]string{},
		joiningCancels:       map[string]map[string]context.CancelFunc{},
		autoJoinInFlight:     map[calendarOccurrence]struct{}{},
		botStopGeneration:    map[string]uint64{},
		seenExternalEvts:     map[string]time.Time{},
		inFlightExtEvents:    map[string]struct{}{},
		botIdentities:        map[string]botIdentity{},
		lastScanByBot:        map[string]BotScanStatus{},
		egressGlobalInterval: defaultEgressGlobalEvery,
		egressSummaryWait:    defaultEgressSummaryWait,
		egressJobs:           map[string]*egressJobRecord{},
		terminalLeaseGens:    map[uint64]time.Time{},
	}
}

func (m *Manager) beginRecovery() {
	m.recoveryMu.Lock()
	m.recoveryRunning = true
	m.recoveryStartedAt = m.now().UTC()
	m.recoveryMu.Unlock()
}

func (m *Manager) endRecovery() {
	m.recoveryMu.Lock()
	m.recoveryRunning = false
	m.recoveryMu.Unlock()
}

// recoveryBlocksAutoJoin reports whether calendar scanning must wait for the
// in-flight recovery pass. A stale running flag older than the bound is ignored
// so a crashed recovery callback can never block scanning forever. Manual joins
// and external triggers do not call this.
func (m *Manager) recoveryBlocksAutoJoin() bool {
	m.recoveryMu.Lock()
	defer m.recoveryMu.Unlock()
	if !m.recoveryRunning {
		return false
	}
	if !m.recoveryStartedAt.IsZero() && m.now().UTC().Sub(m.recoveryStartedAt) > calendarRecoveryMaxWait {
		m.recoveryRunning = false
		return false
	}
	return true
}

// SetShutdownContext binds the plugin/host lifecycle context to the Manager.
// When ctx is canceled (for example, during a Hub upgrade or graceful extension restart),
// active watchLoops flush any dirty record metadata and exit cleanly while keeping
// meetings status="active" without calling BotLeaveMeeting or finalizing summaries.
func (m *Manager) SetShutdownContext(ctx context.Context) {
	m.mu.Lock()
	m.shutdownCtx = ctx
	m.mu.Unlock()
}

func (m *Manager) currentShutdownContext() context.Context {
	m.mu.Lock()
	ctx := m.shutdownCtx
	m.mu.Unlock()
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

// SetCalendarTokenRefresher configures how ScanAutoJoin refreshes expiring calendar OAuth tokens.
func (m *Manager) SetCalendarTokenRefresher(fn CalendarTokenRefresher) {
	m.mu.Lock()
	m.calendarRefresh = fn
	m.mu.Unlock()
}

// LastScanStatus returns the most recent calendar scan status recorded for botID.
func (m *Manager) LastScanStatus(botID string) (BotScanStatus, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.lastScanByBot[strings.TrimSpace(botID)]
	return st, ok
}

func (m *Manager) recordBotScan(botID string, st BotScanStatus) {
	m.mu.Lock()
	m.lastScanByBot[botID] = st
	m.mu.Unlock()
}

func (m *Manager) addActiveSessionLocked(sess *activeSession) {
	if sess == nil {
		return
	}
	if sess.leaseGen == 0 {
		sess.leaseGen = globalLeaseGeneration.Add(1)
		for _, key := range meetingLeaseKeys(sess.record.MeetingID, sess.meetingNo) {
			m.leaseByMeeting[key] = sess.leaseGen
		}
	}
	if m.activeByBot[sess.bot.ID] == nil {
		m.activeByBot[sess.bot.ID] = map[string]*activeSession{}
	}
	m.activeByBot[sess.bot.ID][sess.record.ID] = sess
	if sess.record.MeetingID != "" {
		m.activeByMeeting[sess.record.MeetingID] = sess
	}
	if sess.meetingNo != "" {
		m.activeByMeeting[sess.meetingNo] = sess
	}
}

func (m *Manager) removeActiveSessionLocked(sess *activeSession) {
	if sess == nil {
		return
	}
	if botSessions := m.activeByBot[sess.bot.ID]; botSessions != nil {
		if botSessions[sess.record.ID] == sess {
			delete(botSessions, sess.record.ID)
		}
		if len(botSessions) == 0 {
			delete(m.activeByBot, sess.bot.ID)
		}
	}
	if m.activeByMeeting[sess.record.MeetingID] == sess {
		delete(m.activeByMeeting, sess.record.MeetingID)
	}
	if sess.meetingNo != "" && m.activeByMeeting[sess.meetingNo] == sess {
		delete(m.activeByMeeting, sess.meetingNo)
	}
	for _, key := range meetingLeaseKeys(sess.record.MeetingID, sess.meetingNo) {
		if m.leaseByMeeting[key] == sess.leaseGen {
			delete(m.leaseByMeeting, key)
		}
	}
}

func meetingLeaseKeys(meetingID, meetingNo string) []string {
	keys := make([]string, 0, 2)
	if id := strings.TrimSpace(meetingID); id != "" {
		keys = append(keys, id)
	}
	if no := strings.TrimSpace(meetingNo); no != "" && no != strings.TrimSpace(meetingID) {
		keys = append(keys, no)
	}
	return keys
}

func (m *Manager) addBotJoiningLocked(botID, key string) {
	if m.joiningByBot[botID] == nil {
		m.joiningByBot[botID] = map[string]struct{}{}
	}
	m.joiningByBot[botID][key] = struct{}{}
}

func (m *Manager) removeBotJoiningLocked(botID, key string) {
	if keys := m.joiningByBot[botID]; keys != nil {
		delete(keys, key)
		if len(keys) == 0 {
			delete(m.joiningByBot, botID)
		}
	}
	if cancels := m.joiningCancels[botID]; cancels != nil {
		delete(cancels, key)
		if len(cancels) == 0 {
			delete(m.joiningCancels, botID)
		}
	}
}

func (m *Manager) setBotJoiningCancelLocked(botID, key string, cancel context.CancelFunc) {
	if m.joiningCancels[botID] == nil {
		m.joiningCancels[botID] = map[string]context.CancelFunc{}
	}
	m.joiningCancels[botID][key] = cancel
}

// ActiveMeetings returns sanitized snapshots of currently active meetings,
// optionally filtered by botID (newest first, deterministic tie-breaker by ID).
func (m *Manager) ActiveMeetings(botID string) []store.MeetingRecord {
	botID = strings.TrimSpace(botID)
	m.mu.Lock()
	var sessions []*activeSession
	if botID != "" {
		for _, sess := range m.activeByBot[botID] {
			sessions = append(sessions, sess)
		}
	} else {
		for _, botSessions := range m.activeByBot {
			for _, sess := range botSessions {
				sessions = append(sessions, sess)
			}
		}
	}
	m.mu.Unlock()

	if len(sessions) == 0 {
		return nil
	}
	out := make([]store.MeetingRecord, 0, len(sessions))
	for _, sess := range sessions {
		out = append(out, sanitizePublicMeetingRecord(sess.recordSnapshot()))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].JoinedAt.Equal(out[j].JoinedAt) {
			return out[i].JoinedAt.After(out[j].JoinedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// StopBot fences off all active meeting sessions of botID without leaving the
// meeting or generating summaries, so deleted/disabled/rotated credentials can
// never keep polling or sending under the old configuration.
func (m *Manager) StopBot(botID string) {
	botID = strings.TrimSpace(botID)
	if botID == "" {
		return
	}
	m.mu.Lock()
	m.botStopGeneration[botID]++
	joiningCancels := make([]context.CancelFunc, 0, len(m.joiningCancels[botID]))
	for _, cancel := range m.joiningCancels[botID] {
		if cancel != nil {
			joiningCancels = append(joiningCancels, cancel)
		}
	}
	sessions := make([]*activeSession, 0, len(m.activeByBot[botID]))
	for _, sess := range m.activeByBot[botID] {
		sessions = append(sessions, sess)
	}
	m.mu.Unlock()
	for _, cancel := range joiningCancels {
		cancel()
	}
	for _, sess := range sessions {
		if sess == nil {
			continue
		}
		sess.persistMu.Lock()
		sess.mu.Lock()
		if !sess.finalized {
			sess.detached = true
		}
		sess.mu.Unlock()
		sess.persistMu.Unlock()
		sess.cancel()
		sess.closeBusArbiter()
	}
}

// SetBotIdentity records a bot's Feishu open_id and app_name for self-echo
// suppression and mention/wake-word fallback matching.
func (m *Manager) SetBotIdentity(botID, openID, appName string) {
	botID = strings.TrimSpace(botID)
	openID = strings.TrimSpace(openID)
	appName = strings.TrimSpace(appName)
	if botID == "" {
		return
	}
	m.mu.Lock()
	id := m.botIdentities[botID]
	if openID != "" {
		id.openID = openID
	}
	if appName != "" {
		id.appName = appName
	}
	m.botIdentities[botID] = id
	var sessions []*activeSession
	for _, sess := range m.activeByBot[botID] {
		sessions = append(sessions, sess)
	}
	m.mu.Unlock()

	for _, sess := range sessions {
		if sess == nil {
			continue
		}
		sess.mu.Lock()
		if openID != "" {
			sess.botOpenID = openID
			if sess.participants != nil {
				for name, pid := range sess.participants.byName {
					if strings.EqualFold(pid, openID) {
						delete(sess.participants.byName, name)
					}
				}
			}
		}
		if appName != "" {
			sess.botAppName = appName
		}
		sess.mu.Unlock()
	}
}

// MatchesTitle reports whether a meeting title matches cfg's include/exclude keyword rules.
func MatchesTitle(cfg store.MeetingConfig, title string) bool {
	lower := strings.ToLower(strings.TrimSpace(title))
	for _, ex := range cfg.ExcludeKeywords {
		if kw := strings.ToLower(strings.TrimSpace(ex)); kw != "" && strings.Contains(lower, kw) {
			return false
		}
	}
	if len(cfg.TitleKeywords) == 0 {
		return true
	}
	for _, inc := range cfg.TitleKeywords {
		if kw := strings.ToLower(strings.TrimSpace(inc)); kw != "" && strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

// JoinOptions carries optional per-meeting overrides when joining a live meeting.
type JoinOptions struct {
	SummaryChatID string
	// CalendarEventID is the calendar instance that triggered an auto-join. It is
	// persisted on the meeting record so a later scan after restart can tell the
	// same instance apart from the next occurrence of a recurring meeting. Manual
	// joins leave it empty and are never blocked by calendar dedup.
	CalendarEventID string
	// CalendarStartAt is the calendar instance start time (occurrence identity).
	CalendarStartAt time.Time
}

// JoinByInvite handles vc.bot.meeting_invited_v1 for one bot (owner-only when OwnerOpenID is set).
func (m *Manager) JoinByInvite(ctx context.Context, bot store.BotConfig, client *feishu.Client, ev feishu.MeetingInvitedEvent) (store.MeetingRecord, error) {
	if !bot.Meeting.AcceptInvites {
		return store.MeetingRecord{}, fmt.Errorf("bot %q has meeting invites disabled", bot.ID)
	}
	if owner := strings.TrimSpace(bot.OwnerOpenID); owner != "" && strings.TrimSpace(ev.Inviter.OpenID) != owner {
		return store.MeetingRecord{}, fmt.Errorf("meeting invite ignored: inviter %q is not owner", ev.Inviter.OpenID)
	}
	return m.join(ctx, bot, client, ev.CallID, feishu.ExtractMeetingNo(ev.MeetingNo), "", ev.Topic, ev.MeetingID, ev.InviterName, ev.Inviter.OpenID, "", "", time.Time{})
}

// JoinByNumber joins a live meeting by 9-digit meeting number (manual MCP tool or calendar auto-join).
func (m *Manager) JoinByNumber(ctx context.Context, bot store.BotConfig, client *feishu.Client, meetingNo, password, topic string) (store.MeetingRecord, error) {
	return m.JoinByNumberWithOptions(ctx, bot, client, meetingNo, password, topic, JoinOptions{})
}

// JoinByNumberWithOptions joins a live meeting by 9-digit meeting number with optional per-meeting overrides.
func (m *Manager) JoinByNumberWithOptions(ctx context.Context, bot store.BotConfig, client *feishu.Client, meetingNo, password, topic string, opts JoinOptions) (store.MeetingRecord, error) {
	no := feishu.ExtractMeetingNo(meetingNo)
	if no == "" {
		return store.MeetingRecord{}, &feishu.RequestNotSent{Err: fmt.Errorf("invalid Feishu meeting number %q (expected 9 digits)", meetingNo)}
	}
	summaryChatID := strings.TrimSpace(opts.SummaryChatID)
	if summaryChatID != "" && !feishu.ValidChatID(summaryChatID) {
		return store.MeetingRecord{}, &feishu.RequestNotSent{Err: fmt.Errorf("invalid Feishu summary_chat_id %q (expected oc_...)", opts.SummaryChatID)}
	}
	return m.join(ctx, bot, client, "", no, password, topic, "", "", "", summaryChatID, strings.TrimSpace(opts.CalendarEventID), opts.CalendarStartAt)
}

func (m *Manager) join(ctx context.Context, bot store.BotConfig, client *feishu.Client, callID, meetingNo, password, topic, hintMeetingID, inviterName, inviterOpenID, summaryChatID, calendarEventID string, calendarStartAt time.Time) (store.MeetingRecord, error) {
	summaryChatID = strings.TrimSpace(summaryChatID)
	if summaryChatID != "" && !feishu.ValidChatID(summaryChatID) {
		return store.MeetingRecord{}, &feishu.RequestNotSent{Err: fmt.Errorf("invalid Feishu summary_chat_id %q (expected oc_...)", summaryChatID)}
	}
	lockKey := strings.TrimSpace(meetingNo)
	if lockKey == "" {
		lockKey = strings.TrimSpace(hintMeetingID)
	}
	botJoinKey := lockKey
	if botJoinKey == "" {
		if cid := strings.TrimSpace(callID); cid != "" {
			botJoinKey = "call:" + cid
		} else {
			botJoinKey = "anon:" + store.NewID("jk")
		}
	}

	joinCtx, cancelJoin := context.WithCancel(ctx)
	defer cancelJoin()

	var joinGeneration uint64
	m.mu.Lock()
	if lockKey != "" {
		if holder := m.activeByMeeting[lockKey]; holder != nil {
			m.mu.Unlock()
			if summaryChatID != "" {
				m.backfillSessionSummaryChatID(holder, summaryChatID)
			}
			rec := holder.recordSnapshot()
			if holder.bot.ID == bot.ID {
				return rec, &feishu.RequestNotSent{Err: fmt.Errorf("bot %q is already attending meeting %s", bot.ID, rec.MeetingID)}
			}
			return rec, &feishu.RequestNotSent{Err: fmt.Errorf("meeting %s is already attended by bot %q (single-bot arbitration)", lockKey, holder.bot.ID)}
		}
		if holderBot, joining := m.joiningByMeeting[lockKey]; joining {
			if summaryChatID != "" {
				m.recordJoiningSummaryChatLocked(lockKey, summaryChatID)
			}
			m.mu.Unlock()
			if holderBot == bot.ID {
				return store.MeetingRecord{}, &feishu.RequestNotSent{Err: fmt.Errorf("bot %q is already joining meeting %s", bot.ID, lockKey)}
			}
			return store.MeetingRecord{}, &feishu.RequestNotSent{Err: fmt.Errorf("meeting %s is already being joined by bot %q (single-bot arbitration)", lockKey, holderBot)}
		}
	}
	if _, alreadyJoining := m.joiningByBot[bot.ID][botJoinKey]; alreadyJoining {
		if summaryChatID != "" && lockKey != "" {
			m.recordJoiningSummaryChatLocked(lockKey, summaryChatID)
		}
		m.mu.Unlock()
		return store.MeetingRecord{}, &feishu.RequestNotSent{Err: fmt.Errorf("bot %q is already joining meeting %s", bot.ID, botJoinKey)}
	}
	joinGeneration = m.botStopGeneration[bot.ID]
	m.addBotJoiningLocked(bot.ID, botJoinKey)
	m.setBotJoiningCancelLocked(bot.ID, botJoinKey, cancelJoin)
	if lockKey != "" {
		m.joiningByMeeting[lockKey] = bot.ID
		if summaryChatID != "" {
			m.joiningSummaryChat[lockKey] = summaryChatID
		} else {
			delete(m.joiningSummaryChat, lockKey)
		}
	}
	id := m.botIdentities[bot.ID]
	m.mu.Unlock()

	releaseReservation := func() {
		m.mu.Lock()
		m.removeBotJoiningLocked(bot.ID, botJoinKey)
		if lockKey != "" && m.joiningByMeeting[lockKey] == bot.ID {
			delete(m.joiningByMeeting, lockKey)
			delete(m.joiningSummaryChat, lockKey)
		}
		m.mu.Unlock()
	}

	meetingID, err := client.BotJoinMeeting(joinCtx, callID, meetingNo, password)
	rec := store.MeetingRecord{
		ID:              store.NewID("mt"),
		BotID:           bot.ID,
		MeetingID:       meetingID,
		MeetingNo:       meetingNo,
		CalendarEventID: calendarEventID,
		CalendarStartAt: calendarStartAt,
		Topic:           topic,
		SummaryChatID:   summaryChatID,
		JoinedAt:        m.now().UTC(),
	}
	if err != nil {
		releaseReservation()
		m.mu.Lock()
		stopped := m.botStopGeneration[bot.ID] != joinGeneration
		m.mu.Unlock()
		if stopped {
			return store.MeetingRecord{}, fmt.Errorf("bot %q was stopped while joining meeting %s: %w", bot.ID, meetingNo, err)
		}
		rec.Status = "failed"
		rec.Error = err.Error()
		rec.EndedAt = m.now().UTC()
		_ = m.store.SaveMeeting(rec)
		return rec, err
	}

	rec.Status = "active"
	if !hasCalendarIdentity(rec) {
		m.matchCalendar(&rec)
	}

	participants := newParticipantDirectory()
	participants.record(inviterName, inviterOpenID, id.openID)

	sctx, cancel := context.WithCancel(context.Background())
	sess := &activeSession{
		record:           rec,
		ctx:              sctx,
		cancel:           cancel,
		client:           client,
		bot:              bot,
		meetingNo:        meetingNo,
		botOpenID:        id.openID,
		botAppName:       id.appName,
		participants:     participants,
		seenEventIDs:     map[string]time.Time{},
		seenFingerprints: map[string]fingerprintRecord{},
		lastSavedAt:      rec.JoinedAt,
		wakeCh:           make(chan struct{}, 1),
		finalizeDone:     make(chan struct{}),
	}

	sess.bus = newMeetingEventBus(m, sess)
	sess.bus.applyConfiguredRoles(bot.Meeting.Roles)
	sess.arbiter = newEgressArbiter(m, sess)

	greeting := strings.TrimSpace(bot.Meeting.Greeting)
	if greeting != "" {
		// Record greeting before sending so push/poll echo can never wake the bot.
		sess.recordSentEcho(greeting, m.now())
	}

	m.mu.Lock()
	m.removeBotJoiningLocked(bot.ID, botJoinKey)
	if lockKey != "" && m.joiningByMeeting[lockKey] == bot.ID {
		if pendingChatID := strings.TrimSpace(m.joiningSummaryChat[lockKey]); rec.SummaryChatID == "" && feishu.ValidChatID(pendingChatID) {
			rec.SummaryChatID = pendingChatID
			sess.record.SummaryChatID = pendingChatID
		}
		delete(m.joiningByMeeting, lockKey)
		delete(m.joiningSummaryChat, lockKey)
	}
	if m.botStopGeneration[bot.ID] != joinGeneration {
		m.mu.Unlock()
		cancel()
		sess.closeBusArbiter()
		return store.MeetingRecord{}, fmt.Errorf("bot %q was stopped while joining meeting %s", bot.ID, meetingNo)
	}
	// Guard against call_id-only invites (where lockKey was empty) or different keys resolving
	// to a meeting_id that is already owned by an active session.
	if existing := m.activeByMeeting[meetingID]; existing != nil {
		pendingChatID := rec.SummaryChatID
		m.mu.Unlock()
		cancel()
		sess.closeBusArbiter()
		if pendingChatID != "" {
			m.backfillSessionSummaryChatID(existing, pendingChatID)
		}
		existingRec := existing.recordSnapshot()
		if existing.bot.ID == bot.ID {
			return existingRec, fmt.Errorf("bot %q is already attending meeting %s", bot.ID, existingRec.MeetingID)
		}
		return existingRec, fmt.Errorf("meeting %s is already attended by bot %q (single-bot arbitration)", meetingID, existing.bot.ID)
	}
	m.addActiveSessionLocked(sess)
	m.mu.Unlock()

	botStopped := func() bool {
		m.mu.Lock()
		generationChanged := m.botStopGeneration[bot.ID] != joinGeneration
		m.mu.Unlock()
		if generationChanged {
			return true
		}
		sess.mu.Lock()
		stopped := sess.detached || sess.finalized
		sess.mu.Unlock()
		return stopped
	}
	abandonStopped := func() (store.MeetingRecord, error) {
		cancel()
		sess.closeBusArbiter()
		m.mu.Lock()
		m.removeActiveSessionLocked(sess)
		m.mu.Unlock()
		return store.MeetingRecord{}, fmt.Errorf("bot %q was stopped while joining meeting %s", bot.ID, meetingNo)
	}

	// Persist under sess.persistMu after publishing to activeByMeeting so any concurrent
	// post-publish SummaryChatID backfill is strictly serialized and never clobbered.
	sess.persistMu.Lock()
	sess.mu.Lock()
	detached := sess.detached || sess.finalized
	sess.mu.Unlock()
	m.mu.Lock()
	generationChanged := m.botStopGeneration[bot.ID] != joinGeneration
	m.mu.Unlock()
	if !detached && !generationChanged {
		persistedRec := sess.recordSnapshot()
		if m.store != nil {
			_ = m.store.SaveMeeting(persistedRec)
		}
		rec = persistedRec
	}
	sess.persistMu.Unlock()
	if detached || generationChanged {
		return abandonStopped()
	}

	if botStopped() {
		return abandonStopped()
	}
	if greeting != "" && sctx.Err() == nil {
		_ = m.sendMeetingMessage(sctx, sess, greeting, "greet-"+rec.ID)
	}
	if botStopped() {
		return abandonStopped()
	}

	go m.watchLoop(sctx, m.currentShutdownContext(), sess, maxMeetingDuration, false)
	return rec, nil
}

// backfillSummaryChatID idempotently populates SummaryChatID on an active or in-flight
// meeting session if it did not previously have one, and persists active records.
func (m *Manager) backfillSummaryChatID(meetingKey, summaryChatID string) {
	summaryChatID = strings.TrimSpace(summaryChatID)
	if meetingKey == "" || !feishu.ValidChatID(summaryChatID) {
		return
	}
	m.mu.Lock()
	sess := m.activeByMeeting[meetingKey]
	if sess == nil {
		if _, joining := m.joiningByMeeting[meetingKey]; joining {
			m.recordJoiningSummaryChatLocked(meetingKey, summaryChatID)
		}
		m.mu.Unlock()
		return
	}
	m.mu.Unlock()
	m.backfillSessionSummaryChatID(sess, summaryChatID)
}

func (m *Manager) recordJoiningSummaryChatLocked(meetingKey, summaryChatID string) {
	if meetingKey == "" || !feishu.ValidChatID(summaryChatID) {
		return
	}
	if strings.TrimSpace(m.joiningSummaryChat[meetingKey]) == "" {
		m.joiningSummaryChat[meetingKey] = summaryChatID
	}
}

func (m *Manager) backfillSessionSummaryChatID(sess *activeSession, summaryChatID string) {
	summaryChatID = strings.TrimSpace(summaryChatID)
	if sess == nil || !feishu.ValidChatID(summaryChatID) {
		return
	}
	sess.persistMu.Lock()
	defer sess.persistMu.Unlock()

	var (
		shouldSave bool
		recCopy    store.MeetingRecord
	)
	sess.mu.Lock()
	if !sess.finalized && !sess.detached && strings.TrimSpace(sess.record.SummaryChatID) == "" {
		sess.record.SummaryChatID = summaryChatID
		recCopy = sess.record
		shouldSave = true
	}
	sess.mu.Unlock()

	if shouldSave && m.store != nil {
		if err := m.store.SaveMeeting(recCopy); err != nil {
			m.logf("feishu-bots [%s]: persist backfilled summary_chat_id for meeting %s failed: %v", sess.bot.ID, recCopy.ID, err)
		}
	}
}

// RecoverActiveMeetings scans persisted MeetingRecord entries stuck in status "active"
// after a hub or extension restart. For each record it reloads persisted transcript lines
// from disk, then either:
//   - converges expired (>= 24h), duplicate, or unavailable-bot records cleanly to "ended"
//     (attempting best-effort summary generation when transcript lines exist and summary is empty), or
//   - re-registers in-window sessions with an available bot client and resumes watchLoop
//     from the persisted PollPageToken for the remaining meeting deadline.
//
// Returns the number of live sessions resumed.
func (m *Manager) RecoverActiveMeetings(
	ctx context.Context,
	bots []store.BotConfig,
	clientOf func(store.BotConfig) *feishu.Client,
) int {
	if m.store == nil {
		return 0
	}
	if ctx == nil {
		ctx = m.currentShutdownContext()
	} else {
		m.mu.Lock()
		if m.shutdownCtx == nil {
			m.shutdownCtx = ctx
		}
		m.mu.Unlock()
	}
	if ctx.Err() != nil {
		return 0
	}

	m.beginRecovery()
	defer m.endRecovery()

	botByID := make(map[string]store.BotConfig, len(bots))
	for _, b := range bots {
		botByID[b.ID] = b
	}

	now := m.now().UTC()
	records := m.store.ListMeetings("") // newest first
	resumed := 0
	var pendingLeaves []func()

	for _, rec := range records {
		if ctx.Err() != nil {
			return resumed
		}
		if rec.Status != "active" {
			continue
		}

		// Reload persisted transcript entries first so neither resumed nor converged meetings lose lines.
		var persisted []store.TranscriptEntry
		if loaded, err := m.store.LoadAllMeetingTranscript(rec.ID); err != nil {
			m.logf("feishu-bots [%s]: load persisted transcript for meeting %s (%s) failed: %v", rec.BotID, rec.ID, rec.MeetingID, err)
		} else {
			persisted = loaded
		}
		entries := make([]transcriptEntry, 0, len(persisted))
		for _, e := range persisted {
			speakerOpenID := strings.TrimSpace(e.SpeakerOpenID)
			if !feishu.ValidOpenID(speakerOpenID) {
				speakerOpenID = ""
			}
			var mentions []store.TranscriptMention
			for _, mt := range e.Mentions {
				name := strings.TrimSpace(mt.Name)
				oid := strings.TrimSpace(mt.OpenID)
				if name != "" && feishu.ValidOpenID(oid) {
					mentions = append(mentions, store.TranscriptMention{Name: name, OpenID: oid})
				}
			}
			entries = append(entries, transcriptEntry{
				Speaker:       e.Speaker,
				SpeakerOpenID: speakerOpenID,
				Mentions:      mentions,
				Text:          e.Text,
				IsChat:        e.IsChat,
				At:            e.At,
			})
		}
		if len(entries) > rec.LinesCount {
			rec.LinesCount = len(entries)
		}

		// Determine remaining time budget (max 24h from JoinedAt).
		var remaining time.Duration
		if !rec.JoinedAt.IsZero() {
			remaining = maxMeetingDuration - now.Sub(rec.JoinedAt)
		} else {
			// Legacy/corrupt record missing JoinedAt: converge rather than looping forever.
			remaining = 0
		}

		bot, hasBot := botByID[rec.BotID]
		var client *feishu.Client
		if hasBot && bot.Enabled && clientOf != nil && strings.TrimSpace(rec.MeetingID) != "" {
			client = clientOf(bot)
		}

		// An enabled bot whose credentials are still sealed (or quarantined by
		// a failed decrypt) keeps its active meeting record untouched, even
		// past the 24h budget: recovery must never finalize what it cannot join.
		// Deleted or explicitly disabled bots still converge below as before.
		if hasBot && bot.Enabled &&
			(store.IsSealed(bot.AppSecret) || m.store.BotSecretError(rec.BotID) != "") {
			continue
		}

		// An active row with an end reason was saved before the leave RPC.
		// Register surviving sessions first, regardless of snapshot order.
		if rec.EndConfirmed || rec.EndReason != "" {
			m.recordCalendarEnd(rec)
			pendingLeaves = append(pendingLeaves, func() {
				m.convergeStaleRecord(rec, bot, hasBot, client, entries, !rec.EndConfirmed, rec.EndReason)
			})
			continue
		}
		// A later manual rejoin can share a closed automatic occurrence.
		if hasCalendarIdentity(rec) && !rec.CalendarMatched {
			occ := occurrenceFromRecord(rec)
			if decision, ok := m.lookupAutoJoinRecord(occ); ok && (decision.Left || decision.DefinitiveEnd) {
				// Legacy ledgers did not distinguish local finalization from
				// a confirmed end. An idempotent leave is safe for either.
				reason := "recover_stale:confirmed_end"
				if decision.Left {
					reason = "manual_leave"
				}
				pendingLeaves = append(pendingLeaves, func() {
					m.convergeStaleRecord(rec, bot, hasBot, client, entries, true, reason)
				})
				continue
			}
			m.confirmJoinFromHistory(occ)
		}

		if remaining <= 0 || !hasBot || !bot.Enabled || client == nil {
			// Guard against disrupting a live session that already owns this record or meeting
			// (for example, an older expired record sharing a MeetingID with a newer resumed/live session,
			// or a freshly joined session captured in ListMeetings during async recovery).
			if m.isRecordOwnedByActiveSession(rec) {
				continue
			}
			leaveMeeting := remaining <= 0 && !m.isMeetingHeldByActiveOrJoining(rec.MeetingID, rec.MeetingNo)
			reason := "expired"
			endReason := "recover_stale:expired"
			if remaining > 0 {
				if !hasBot || !bot.Enabled {
					reason = "bot unavailable or disabled"
					endReason = "recover_stale:bot_unavailable"
				} else if strings.TrimSpace(rec.MeetingID) == "" {
					reason = "missing meeting_id"
					endReason = "recover_stale:missing_meeting_id"
				} else {
					reason = "bot credentials unavailable"
					endReason = "recover_stale:credentials_unavailable"
				}
			}
			m.logf("feishu-bots [%s]: converging stale active meeting %s (%s) to ended (%s, lines=%d)", rec.BotID, rec.ID, rec.MeetingID, reason, len(entries))
			m.convergeStaleRecord(rec, bot, hasBot, client, entries, leaveMeeting, endReason)
			continue
		}

		// Register in active maps with single-meeting mutual exclusion while allowing
		// the same bot to resume multiple distinct concurrent meetings (checking both
		// active and in-flight joining reservations for this meeting so recovery never
		// races a concurrent JoinByInvite/JoinByNumber). Because ListMeetings returns
		// newest first, any older duplicate active record for the same meeting is
		// converged to ended, while a session ALREADY running for this exact record.ID
		// is simply skipped.
		// Keep sess.ctx independent from the plugin lifecycle ctx: sess.cancel signals
		// explicit meeting termination (Leave / OnMeetingEnded), whereas ctx cancellation
		// detaches watchLoop without leaving or finalizing the meeting.
		sctx, cancel := context.WithCancel(context.Background())
		sess := &activeSession{
			record:                 rec,
			ctx:                    sctx,
			cancel:                 cancel,
			client:                 client,
			bot:                    bot,
			meetingNo:              rec.MeetingNo,
			transcript:             entries,
			participants:           newParticipantDirectory(),
			seenEventIDs:           map[string]time.Time{},
			seenFingerprints:       map[string]fingerprintRecord{},
			lastSavedLinesCount:    rec.LinesCount,
			lastSavedAt:            now,
			needsInitialStateFlush: true,
			loggedFirstActivity:    len(entries) > 0,
			hasPollError:           strings.HasPrefix(rec.Error, "poll: "),
			wakeCh:                 make(chan struct{}, 1),
			finalizeDone:           make(chan struct{}),
		}
		seedDedupFromPersisted(sess, persisted)

		m.mu.Lock()
		// Re-read under the manager lock: the snapshot above may be stale after
		// a normal end during transcript load or leave handling.
		fresh, found := m.reloadMeeting(rec.BotID, rec.ID)
		if !found || fresh.Status != "active" {
			m.mu.Unlock()
			cancel()
			continue
		}
		activeRecSess := m.activeByBot[bot.ID][rec.ID]
		activeMtIDSess := m.activeByMeeting[rec.MeetingID]
		var activeMtNoSess *activeSession
		if rec.MeetingNo != "" {
			activeMtNoSess = m.activeByMeeting[rec.MeetingNo]
		}
		sameRecordRunning := (activeRecSess != nil && activeRecSess.record.ID == rec.ID) ||
			(activeMtIDSess != nil && activeMtIDSess.record.ID == rec.ID) ||
			(activeMtNoSess != nil && activeMtNoSess.record.ID == rec.ID)

		_, mtIDJoining := m.joiningByMeeting[rec.MeetingID]
		mtNoJoining := false
		if rec.MeetingNo != "" {
			_, mtNoJoining = m.joiningByMeeting[rec.MeetingNo]
		}
		conflict := !sameRecordRunning && (activeMtIDSess != nil ||
			mtIDJoining ||
			(rec.MeetingNo != "" && (activeMtNoSess != nil || mtNoJoining)))
		if !sameRecordRunning && !conflict {
			if id, ok := m.botIdentities[bot.ID]; ok {
				sess.botOpenID = id.openID
				sess.botAppName = id.appName
			}
			sess.participants = buildDirectoryFromEntries(entries, sess.botOpenID)
			sess.bus = newMeetingEventBus(m, sess)
			sess.bus.applyConfiguredRoles(bot.Meeting.Roles)
			sess.arbiter = newEgressArbiter(m, sess)
			m.addActiveSessionLocked(sess)
		}
		m.mu.Unlock()

		if sameRecordRunning {
			cancel()
			continue
		}

		if conflict {
			cancel()
			m.logf("feishu-bots [%s]: converging duplicate active meeting %s (%s) to ended", rec.BotID, rec.ID, rec.MeetingID)
			m.convergeStaleRecord(rec, bot, hasBot, client, entries, false, "recover_stale:duplicate")
			continue
		}

		m.logf("feishu-bots [%s]: recovered active meeting %s (meeting_id=%s, lines=%d, remaining=%s)",
			bot.ID, rec.ID, rec.MeetingID, len(entries), remaining.Round(time.Second))
		resumed++
		go m.watchLoop(sctx, ctx, sess, remaining, true)
	}
	for _, finish := range pendingLeaves {
		finish()
	}
	return resumed
}

func seedDedupFromPersisted(sess *activeSession, persisted []store.TranscriptEntry) {
	if len(persisted) == 0 {
		return
	}
	// Seed event_ids and fingerprints from persisted entries (bounded to newest maxDedupEntries)
	// so resumed polling does not re-ingest already-persisted lines.
	start := 0
	if len(persisted) > maxDedupEntries {
		start = len(persisted) - maxDedupEntries
	}
	for _, e := range persisted[start:] {
		if id := strings.TrimSpace(e.EventID); id != "" {
			sess.seenEventIDs[id] = e.At
		}
		fp := activityFingerprint(e.Speaker, e.Text, e.IsChat)
		sess.seenFingerprints[fp] = fingerprintRecord{
			at:         e.At,
			source:     "persisted",
			hadEventID: strings.TrimSpace(e.EventID) != "",
		}
	}
}

func (m *Manager) isRecordOwnedByActiveSession(rec store.MeetingRecord) bool {
	if rec.ID == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.activeByBot[rec.BotID][rec.ID]; s != nil && s.record.ID == rec.ID {
		return true
	}
	if rec.MeetingID != "" {
		if s := m.activeByMeeting[rec.MeetingID]; s != nil && s.record.ID == rec.ID {
			return true
		}
	}
	if rec.MeetingNo != "" {
		if s := m.activeByMeeting[rec.MeetingNo]; s != nil && s.record.ID == rec.ID {
			return true
		}
	}
	return false
}

func (m *Manager) isMeetingHeldByActiveOrJoining(meetingID, meetingNo string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.meetingHeldLocked(meetingID, meetingNo)
}

func (m *Manager) meetingHeldLocked(meetingID, meetingNo string) bool {
	if meetingID != "" {
		if m.activeByMeeting[meetingID] != nil {
			return true
		}
		if _, joining := m.joiningByMeeting[meetingID]; joining {
			return true
		}
	}
	if meetingNo != "" {
		if m.activeByMeeting[meetingNo] != nil {
			return true
		}
		if _, joining := m.joiningByMeeting[meetingNo]; joining {
			return true
		}
	}
	return false
}

// Fence both identifiers through the RPC so a concurrent join cannot
// acquire this meeting between the ownership check and a retry.
func (m *Manager) leaveDuringRecovery(rec store.MeetingRecord, client *feishu.Client) {
	m.mu.Lock()
	if m.meetingHeldLocked(rec.MeetingID, rec.MeetingNo) {
		m.mu.Unlock()
		return
	}
	m.joiningByMeeting[rec.MeetingID] = rec.BotID
	if rec.MeetingNo != "" {
		m.joiningByMeeting[rec.MeetingNo] = rec.BotID
	}
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.joiningByMeeting, rec.MeetingID)
		delete(m.joiningByMeeting, rec.MeetingNo)
		m.mu.Unlock()
	}()
	if fresh, ok := m.reloadMeeting(rec.BotID, rec.ID); !ok || fresh.Status != "active" {
		return
	}
	m.leaveWithRetry(client, rec)
}

func (m *Manager) leaveWithRetry(client *feishu.Client, rec store.MeetingRecord) {
	const attempts = 3
	for attempt := 1; attempt <= attempts; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := client.BotLeaveMeeting(ctx, rec.MeetingID)
		cancel()
		if err == nil || isMeetingEndedError(err) {
			return
		}
		m.logf("feishu-bots [%s]: leave meeting %s attempt %d failed: %v", rec.BotID, rec.MeetingID, attempt, err)
	}
}

func (m *Manager) convergeStaleRecord(rec store.MeetingRecord, bot store.BotConfig, hasBot bool, client *feishu.Client, entries []transcriptEntry, leaveMeeting bool, endReason string) {
	if m.isRecordOwnedByActiveSession(rec) {
		return
	}
	// The snapshot may have ended normally while recovery was loading
	// transcripts or waiting on a leave request; never overwrite that final
	// record with stale summary/end reason.
	if m.reloadMeeting != nil {
		if fresh, found := m.reloadMeeting(rec.BotID, rec.ID); !found || fresh.Status != "active" {
			return
		}
	}
	if leaveMeeting && client != nil && strings.TrimSpace(rec.MeetingID) != "" {
		m.leaveDuringRecovery(rec, client)
	}

	lines := formatTranscriptLines(entries)
	rec.Status = "ended"
	if sanitized := sanitizeEndReason(endReason); sanitized != "" {
		rec.EndReason = sanitized
	} else if rec.EndReason == "" {
		rec.EndReason = "recover_stale:unknown"
	}
	if rec.EndedAt.IsZero() {
		rec.EndedAt = m.now().UTC()
	}
	if len(lines) > rec.LinesCount {
		rec.LinesCount = len(lines)
	}
	if len(lines) > 0 && strings.TrimSpace(rec.Summary) == "" && m.hub != nil && m.hub.Ready() {
		if !hasBot {
			bot = store.BotConfig{ID: rec.BotID, Name: rec.BotID}
		}
		m.mu.Lock()
		botOpenID := m.botIdentities[rec.BotID].openID
		m.mu.Unlock()
		participants := buildDirectoryFromEntries(entries, botOpenID)
		if sum, err := m.generateAndDeliverSummary(rec, bot, client, lines, participants, botOpenID); err != nil {
			safeErr := proactive.SanitizeOutbound(err.Error())
			m.logf("feishu-bots [%s]: stale meeting %s summary recovery failed: %s", rec.BotID, rec.ID, safeErr)
			rec.Error = truncateError("summary: " + safeErr)
		} else if sum != "" {
			rec.Summary = sum
			if strings.HasPrefix(rec.Error, "poll: ") || strings.HasPrefix(rec.Error, "summary: ") {
				rec.Error = ""
			}
		}
	}
	// Revalidate ownership right before persisting so an async concurrent join for this record
	// can never be overwritten with status "ended".
	if m.isRecordOwnedByActiveSession(rec) {
		return
	}
	if err := m.store.SaveMeeting(rec); err != nil {
		m.logf("feishu-bots [%s]: save converged meeting %s failed: %v", rec.BotID, rec.ID, err)
	}
}

// OnMeetingActivity ingests a real-time vc.bot.meeting_activity_v1 push event into
// the matching active meeting session (sharing deduplication with polling fallback).
func (m *Manager) OnMeetingActivity(botID, botOpenID, botAppName string, ev feishu.MeetingActivityEvent) {
	if botID != "" && (botOpenID != "" || botAppName != "") {
		m.SetBotIdentity(botID, botOpenID, botAppName)
	}
	meetingID := strings.TrimSpace(ev.MeetingID)
	if meetingID == "" {
		return
	}
	m.mu.Lock()
	sess := m.activeByMeeting[meetingID]
	if sess == nil {
		if no := feishu.ExtractMeetingNo(meetingID); no != "" {
			sess = m.activeByMeeting[no]
		}
	}
	validLease := sess != nil && m.leaseValidLocked(sess, sess.leaseGen)
	m.mu.Unlock()
	if sess == nil || !validLease {
		return
	}
	if botID != "" && sess.bot.ID != botID {
		return
	}
	if ev.Source == "" {
		ev.Source = "push"
	}
	m.ingestActivity(sess, ev)
}

// OnMeetingActivityLease ingests a lease-tagged push activity. A stale generation
// (old bot or pre-handover session) is fenced and rejected without touching state.
func (m *Manager) OnMeetingActivityLease(token LeaseToken, ev feishu.MeetingActivityEvent) bool {
	m.mu.Lock()
	sess := m.sessionForTokenLocked(token)
	valid := sess != nil && m.tokenMatchesLocked(token, sess)
	m.mu.Unlock()
	if !valid {
		return false
	}
	if ev.Source == "" {
		ev.Source = "push"
	}
	m.ingestActivity(sess, ev)
	return true
}

// LeaseToken returns the generation-fenced lease identity currently held by botID
// for meetingID (meeting_id, meeting_no or record ID).
func (m *Manager) LeaseToken(botID, meetingID string) (LeaseToken, bool) {
	botID = strings.TrimSpace(botID)
	meetingID = strings.TrimSpace(meetingID)
	m.mu.Lock()
	defer m.mu.Unlock()
	var sess *activeSession
	if meetingID != "" {
		sess = m.lookupSessionLocked(botID, meetingID)
	} else if botID != "" {
		if botSessions := m.activeByBot[botID]; len(botSessions) == 1 {
			for _, candidate := range botSessions {
				sess = candidate
			}
		}
	}
	if sess == nil || (botID != "" && sess.bot.ID != botID) || !m.leaseValidLocked(sess, sess.leaseGen) {
		return LeaseToken{}, false
	}
	return LeaseToken{
		BotID:      sess.bot.ID,
		MeetingID:  sess.record.MeetingID,
		MeetingNo:  sess.meetingNo,
		Generation: sess.leaseGen,
	}, true
}

func (m *Manager) lookupSessionLocked(botID, meetingID string) *activeSession {
	if meetingID == "" {
		return nil
	}
	sess := m.activeByMeeting[meetingID]
	if sess == nil {
		if no := feishu.ExtractMeetingNo(meetingID); no != "" {
			sess = m.activeByMeeting[no]
		}
	}
	if sess == nil && botID != "" {
		sess = m.activeByBot[botID][meetingID]
	}
	if sess == nil {
		for _, botSessions := range m.activeByBot {
			if candidate := botSessions[meetingID]; candidate != nil {
				sess = candidate
				break
			}
		}
	}
	return sess
}

func (m *Manager) leaseValidLocked(sess *activeSession, gen uint64) bool {
	if sess == nil || gen == 0 || sess.leaseGen != gen {
		return false
	}
	keys := meetingLeaseKeys(sess.record.MeetingID, sess.meetingNo)
	if len(keys) == 0 {
		return false
	}
	for _, key := range keys {
		if m.leaseByMeeting[key] != gen || m.activeByMeeting[key] != sess {
			return false
		}
	}
	return m.activeByBot[sess.bot.ID][sess.record.ID] == sess
}

func (m *Manager) sessionForTokenLocked(token LeaseToken) *activeSession {
	var sess *activeSession
	if token.MeetingID != "" {
		sess = m.activeByMeeting[token.MeetingID]
	}
	if sess == nil && token.MeetingNo != "" {
		sess = m.activeByMeeting[token.MeetingNo]
	}
	if sess == nil && token.BotID != "" {
		for _, candidate := range m.activeByBot[token.BotID] {
			if candidate == nil {
				continue
			}
			if token.MeetingID != "" && candidate.record.MeetingID == token.MeetingID {
				sess = candidate
				break
			}
			if token.MeetingNo != "" && candidate.meetingNo == token.MeetingNo {
				sess = candidate
				break
			}
		}
	}
	return sess
}

func (m *Manager) tokenMatchesLocked(token LeaseToken, sess *activeSession) bool {
	if sess == nil || token.Generation == 0 || sess.leaseGen != token.Generation {
		return false
	}
	if token.BotID != "" && sess.bot.ID != token.BotID {
		return false
	}
	if token.MeetingID != "" && sess.record.MeetingID != token.MeetingID {
		return false
	}
	if token.MeetingNo != "" && sess.meetingNo != token.MeetingNo {
		return false
	}
	return m.leaseValidLocked(sess, token.Generation)
}

// OnMeetingEndedForBot handles vc.bot.meeting_ended_v1 for the bot that received
// the push event. It enters EndingConfirming and triggers the authoritative poll
// recheck; it never cancels the session directly.
func (m *Manager) OnMeetingEndedForBot(botID, meetingID string) bool {
	token, ok := m.LeaseToken(botID, meetingID)
	if !ok {
		return false
	}
	return m.OnMeetingEndedLease(token)
}

// OnMeetingEnded is the bot-agnostic entry kept for direct callers and tests.
func (m *Manager) OnMeetingEnded(meetingID string) {
	_ = m.OnMeetingEndedForBot("", meetingID)
}

// OnMeetingEndedLease handles a generation-fenced meeting_ended push signal.
// Stale generations are rejected; accepted signals enter EndingConfirming and wake
// watchLoop for authoritative poll confirmation.
func (m *Manager) OnMeetingEndedLease(token LeaseToken) bool {
	m.mu.Lock()
	sess := m.sessionForTokenLocked(token)
	valid := sess != nil && m.tokenMatchesLocked(token, sess)
	m.mu.Unlock()
	if !valid {
		return false
	}
	return sess.requestEnding("push", "event:vc.bot.meeting_ended_v1")
}

var errStaleMeetingLease = errors.New("stale meeting lease generation")

// LeaveLease stops a bot's active meeting session bound to a lease generation.
// The single finalization path performs BotLeaveMeeting and summary delivery at
// most once; a stale generation is rejected with errStaleMeetingLease.
func (m *Manager) LeaveLease(ctx context.Context, token LeaseToken) error {
	if ctx == nil {
		ctx = context.Background()
	}
	m.mu.Lock()
	sess := m.sessionForTokenLocked(token)
	valid := sess != nil && m.tokenMatchesLocked(token, sess)
	m.mu.Unlock()
	if !valid {
		return errStaleMeetingLease
	}
	// Serialize with detach/finalize and recheck the lease after waiting.
	// Never hold the manager lock during disk I/O or while awaiting the watcher.
	sess.persistMu.Lock()
	m.mu.Lock()
	valid = m.tokenMatchesLocked(token, sess)
	m.mu.Unlock()
	sess.mu.Lock()
	done := sess.finalized || sess.detached
	rec := sess.record
	sess.mu.Unlock()
	if !valid || done {
		sess.persistMu.Unlock()
		return errStaleMeetingLease
	}
	if hasCalendarIdentity(rec) && !rec.CalendarMatched {
		if err := m.markLeftIntent(occurrenceFromRecord(rec)); err != nil {
			sess.persistMu.Unlock()
			return fmt.Errorf("persist calendar leave intent: %w", err)
		}
	} else if m.store != nil {
		// Manual sessions may share a ledger entry with an earlier session.
		// Persist the intent on this exact record for recovery.
		rec.EndReason = "manual_leave"
		if err := m.store.SaveMeeting(rec); err != nil {
			sess.persistMu.Unlock()
			return fmt.Errorf("persist meeting leave intent: %w", err)
		}
		sess.mu.Lock()
		sess.record.EndReason = rec.EndReason
		sess.mu.Unlock()
	}
	sess.setEndReason("manual_leave")
	sess.cancel()
	sess.persistMu.Unlock()
	if sess.finalizeDone != nil {
		select {
		case <-sess.finalizeDone:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// Leave stops a bot's active meeting session and triggers the single authoritative
// finalization path (BotLeaveMeeting + summary at most once).
// meetingID may be a Feishu meeting_id, a 9-digit meeting_no, or a persisted record ID (mt_...).
// When meetingID is omitted: if the bot is attending exactly one active meeting, it leaves that meeting;
// if the bot is attending two or more active meetings, Leave returns an error asking the caller to
// specify leave_meeting_id so another live meeting is never left by mistake.
func (m *Manager) Leave(ctx context.Context, botID, meetingID string) error {
	botID = strings.TrimSpace(botID)
	meetingID = strings.TrimSpace(meetingID)
	m.mu.Lock()
	var sess *activeSession
	if meetingID != "" {
		sess = m.lookupSessionLocked(botID, meetingID)
	} else {
		botSessions := m.activeByBot[botID]
		if len(botSessions) > 1 {
			ids := make([]string, 0, len(botSessions))
			for _, candidate := range botSessions {
				if candidate.record.MeetingID != "" {
					ids = append(ids, candidate.record.MeetingID)
				} else {
					ids = append(ids, candidate.record.ID)
				}
			}
			sort.Strings(ids)
			m.mu.Unlock()
			return fmt.Errorf("bot %q is attending %d active meetings (%s); specify leave_meeting_id to leave a specific meeting", botID, len(ids), strings.Join(ids, ", "))
		}
		for _, candidate := range botSessions {
			sess = candidate
		}
	}
	if sess != nil && botID != "" && sess.bot.ID != botID {
		m.mu.Unlock()
		return fmt.Errorf("meeting %s is owned by bot %q, not %q", meetingID, sess.bot.ID, botID)
	}
	var token LeaseToken
	if sess != nil && m.leaseValidLocked(sess, sess.leaseGen) {
		token = LeaseToken{
			BotID:      sess.bot.ID,
			MeetingID:  sess.record.MeetingID,
			MeetingNo:  sess.meetingNo,
			Generation: sess.leaseGen,
		}
	}
	m.mu.Unlock()
	if sess == nil {
		return nil
	}
	if token.Generation == 0 {
		sess.mu.Lock()
		done := sess.finalized || sess.detached
		sess.mu.Unlock()
		if done {
			return nil
		}
		return errStaleMeetingLease
	}
	if err := m.LeaveLease(ctx, token); err != nil {
		if errors.Is(err, errStaleMeetingLease) {
			sess.mu.Lock()
			done := sess.finalized || sess.detached
			sess.mu.Unlock()
			if done {
				return nil
			}
		}
		return err
	}
	return nil
}

// ScanAutoJoin checks each auto-join-enabled bot's upcoming Feishu calendar meetings
// and joins any meeting starting within [-15m, +2m] that matches the bot's title rules.
func (m *Manager) ScanAutoJoin(ctx context.Context, bots []store.BotConfig, clientOf func(store.BotConfig) *feishu.Client) int {
	return m.ScanAutoJoinWithSummary(ctx, bots, clientOf).Joined
}

// ScanAutoJoinWithSummary runs calendar auto-join across all enabled bots, refreshing expiring
// OAuth user tokens when a refresher is configured, and returns structured diagnostics.
func (m *Manager) ScanAutoJoinWithSummary(ctx context.Context, bots []store.BotConfig, clientOf func(store.BotConfig) *feishu.Client) ScanSummary {
	now := m.now().UTC()
	from := now.Add(-15 * time.Minute)
	to := now.Add(3 * time.Minute)
	var summary ScanSummary

	m.mu.Lock()
	refresher := m.calendarRefresh
	m.mu.Unlock()

	for _, bot := range bots {
		if !bot.Enabled || !bot.Meeting.AutoJoin {
			continue
		}
		summary.EnabledAutoJoinBots++

		userToken := strings.TrimSpace(bot.Meeting.CalendarUserToken)
		refreshToken := strings.TrimSpace(bot.Meeting.CalendarRefreshToken)
		if userToken == "" && refreshToken == "" {
			summary.MissingAuthBots = append(summary.MissingAuthBots, bot.ID)
			m.recordBotScan(bot.ID, BotScanStatus{
				LastScanAt: now,
				Status:     "missing_auth",
				Detail:     "尚未授权飞书日历",
			})
			continue
		}
		if store.IsSealed(userToken) || store.IsSealed(refreshToken) || (m.store != nil && m.store.BotSecretError(bot.ID) != "") {
			summary.AuthErrorBots = append(summary.AuthErrorBots, bot.ID)
			m.recordBotScan(bot.ID, BotScanStatus{
				LastScanAt: now,
				Status:     "error",
				Detail:     "日历凭据已锁定，请检查加密密钥",
			})
			continue
		}

		// Refresh proactively when access token is missing or expiring within calendarRefreshLead.
		needsRefresh := refreshToken != "" && (userToken == "" || (!bot.Meeting.CalendarTokenExpiresAt.IsZero() && !bot.Meeting.CalendarTokenExpiresAt.After(now.Add(calendarRefreshLead))))
		if needsRefresh && refresher != nil {
			refreshedBot, ok := m.refreshCalendarToken(ctx, bot, refresher, now)
			if !ok {
				summary.AuthErrorBots = append(summary.AuthErrorBots, bot.ID)
				continue
			}
			bot = refreshedBot
			userToken = strings.TrimSpace(bot.Meeting.CalendarUserToken)
			summary.RefreshedBots++
		}
		if userToken == "" {
			summary.MissingAuthBots = append(summary.MissingAuthBots, bot.ID)
			m.recordBotScan(bot.ID, BotScanStatus{
				LastScanAt: now,
				Status:     "missing_auth",
				Detail:     "日历访问令牌缺失，请重新授权",
			})
			continue
		}

		client := clientOf(bot)
		if client == nil {
			m.recordBotScan(bot.ID, BotScanStatus{
				LastScanAt: now,
				Status:     "error",
				Detail:     "缺少应用凭据，无法创建飞书客户端",
			})
			continue
		}

		summary.ScannedBots++
		calID, err := client.PrimaryCalendarIDAsUser(ctx, userToken)
		if err != nil && !needsRefresh && refreshToken != "" && refresher != nil && m.isTokenRefused(err) {
			if refreshedBot, ok := m.refreshCalendarToken(ctx, bot, refresher, now); ok {
				bot = refreshedBot
				userToken = strings.TrimSpace(bot.Meeting.CalendarUserToken)
				summary.RefreshedBots++
				calID, err = client.PrimaryCalendarIDAsUser(ctx, userToken)
			} else {
				summary.AuthErrorBots = append(summary.AuthErrorBots, bot.ID)
				continue
			}
		}
		if err != nil {
			m.logf("feishu-bots [%s]: calendar primary error: %v", bot.ID, err)
			summary.AuthErrorBots = append(summary.AuthErrorBots, bot.ID)
			m.recordBotScan(bot.ID, BotScanStatus{
				LastScanAt: now,
				Status:     "error",
				Detail:     "读取主日历失败：" + err.Error(),
			})
			continue
		}

		upcoming, err := client.UpcomingMeetingsAsUser(ctx, userToken, calID, from, to)
		if err != nil {
			m.logf("feishu-bots [%s]: calendar upcoming error: %v", bot.ID, err)
			summary.AuthErrorBots = append(summary.AuthErrorBots, bot.ID)
			m.recordBotScan(bot.ID, BotScanStatus{
				LastScanAt: now,
				Status:     "error",
				Detail:     "读取日历会议失败：" + err.Error(),
			})
			continue
		}

		m.mu.Lock()
		m.calendarMeetings[bot.ID] = upcoming
		m.mu.Unlock()

		// While startup recovery is registering persisted active sessions,
		// calendar scans must not race them into the same meeting. This never
		// blocks manual joins and is bounded by recoveryBlocksAutoJoin's timeout.
		if m.recoveryBlocksAutoJoin() {
			m.recordBotScan(bot.ID, BotScanStatus{
				LastScanAt: now,
				Status:     "recovery_in_progress",
				Detail:     "会议恢复进行中，本次跳过自动加入",
			})
			continue
		}

		botJoined := 0
		for _, mt := range upcoming {
			if !MatchesTitle(bot.Meeting, mt.Summary) {
				continue
			}
			// Only join meetings that are live or starting within 2 minutes.
			if mt.StartAt.After(now.Add(calendarJoinLead)) || mt.EndAt.Before(now) {
				continue
			}
			occ := occurrenceFromCalendar(bot.ID, mt)
			why, err := m.reserveAutoJoin(occ)
			if err != nil {
				m.logf("feishu-bots [%s]: persist auto-join attempt failed, skipping: %v", bot.ID, err)
				continue
			}
			if why != "" {
				m.logf("feishu-bots [%s]: auto-join skipped for instance %s (%s): %s", bot.ID, mt.EventID, mt.MeetingNo, why)
				continue
			}
			_, err = m.JoinByNumberWithOptions(ctx, bot, client, mt.MeetingNo, "", mt.Summary, JoinOptions{
				CalendarEventID: mt.EventID,
				CalendarStartAt: mt.StartAt,
			})
			if err != nil {
				var unsent *feishu.RequestNotSent
				var rejected *feishu.APIError
				var saveErr error
				if errors.As(err, &unsent) || (errors.As(err, &rejected) && rejected.Code != 0) {
					saveErr = m.rollbackJoinAttempt(occ)
				} else {
					// Feishu may have admitted the bot before the response was lost.
					saveErr = m.markJoinOutcome(occ, "unknown")
				}
				m.releaseAutoJoin(occ)
				if saveErr != nil {
					m.logf("feishu-bots [%s]: record auto-join outcome failed: %v", bot.ID, saveErr)
				}
				m.logf("feishu-bots [%s]: auto-join meeting %s (%s) skipped: %v", bot.ID, mt.MeetingNo, mt.Summary, err)
				continue
			}
			if err := m.markJoinOutcome(occ, "active"); err != nil {
				m.logf("feishu-bots [%s]: record auto-join outcome failed: %v", bot.ID, err)
			}
			m.releaseAutoJoin(occ)
			botJoined++
			summary.Joined++
		}
		if botJoined > 0 {
			m.recordBotScan(bot.ID, BotScanStatus{
				LastScanAt: now,
				Status:     "joined",
				Joined:     botJoined,
				Detail:     fmt.Sprintf("已自动加入 %d 场会议", botJoined),
			})
		} else {
			m.recordBotScan(bot.ID, BotScanStatus{
				LastScanAt: now,
				Status:     "ok",
				Detail:     fmt.Sprintf("已扫描 %d 场日程，暂无待加入会议", len(upcoming)),
			})
		}
	}
	return summary
}

func (m *Manager) isTokenRefused(err error) bool {
	var apiErr *feishu.APIError
	if errors.As(err, &apiErr) {
		return m.tokenRefusedCode[apiErr.Code]
	}
	return false
}

func (m *Manager) calendarRefreshLock(botID string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.calendarRefreshLocks == nil {
		m.calendarRefreshLocks = map[string]*sync.Mutex{}
	}
	lock := m.calendarRefreshLocks[botID]
	if lock == nil {
		lock = &sync.Mutex{}
		m.calendarRefreshLocks[botID] = lock
	}
	return lock
}

func (m *Manager) refreshCalendarToken(ctx context.Context, bot store.BotConfig, refresher CalendarTokenRefresher, now time.Time) (store.BotConfig, bool) {
	lock := m.calendarRefreshLock(bot.ID)
	lock.Lock()
	defer lock.Unlock()

	latest := bot
	if m.store != nil {
		cur, ok := m.store.GetBot(bot.ID)
		if !ok {
			return bot, false
		}
		latest = cur
	}
	changed := latest.Meeting.CalendarUserToken != bot.Meeting.CalendarUserToken ||
		latest.Meeting.CalendarRefreshToken != bot.Meeting.CalendarRefreshToken ||
		!latest.Meeting.CalendarTokenExpiresAt.Equal(bot.Meeting.CalendarTokenExpiresAt)
	if userToken := strings.TrimSpace(latest.Meeting.CalendarUserToken); changed && userToken != "" &&
		(latest.Meeting.CalendarTokenExpiresAt.IsZero() || latest.Meeting.CalendarTokenExpiresAt.After(now.Add(calendarRefreshLead))) {
		// Another scan already refreshed this bot after our snapshot was taken.
		return latest, true
	}

	tok, err := refresher(ctx, latest)
	if err != nil {
		m.logf("feishu-bots [%s]: calendar token refresh failed: %s", latest.ID, proactive.SanitizeOutbound(err.Error()))
		if feishu.IsInvalidGrant(err) {
			// Refresh token expired/revoked/rotated: clear dead tokens and record a clear re-auth state
			// so subsequent scans do not loop indefinitely against Feishu's token endpoint.
			msg := "飞书日历授权已失效，请重新点击一键授权飞书日历（" + proactive.SanitizeOutbound(err.Error()) + "）"
			if m.store != nil {
				if _, ferr := m.store.FailBotCalendarAuthIfRefresh(latest.ID, latest.AppID, latest.Meeting.CalendarRefreshToken, msg); ferr != nil {
					if errors.Is(ferr, store.ErrBotNotFound) || errors.Is(ferr, store.ErrBotAppChanged) || errors.Is(ferr, store.ErrCalendarAuthChanged) {
						return latest, false
					}
				}
			}
			m.recordBotScan(latest.ID, BotScanStatus{
				LastScanAt: now,
				Status:     "auth_expired",
				Detail:     msg,
			})
		} else {
			m.recordBotScan(latest.ID, BotScanStatus{
				LastScanAt: now,
				Status:     "error",
				Detail:     "刷新飞书日历令牌失败：" + proactive.SanitizeOutbound(err.Error()),
			})
		}
		return latest, false
	}

	if m.store != nil {
		saved, serr := m.store.UpdateBotCalendarTokenIfRefresh(latest.ID, latest.AppID, latest.Meeting.CalendarRefreshToken, tok.AccessToken, tok.RefreshToken, tok.ExpiresAt)
		if serr == nil {
			return saved, true
		}
		if errors.Is(serr, store.ErrBotNotFound) || errors.Is(serr, store.ErrBotAppChanged) || errors.Is(serr, store.ErrCalendarAuthChanged) {
			return latest, false
		}
		m.logf("feishu-bots [%s]: persist refreshed calendar token failed: %v", latest.ID, serr)
		return latest, false
	}
	updated := latest
	updated.Meeting.CalendarUserToken = strings.TrimSpace(tok.AccessToken)
	if strings.TrimSpace(tok.RefreshToken) != "" {
		updated.Meeting.CalendarRefreshToken = strings.TrimSpace(tok.RefreshToken)
	}
	updated.Meeting.CalendarTokenExpiresAt = tok.ExpiresAt.UTC()
	updated.Meeting.CalendarAuthError = ""
	return updated, true
}

func (m *Manager) watchLoop(ctx, shutdownCtx context.Context, sess *activeSession, deadline time.Duration, immediatePoll bool) {
	if shutdownCtx == nil {
		shutdownCtx = context.Background()
	}
	defer sess.cancel()
	defer func() {
		m.mu.Lock()
		m.removeActiveSessionLocked(sess)
		m.mu.Unlock()
		sess.closeBusArbiter()
		sess.closeFinalizeDone()
	}()

	sess.mu.Lock()
	pageToken := sess.record.PollPageToken
	sess.mu.Unlock()

	interval := m.pollInterval
	if interval <= 0 {
		interval = defaultPollInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	if deadline <= 0 {
		deadline = maxMeetingDuration
	}
	maxDeadline := time.NewTimer(deadline)
	defer maxDeadline.Stop()

	confirmCount := m.pollEndConfirmCount
	if confirmCount <= 0 {
		confirmCount = defaultPollEndConfirmCount
	}
	strictConfirmCount := m.pollEndStrictConfirm
	if strictConfirmCount < confirmCount {
		strictConfirmCount = max(confirmCount, defaultPollEndStrictConfirmCount)
	}
	confirmDelay := m.pollEndConfirmDelay
	if confirmDelay <= 0 {
		confirmDelay = defaultPollEndConfirmDelay
	}
	if interval < confirmDelay {
		confirmDelay = interval
	}

	var (
		confirmTimer    *time.Timer
		confirmCh       <-chan time.Time
		emptySince      time.Time
		lastRosterCheck time.Time
		lastLiveSeq     uint64
	)
	stopConfirmTimer := func() {
		if confirmTimer != nil {
			if !confirmTimer.Stop() {
				select {
				case <-confirmTimer.C:
				default:
				}
			}
			confirmTimer = nil
			confirmCh = nil
		}
	}
	defer stopConfirmTimer()

	resetPendingEnd := func() (had bool, reason string) {
		stopConfirmTimer()
		return sess.clearEndingConfirm()
	}

	// recordPendingEnd feeds one authoritative poll end observation into the
	// session's EndingConfirming state machine. Push signals never call it, so only
	// authoritative poll confirmation can advance to finalization.
	recordPendingEnd := func(reason string, strict bool, isFirstRecoveredPoll bool) (bool, string) {
		sess.mu.Lock()
		signals, strictNow, pendingReason := sess.noteEndingSignalLocked("poll", reason, true, strict || isFirstRecoveredPoll)
		sess.mu.Unlock()
		required := confirmCount
		if strictNow {
			required = strictConfirmCount
		}
		if signals >= required {
			sess.mu.Lock()
			sess.endConfirmed = true
			sess.mu.Unlock()
			stopConfirmTimer()
			return true, pendingReason
		}
		m.logf("feishu-bots [%s]: meeting %s poll observed end signal (%s, %d/%d); deferring finalization for confirmation",
			sess.bot.ID, sess.record.MeetingID, reason, signals, required)
		stopConfirmTimer()
		confirmTimer = time.NewTimer(confirmDelay)
		confirmCh = confirmTimer.C
		return false, pendingReason
	}

	pollOnce := func(isFirstRecoveredPoll bool) bool {
		if ctx.Err() != nil {
			m.finalizeWithReason(sess, sess.currentEndReason())
			return true
		}
		if shutdownCtx.Err() != nil {
			m.detach(sess)
			return true
		}
		pctx, pcancel := context.WithTimeout(ctx, 10*time.Second)
		stopShutdownWatch := context.AfterFunc(shutdownCtx, pcancel)
		activities, next, ended, err := sess.client.PollMeetingActivities(pctx, sess.record.MeetingID, pageToken)
		stopShutdownWatch()
		pcancel()
		if err != nil {
			if ctx.Err() != nil {
				m.finalizeWithReason(sess, sess.currentEndReason())
				return true
			}
			if shutdownCtx.Err() != nil {
				m.detach(sess)
				return true
			}
			if isEnded, reason, strict := classifyMeetingEndedError(err); isEnded {
				if confirmed, pendingReason := recordPendingEnd(reason, strict, isFirstRecoveredPoll); confirmed {
					m.logf("feishu-bots [%s]: meeting %s poll confirmed meeting ended (%s, %v); finalizing",
						sess.bot.ID, sess.record.MeetingID, reason, err)
					m.finalizeWithReason(sess, pendingReason)
					return true
				}
				return false
			}
			// Non-ended transient/network/scope error: do not let a stale pending count carry over.
			if had, why := resetPendingEnd(); had {
				m.logf("feishu-bots [%s]: meeting %s poll error cleared pending end signal (%s)", sess.bot.ID, sess.record.MeetingID, why)
			}
			m.handlePollError(sess, err)
			return false
		}

		sawActivityEnded := false
		sawLiveActivity := false
		for _, act := range activities {
			if act.IsEnded {
				sawActivityEnded = true
				continue
			}
			isSub := act.IsSubActivity || feishu.IsSubActivityType(act.ActivityType)
			if (strings.TrimSpace(act.Text) != "" || isSub) && !m.activityIsBotAuthored(sess, act) {
				sawLiveActivity = true
			}
			m.ingestActivity(sess, act)
		}
		m.handlePollSuccess(sess, next)
		pageToken = next

		// If a push event or Leave canceled ctx during activity ingestion, honor it immediately.
		if ctx.Err() != nil {
			m.finalizeWithReason(sess, sess.currentEndReason())
			return true
		}

		if sawActivityEnded {
			// A poll-sourced activity_ended item still goes through confirmation unless
			// confirmed on a subsequent poll, preventing a single stale/replayed item right
			// after recovery from triggering premature leave.
			if confirmed, pendingReason := recordPendingEnd("poll:activity_ended", false, isFirstRecoveredPoll); confirmed {
				m.logf("feishu-bots [%s]: meeting %s poll confirmed activity_ended; finalizing", sess.bot.ID, sess.record.MeetingID)
				m.finalizeWithReason(sess, pendingReason)
				return true
			}
			return false
		}
		if ended {
			if confirmed, pendingReason := recordPendingEnd("poll:meeting_status_ended", false, isFirstRecoveredPoll); confirmed {
				m.logf("feishu-bots [%s]: meeting %s poll confirmed meeting_status_ended; finalizing", sess.bot.ID, sess.record.MeetingID)
				m.finalizeWithReason(sess, pendingReason)
				return true
			}
			return false
		}

		// Clean live poll response clears any pending unconfirmed end signal, including a
		// non-authoritative push signal that the authority recheck just disproved.
		if confirming, _, _, why := sess.endingState(); confirming {
			m.logf("feishu-bots [%s]: meeting %s live poll cleared pending end signal (%s, live_activity=%v)",
				sess.bot.ID, sess.record.MeetingID, why, sawLiveActivity)
			resetPendingEnd()
		}

		// Bounded empty-room grace: only an explicit roster with zero humans arms the
		// timer; live human activity or an explicit human participant clears it.
		if m.emptyRoomGrace > 0 {
			if seq := sess.liveActivitySnapshot(); seq != lastLiveSeq {
				lastLiveSeq = seq
				emptySince = time.Time{}
			}
			if sawLiveActivity {
				emptySince = time.Time{}
			}
			probeEvery := m.emptyRoomProbeEvery
			if probeEvery <= 0 {
				probeEvery = defaultEmptyRoomProbeEvery
			}
			nowReal := time.Now()
			if lastRosterCheck.IsZero() || nowReal.Sub(lastRosterCheck) >= probeEvery {
				lastRosterCheck = nowReal
				rctx, rcancel := context.WithTimeout(ctx, 5*time.Second)
				stopRosterWatch := context.AfterFunc(shutdownCtx, rcancel)
				roster, known, rerr := sess.client.GetMeetingRoster(rctx, sess.record.MeetingID)
				stopRosterWatch()
				rcancel()
				if ctx.Err() != nil {
					m.finalizeWithReason(sess, sess.currentEndReason())
					return true
				}
				if shutdownCtx.Err() != nil {
					m.detach(sess)
					return true
				}
				if rerr == nil && known {
					humans := 0
					for _, p := range roster {
						if !p.IsBot {
							humans++
						}
					}
					if humans == 0 {
						if emptySince.IsZero() {
							emptySince = nowReal
						}
						if nowReal.Sub(emptySince) >= m.emptyRoomGrace {
							m.logf("feishu-bots [%s]: meeting %s only bot remains for %s; finalizing empty-room grace",
								sess.bot.ID, sess.record.MeetingID, nowReal.Sub(emptySince).Round(time.Millisecond))
							m.finalizeWithReason(sess, "empty_room_grace")
							return true
						}
					} else {
						emptySince = time.Time{}
					}
				} else {
					// RosterUnknown: a failed probe or a response without an explicit
					// participants array never carries the empty-room grace forward.
					// This matches TLA+ RosterUnknown (emptyTicks' = 0) so only an
					// unbroken run of explicit only-bot rosters can end the meeting.
					emptySince = time.Time{}
				}
			}
		}
		return false
	}

	if immediatePoll {
		if pollOnce(true) {
			return
		}
	}

	for {
		select {
		case <-ctx.Done():
			m.finalizeWithReason(sess, sess.currentEndReason())
			return
		case <-shutdownCtx.Done():
			if ctx.Err() != nil {
				m.finalizeWithReason(sess, sess.currentEndReason())
				return
			}
			m.detach(sess)
			return
		case <-maxDeadline.C:
			m.finalizeWithReason(sess, "max_duration")
			return
		case <-sess.wakeCh:
			if pollOnce(false) {
				return
			}
		case <-confirmCh:
			confirmTimer = nil
			confirmCh = nil
			if pollOnce(false) {
				return
			}
		case <-ticker.C:
			if pollOnce(false) {
				return
			}
		}
	}
}

var (
	code20001Re  = regexp.MustCompile(`(?i)\bcode\s*[:=]\s*20001\b`)
	code131006Re = regexp.MustCompile(`(?i)\bcode\s*[:=]\s*131006\b`)
	code122001Re = regexp.MustCompile(`(?i)\bcode\s*[:=]\s*122001\b`)
	http404Re    = regexp.MustCompile(`(?i)\b(?:http|status)\s+404\b|\b404\s+not\s+found\b`)
)

// classifyMeetingEndedError inspects a Feishu VC API error and reports:
//   - ended: whether the error indicates the meeting has ended or the bot is no longer in it;
//   - reason: a concise, sanitized end_reason token (e.g. "poll:api_error:131006");
//   - strict: whether the signal is borderline/ambiguous (e.g. 122001 "meeting status unexpected"
//     or generic 20001) and should require extra consecutive poll confirmation before leaving.
func classifyMeetingEndedError(err error) (ended bool, reason string, strict bool) {
	if err == nil {
		return false, "", false
	}
	var apiErr *feishu.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.Code {
		case 121001, 121002, 121004, 121005, 121006, 121008, 131006:
			return true, fmt.Sprintf("poll:api_error:%d", apiErr.Code), false
		case 20001, 122001:
			// 122001 ("meeting status unexpected") and 20001 can appear transiently on long meetings
			// or right after recovery, so require stricter consecutive confirmation.
			return true, fmt.Sprintf("poll:api_error:%d", apiErr.Code), true
		}
	}
	raw := err.Error()
	lower := strings.ToLower(raw)
	if code131006Re.MatchString(raw) {
		return true, "poll:api_error:131006", false
	}
	if code122001Re.MatchString(raw) {
		return true, "poll:api_error:122001", true
	}
	if code20001Re.MatchString(raw) {
		return true, "poll:api_error:20001", true
	}
	if http404Re.MatchString(lower) {
		return true, "poll:api_error:http_404", false
	}
	if strings.Contains(lower, "meeting status unexpected") {
		return true, "poll:api_error:122001", true
	}
	for _, marker := range []string{
		"meeting has ended",
		"meeting already ended",
		"meeting is ended",
		"meeting ended",
		"meeting not found",
		"meeting does not exist",
		"meeting not exist",
		"bot not in meeting",
		"bot is not in the meeting",
		"bot has left",
		"not in meeting",
		"not in the meeting",
	} {
		if strings.Contains(lower, marker) {
			return true, "poll:api_error:ended_text", false
		}
	}
	for _, zh := range []string{
		"会议已结束",
		"会议不存在",
		"机器人不在会议中",
		"未加入会议",
		"已离开会议",
	} {
		if strings.Contains(raw, zh) {
			return true, "poll:api_error:ended_text", false
		}
	}
	return false, "", false
}

func isMeetingEndedError(err error) bool {
	ended, _, _ := classifyMeetingEndedError(err)
	return ended
}

func sanitizeEndReason(reason string) string {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return ""
	}
	reason = proactive.SanitizeOutbound(reason)
	// Strip control characters and collapse whitespace so persisted reasons stay concise and single-line.
	var b strings.Builder
	b.Grow(len(reason))
	for _, r := range reason {
		if r < 0x20 || r == 0x7f {
			b.WriteByte(' ')
			continue
		}
		b.WriteRune(r)
	}
	cleaned := strings.Join(strings.Fields(b.String()), " ")
	runes := []rune(cleaned)
	if len(runes) > maxEndReasonRunes {
		return strings.TrimSpace(string(runes[:maxEndReasonRunes]))
	}
	return cleaned
}

func isPermissionScopeError(err error) bool {
	if err == nil {
		return false
	}
	var apiErr *feishu.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.Code {
		case 99991672, 99991679, 99991668:
			return true
		}
	}
	raw := err.Error()
	lower := strings.ToLower(raw)
	if strings.Contains(raw, "99991672") || strings.Contains(raw, "99991679") {
		return true
	}
	for _, kw := range []string{
		"permission",
		"scope",
		"no authority",
		"access denied",
		"forbidden",
		"unauthorized",
		"http 403",
		"无权限",
		"权限不足",
		"没有权限",
	} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func formatPollError(err error) string {
	raw := proactive.SanitizeOutbound(strings.TrimSpace(err.Error()))
	if isPermissionScopeError(err) {
		return truncateError("poll: " + raw + "；" + missingVCPermissionHint)
	}
	return truncateError("poll: " + raw)
}

func truncateError(msg string) string {
	msg = strings.TrimSpace(msg)
	r := []rune(msg)
	if len(r) <= maxPersistedErrorRunes {
		return msg
	}
	return strings.TrimSpace(string(r[:maxPersistedErrorRunes])) + "…"
}

func (m *Manager) handlePollError(sess *activeSession, err error) {
	now := m.now().UTC()
	formatted := formatPollError(err)
	logWindow := m.pollErrLogWindow
	if logWindow <= 0 {
		logWindow = pollErrorLogMinInterval
	}

	var shouldLog bool
	if m.store != nil {
		var (
			shouldSave bool
			recCopy    store.MeetingRecord
		)
		sess.persistMu.Lock()
		sess.mu.Lock()
		if !sess.finalized && !sess.detached {
			if sess.lastPollErrLogAt.IsZero() || sess.lastPollErrText != formatted || now.Sub(sess.lastPollErrLogAt) >= logWindow {
				sess.lastPollErrText = formatted
				sess.lastPollErrLogAt = now
				shouldLog = true
			}
			if sess.record.Error != formatted {
				sess.record.Error = formatted
				sess.hasPollError = true
				recCopy = sess.record
				shouldSave = true
			} else {
				sess.hasPollError = true
			}
		}
		sess.mu.Unlock()
		if shouldSave {
			if serr := m.store.SaveMeeting(recCopy); serr != nil {
				m.logf("feishu-bots [%s]: persist poll error for meeting %s failed: %v", sess.bot.ID, sess.record.MeetingID, serr)
			}
		}
		sess.persistMu.Unlock()
	} else {
		sess.mu.Lock()
		if !sess.finalized && !sess.detached {
			if sess.lastPollErrLogAt.IsZero() || sess.lastPollErrText != formatted || now.Sub(sess.lastPollErrLogAt) >= logWindow {
				sess.lastPollErrText = formatted
				sess.lastPollErrLogAt = now
				shouldLog = true
			}
			sess.record.Error = formatted
			sess.hasPollError = true
		}
		sess.mu.Unlock()
	}

	if shouldLog {
		m.logf("feishu-bots [%s]: meeting %s poll error: %s", sess.bot.ID, sess.record.MeetingID, formatted)
	}
}

func (m *Manager) handlePollSuccess(sess *activeSession, nextPageToken string) {
	sess.persistMu.Lock()
	defer sess.persistMu.Unlock()

	var (
		shouldSave bool
		recCopy    store.MeetingRecord
	)
	sess.mu.Lock()
	if !sess.finalized && !sess.detached {
		if nextPageToken != "" && sess.record.PollPageToken != nextPageToken {
			sess.record.PollPageToken = nextPageToken
			shouldSave = true
		}
		if sess.hasPollError || strings.HasPrefix(sess.record.Error, "poll: ") {
			sess.hasPollError = false
			sess.lastPollErrText = ""
			sess.lastPollErrLogAt = time.Time{}
			if strings.HasPrefix(sess.record.Error, "poll: ") {
				sess.record.Error = ""
				shouldSave = true
			}
		}
		if shouldSave {
			recCopy = sess.record
		}
	}
	sess.mu.Unlock()

	if shouldSave && m.store != nil {
		if err := m.store.SaveMeeting(recCopy); err != nil {
			m.logf("feishu-bots [%s]: persist poll state for meeting %s failed: %v", sess.bot.ID, sess.record.MeetingID, err)
		}
	}
}

// isParticipantLifecycleActivity reports whether an activity event describes a
// participant/member join, leave, or presence change rather than content.
func isParticipantLifecycleActivity(ev feishu.MeetingActivityEvent) bool {
	if ev.IsEnded || ev.IsChat {
		return false
	}
	return isParticipantActivity(ev.ActivityType)
}

// publishEmptyParticipantActivity forwards an empty-text participant lifecycle
// event to role subscribers without turning it into transcript content or a
// live-activity signal. Self-authored events remain suppressed and push retries
// or poll fallbacks reusing the same event ID fan out only once.
func (m *Manager) publishEmptyParticipantActivity(sess *activeSession, ev feishu.MeetingActivityEvent) {
	if sess == nil {
		return
	}
	now := m.now()
	sess.mu.Lock()
	if sess.finalized || sess.detached {
		sess.mu.Unlock()
		return
	}
	if sess.isSelfEchoLocked(ev, "", now) {
		sess.egressEchoSuppressed.Add(1)
		sess.mu.Unlock()
		return
	}
	if sess.isDuplicateParticipantLifecycleLocked(ev, now) {
		sess.mu.Unlock()
		return
	}
	sess.mu.Unlock()
	m.publishBusActivity(sess, ev, nil)
}

// ingestActivity handles one normalized meeting activity event from either real-time
// push or fallback polling. Returns true only when the caller already confirmed the
// meeting ended; end signals are routed through EndingConfirming, never canceled here.
func (m *Manager) ingestActivity(sess *activeSession, ev feishu.MeetingActivityEvent) bool {
	if ev.IsSubActivity || feishu.IsSubActivityType(ev.ActivityType) {
		// Non-terminal sub-activity (share/presenter/magic share/recording/transcript
		// lifecycle): live evidence only. It never ends the meeting, never becomes
		// transcript and clears any pending end confirmation.
		sess.mu.Lock()
		if sess.finalized || sess.detached {
			sess.mu.Unlock()
			return false
		}
		sess.markLiveActivityLocked()
		sess.clearEndingConfirmLocked()
		sess.mu.Unlock()
		// Non-terminal events still flow to subscribed roles, but never end
		// the meeting or arm empty-room grace.
		m.publishBusActivity(sess, ev, nil)
		return false
	}
	if ev.IsEnded {
		source := strings.TrimSpace(ev.Source)
		if source == "" {
			source = "push"
		}
		reason := "event:vc.bot.meeting_activity_v1:ended"
		if strings.EqualFold(source, "poll") {
			reason = "poll:activity_ended"
		}
		sess.requestEnding(source, reason)
		return false
	}

	rawText := strings.TrimSpace(ev.Text)
	if rawText == "" {
		if isParticipantLifecycleActivity(ev) {
			m.publishEmptyParticipantActivity(sess, ev)
		}
		return false
	}
	now := m.now()
	evAt := ev.Timestamp
	if evAt.IsZero() {
		evAt = now
	}
	source := strings.TrimSpace(ev.Source)
	if source == "" {
		source = "poll"
	}

	// Serialize transcript append + state persistence in arrival order so concurrent push
	// handlers never reorder JSONL lines or overwrite newer state / finalized status.
	sess.persistMu.Lock()

	sess.mu.Lock()
	if sess.finalized || sess.detached {
		sess.mu.Unlock()
		sess.persistMu.Unlock()
		return false
	}

	// Shared push + poll deduplication.
	if sess.isDuplicateLocked(ev, rawText, now) {
		sess.mu.Unlock()
		sess.persistMu.Unlock()
		return false
	}

	// Strict multi-layer self-echo suppression: bot-authored messages and card
	// receipts never enter the transcript, never wake QA and never clear ending.
	if sess.isSelfEchoLocked(ev, rawText, now) {
		sess.egressEchoSuppressed.Add(1)
		sess.mu.Unlock()
		sess.persistMu.Unlock()
		return false
	}

	// Genuine live human activity clears any EndingConfirming buffer.
	sess.markLiveActivityLocked()
	sess.clearEndingConfirmLocked()

	speaker := strings.TrimSpace(ev.SpeakerName)
	speakerOpenID := strings.TrimSpace(ev.SpeakerOpenID)
	if !feishu.ValidOpenID(speakerOpenID) || (sess.botOpenID != "" && strings.EqualFold(speakerOpenID, sess.botOpenID)) {
		speakerOpenID = ""
	}
	if sess.participants == nil {
		sess.participants = newParticipantDirectory()
	}
	sess.participants.record(speaker, speakerOpenID, sess.botOpenID)
	var persistedMentions []store.TranscriptMention
	for _, mt := range ev.Mentions {
		mName := strings.TrimSpace(mt.Name)
		mOID := strings.TrimSpace(mt.OpenID)
		if mName == "" || !feishu.ValidOpenID(mOID) || (sess.botOpenID != "" && strings.EqualFold(mOID, sess.botOpenID)) {
			continue
		}
		sess.participants.record(mName, mOID, sess.botOpenID)
		persistedMentions = append(persistedMentions, store.TranscriptMention{Name: mName, OpenID: mOID})
	}
	entry := transcriptEntry{
		Speaker:       speaker,
		SpeakerOpenID: speakerOpenID,
		Mentions:      persistedMentions,
		Text:          rawText,
		IsChat:        ev.IsChat,
		At:            evAt.UTC(),
	}
	sess.transcript = append(sess.transcript, entry)
	// Keep LinesCount monotonically non-decreasing across restarts/compactions.
	linesCount := max(sess.record.LinesCount+1, len(sess.transcript))
	sess.record.LinesCount = linesCount
	sess.record.LastActivityAt = now.UTC()

	logFirst := false
	if !sess.loggedFirstActivity {
		sess.loggedFirstActivity = true
		logFirst = true
	}

	everyN := m.statePersistEveryN
	if everyN <= 0 {
		everyN = statePersistEveryNLines
	}
	persistWindow := m.statePersistWindow
	if persistWindow <= 0 {
		persistWindow = statePersistMinInterval
	}

	shouldPersistState := false
	var recCopy store.MeetingRecord
	if linesCount == 1 ||
		sess.needsInitialStateFlush ||
		linesCount-sess.lastSavedLinesCount >= everyN ||
		sess.lastSavedAt.IsZero() ||
		now.Sub(sess.lastSavedAt) >= persistWindow {
		sess.needsInitialStateFlush = false
		sess.lastSavedLinesCount = linesCount
		sess.lastSavedAt = now
		recCopy = sess.record
		shouldPersistState = true
	}
	recordID := sess.record.ID
	botID := sess.bot.ID
	meetingID := sess.record.MeetingID

	// Wake-only check: strictly opt-in, never unsolicited.
	var (
		launchQA    bool
		skipLogMsg  string
		existingRef *hub.SessionRef
		window      []transcriptEntry
		snapshotIdx int
		question    string
	)
	if sess.bot.Meeting.QAEnabled && m.hub != nil && m.hub.Ready() {
		q, triggered := matchWakeTrigger(sess.bot, sess.botOpenID, sess.botAppName, ev, rawText)
		if triggered {
			cooldown := time.Duration(sess.bot.Meeting.EffectiveQACooldown()) * time.Second
			switch {
			case sess.qaInFlight:
				skipLogMsg = fmt.Sprintf("feishu-bots [%s]: meeting %s Q&A skipped (turn already in flight)", botID, meetingID)
			case cooldown > 0 && !sess.lastQATriggerAt.IsZero() && now.Sub(sess.lastQATriggerAt) < cooldown:
				skipLogMsg = fmt.Sprintf("feishu-bots [%s]: meeting %s Q&A skipped (cooldown active)", botID, meetingID)
			default:
				sess.qaInFlight = true
				sess.lastQATriggerAt = now
				if sess.qaSession != nil {
					cp := *sess.qaSession
					existingRef = &cp
				}
				snapshotIdx = len(sess.transcript)
				if existingRef == nil {
					start := max(0, snapshotIdx-maxInitialTranscriptLines)
					window = append([]transcriptEntry(nil), sess.transcript[start:snapshotIdx]...)
				} else {
					start := sess.lastSentTranscript
					if start < 0 || start > snapshotIdx {
						start = snapshotIdx
					}
					window = append([]transcriptEntry(nil), sess.transcript[start:snapshotIdx]...)
				}
				question = q
				launchQA = true
				sess.qaWG.Add(1)
			}
		}
	}
	sess.mu.Unlock()

	m.persistActivityLocked(botID, meetingID, recordID, source, logFirst, store.TranscriptEntry{
		Speaker:       speaker,
		SpeakerOpenID: speakerOpenID,
		Mentions:      persistedMentions,
		Text:          rawText,
		IsChat:        ev.IsChat,
		At:            evAt.UTC(),
		EventID:       strings.TrimSpace(ev.EventID),
	}, shouldPersistState, recCopy)
	sess.persistMu.Unlock()

	// Fan out the accepted, deduplicated, non-echo human event to subscribed
	// logical role agents without blocking the physical meeting loop.
	m.publishBusActivity(sess, ev, &entry)

	if skipLogMsg != "" {
		m.logf("%s", skipLogMsg)
	}
	if launchQA {
		go func() {
			defer sess.qaWG.Done()
			m.answerMeetingQuestion(sess, existingRef, window, snapshotIdx, speaker, question)
		}()
	}
	return false
}

func (m *Manager) persistActivityLocked(
	botID, meetingID, recordID, source string,
	logFirst bool,
	entry store.TranscriptEntry,
	shouldPersistState bool,
	recCopy store.MeetingRecord,
) {
	if logFirst {
		m.logf("feishu-bots [%s]: meeting %s first activity captured (source=%s)", botID, meetingID, source)
	}
	if m.store == nil {
		return
	}
	if err := m.store.AppendMeetingTranscript(recordID, entry); err != nil {
		m.logf("feishu-bots [%s]: append transcript for meeting %s (%s) failed: %v", botID, recordID, meetingID, err)
	}
	if shouldPersistState {
		if err := m.store.SaveMeeting(recCopy); err != nil {
			m.logf("feishu-bots [%s]: save meeting %s state failed: %v", botID, recordID, err)
		}
	}
}

func (sess *activeSession) isDuplicateLocked(ev feishu.MeetingActivityEvent, text string, now time.Time) bool {
	return sess.isDuplicateWithFingerprintLocked(ev, activityFingerprint(ev.SpeakerName, text, ev.IsChat), now)
}

// isDuplicateParticipantLifecycleLocked deduplicates empty-text participant
// lifecycle events by event ID and by a lifecycle-specific fingerprint that
// includes the activity type and participant identity. Content fingerprints
// carry only speaker, text and chat state, which would conflate distinct
// participant actions or attendees.
func (sess *activeSession) isDuplicateParticipantLifecycleLocked(ev feishu.MeetingActivityEvent, now time.Time) bool {
	return sess.isDuplicateWithFingerprintLocked(ev, participantLifecycleFingerprint(ev), now)
}

func (sess *activeSession) isDuplicateWithFingerprintLocked(ev feishu.MeetingActivityEvent, fp string, now time.Time) bool {
	if len(sess.seenEventIDs) > maxDedupEntries {
		cutoff := now.Add(-dedupRetentionWindow)
		for k, t := range sess.seenEventIDs {
			if t.Before(cutoff) {
				delete(sess.seenEventIDs, k)
			}
		}
	}
	if len(sess.seenFingerprints) > maxDedupEntries {
		cutoff := now.Add(-dedupRetentionWindow)
		for k, rec := range sess.seenFingerprints {
			if rec.at.Before(cutoff) {
				delete(sess.seenFingerprints, k)
			}
		}
	}

	eventID := strings.TrimSpace(ev.EventID)
	if eventID != "" {
		if _, exists := sess.seenEventIDs[eventID]; exists {
			return true
		}
	}

	if prev, ok := sess.seenFingerprints[fp]; ok && now.Sub(prev.at) <= dedupFingerprintWindow {
		// Deduplicate when event_id is missing on either side or when push and poll report the same activity.
		if eventID == "" || !prev.hadEventID || (ev.Source != "" && prev.source != "" && ev.Source != prev.source) {
			if eventID != "" {
				sess.seenEventIDs[eventID] = now
			}
			return true
		}
	}

	if eventID != "" {
		sess.seenEventIDs[eventID] = now
	}
	sess.seenFingerprints[fp] = fingerprintRecord{
		at:         now,
		source:     ev.Source,
		hadEventID: eventID != "",
	}
	return false
}

func (sess *activeSession) recordSentEcho(text string, now time.Time) {
	norm := normalizeWakeText(text)
	if norm == "" {
		return
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	sess.recordSentEchoLocked(norm, now)
}

// sendMeetingMessage is the single outbound in-meeting text path. It records the
// echo fingerprint before the HTTP call so a bot-authored message or card receipt
// can never re-enter wake detection, transcript storage or QA loops.
func (m *Manager) sendMeetingMessage(ctx context.Context, sess *activeSession, text, uuid string) error {
	if sess == nil || sess.client == nil {
		return errors.New("meeting session client unavailable")
	}
	if strings.TrimSpace(text) != "" {
		sess.recordSentEcho(text, m.now())
	}
	return sess.client.BotMeetingMessage(ctx, sess.record.MeetingID, text, uuid)
}

func (sess *activeSession) recordSentEchoLocked(norm string, now time.Time) {
	cutoff := now.Add(-echoRetentionWindow)
	kept := sess.sentReplies[:0]
	for _, r := range sess.sentReplies {
		if !r.at.Before(cutoff) {
			kept = append(kept, r)
		}
	}
	sess.sentReplies = append(kept, sentEchoRecord{norm: norm, at: now})
	if len(sess.sentReplies) > maxEchoEntries {
		sess.sentReplies = sess.sentReplies[len(sess.sentReplies)-maxEchoEntries:]
	}
}

func isBotSenderTypeString(senderType string) bool {
	switch strings.ToLower(strings.TrimSpace(senderType)) {
	case "bot", "app", "assistant", "system":
		return true
	default:
		return false
	}
}

func (sess *activeSession) isBotAuthoredLocked(ev feishu.MeetingActivityEvent) bool {
	if ev.IsBot || isBotSenderTypeString(ev.SenderType) {
		return true
	}
	oid := strings.TrimSpace(ev.SpeakerOpenID)
	if sess.botOpenID != "" && oid != "" && strings.EqualFold(oid, sess.botOpenID) {
		return true
	}
	speaker := strings.TrimSpace(ev.SpeakerName)
	if speaker != "" && (oid == "" || (sess.botOpenID != "" && strings.EqualFold(oid, sess.botOpenID))) {
		if strings.EqualFold(speaker, strings.TrimSpace(sess.bot.Name)) {
			return true
		}
		if sess.botAppName != "" && strings.EqualFold(speaker, strings.TrimSpace(sess.botAppName)) {
			return true
		}
	}
	return false
}

func (m *Manager) activityIsBotAuthored(sess *activeSession, ev feishu.MeetingActivityEvent) bool {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return sess.isBotAuthoredLocked(ev)
}

func (sess *activeSession) isSelfEchoLocked(ev feishu.MeetingActivityEvent, rawText string, now time.Time) bool {
	if sess.isBotAuthoredLocked(ev) {
		return true
	}

	norm := normalizeWakeText(rawText)
	if norm == "" {
		return false
	}
	cutoff := now.Add(-echoRetentionWindow)
	for _, sent := range sess.sentReplies {
		if sent.at.Before(cutoff) {
			continue
		}
		if norm == sent.norm {
			return true
		}
		// Guard against platforms truncating long bot replies in echo events.
		if len([]rune(norm)) >= 12 && strings.HasPrefix(sent.norm, norm) {
			return true
		}
		if len([]rune(sent.norm)) >= 12 && strings.HasPrefix(norm, sent.norm) {
			return true
		}
	}
	return false
}

func (m *Manager) answerMeetingQuestion(sess *activeSession, existingRef *hub.SessionRef, transcriptWindow []transcriptEntry, snapshotIdx int, speaker, question string) {
	answered := false
	defer func() {
		sess.mu.Lock()
		sess.qaInFlight = false
		if answered {
			sess.lastQATriggerAt = m.now()
		}
		sess.mu.Unlock()
	}()

	if sess.ctx.Err() != nil {
		return
	}
	shutdownCtx := m.currentShutdownContext()
	if shutdownCtx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(sess.ctx, qaTurnTimeout)
	defer cancel()
	stopShutdownWatch := context.AfterFunc(shutdownCtx, cancel)
	defer stopShutdownWatch()

	// Optional lightweight emoji acknowledgement on wake trigger (best-effort; never blocks Q&A).
	if ackEmoji := strings.TrimSpace(sess.bot.Meeting.AckReaction); ackEmoji != "" {
		ackCtx, ackCancel := context.WithTimeout(ctx, 5*time.Second)
		if err := sess.client.BotMeetingReaction(ackCtx, sess.record.MeetingID, ackEmoji, "ack-"+sess.record.ID+"-"+store.NewID("r")); err != nil {
			m.logf("feishu-bots [%s]: meeting %s ack reaction %q failed: %v", sess.bot.ID, sess.record.MeetingID, ackEmoji, err)
		}
		ackCancel()
	}

	pollInterval := m.qaPollInterval
	if pollInterval <= 0 {
		pollInterval = defaultQAPollInterval
	}

	var (
		ref         hub.SessionRef
		answer      string
		err         error
		clientMsgID string
	)

	if existingRef != nil && existingRef.SessionID != "" {
		clientMsgID = "mtqa-" + sess.record.ID + "-" + store.NewID("q")
		followPrompt := buildMeetingQAFollowUpPrompt(transcriptWindow, speaker, question)
		if sendErr := m.hub.SendMessage(ctx, *existingRef, followPrompt, clientMsgID); sendErr == nil {
			ref = *existingRef
			answer, err = m.hub.WaitForAnswer(ctx, ref, clientMsgID, pollInterval, nil)
		} else {
			m.logf("feishu-bots [%s]: meeting %s follow-up send failed (%v), opening fresh meeting session", sess.bot.ID, sess.record.MeetingID, sendErr)
			existingRef = nil
		}
	}

	if existingRef == nil {
		// Build initial window from the latest transcript lines in case we fell back from an expired session.
		initWindow := transcriptWindow
		if len(initWindow) == 0 {
			sess.mu.Lock()
			start := max(0, len(sess.transcript)-maxInitialTranscriptLines)
			initWindow = append([]transcriptEntry(nil), sess.transcript[start:]...)
			snapshotIdx = len(sess.transcript)
			sess.mu.Unlock()
		}
		prompt := buildMeetingQAInitialPrompt(sess.bot, sess.recordSnapshot(), initWindow, speaker, question)
		ref, err = m.startReadOnlyMeetingSession(ctx, sess.bot, prompt)
		if err == nil {
			sess.mu.Lock()
			cp := ref
			sess.qaSession = &cp
			if snapshotIdx > sess.lastSentTranscript {
				sess.lastSentTranscript = snapshotIdx
			}
			sess.mu.Unlock()
			answer, err = m.hub.WaitForAnswer(ctx, ref, "", pollInterval, nil)
		}
	} else if err == nil {
		sess.mu.Lock()
		if snapshotIdx > sess.lastSentTranscript {
			sess.lastSentTranscript = snapshotIdx
		}
		sess.mu.Unlock()
	}

	if err != nil {
		if shutdownCtx.Err() != nil {
			return
		}
		safeErr := proactive.SanitizeOutbound(err.Error())
		m.logf("feishu-bots [%s]: meeting %s Q&A failed: %s", sess.bot.ID, sess.record.MeetingID, safeErr)
		sess.persistMu.Lock()
		sess.mu.Lock()
		if !sess.finalized && !sess.detached {
			sess.record.Error = truncateError("qa: " + safeErr)
			recCopy := sess.record
			sess.mu.Unlock()
			_ = m.store.SaveMeeting(recCopy)
		} else {
			sess.mu.Unlock()
		}
		sess.persistMu.Unlock()
		return
	}

	reply := FormatMeetingReply(answer)
	if reply == "" || ctx.Err() != nil || shutdownCtx.Err() != nil {
		return
	}

	// Record outbound reply before posting so immediate push/poll echo is suppressed.
	sess.recordSentEcho(reply, m.now())
	uuid := "qa-" + sess.record.ID + "-" + store.NewID("r")
	if err := m.sendMeetingMessage(ctx, sess, reply, uuid); err != nil {
		if shutdownCtx.Err() != nil {
			return
		}
		safeErr := proactive.SanitizeOutbound(err.Error())
		m.logf("feishu-bots [%s]: meeting %s reply send failed: %s", sess.bot.ID, sess.record.MeetingID, safeErr)
		sess.persistMu.Lock()
		sess.mu.Lock()
		if !sess.finalized && !sess.detached {
			sess.record.Error = truncateError("reply: " + safeErr)
			recCopy := sess.record
			sess.mu.Unlock()
			_ = m.store.SaveMeeting(recCopy)
		} else {
			sess.mu.Unlock()
		}
		sess.persistMu.Unlock()
		return
	}
	sess.persistMu.Lock()
	sess.mu.Lock()
	if !sess.finalized && !sess.detached && sess.record.Error != "" {
		sess.record.Error = ""
		recCopy := sess.record
		sess.mu.Unlock()
		_ = m.store.SaveMeeting(recCopy)
	} else {
		sess.mu.Unlock()
	}
	sess.persistMu.Unlock()
	answered = true
}

func (m *Manager) startReadOnlyMeetingSession(ctx context.Context, bot store.BotConfig, prompt string) (hub.SessionRef, error) {
	req := hub.StartRequest{
		Prompt:         prompt,
		Space:          firstNonEmpty(bot.Meeting.Space, bot.Space),
		Launcher:       firstNonEmpty(bot.Meeting.Launcher, bot.Launcher),
		MachineID:      strings.TrimSpace(bot.MachineID),
		Model:          strings.TrimSpace(bot.Meeting.Model),
		Effort:         strings.TrimSpace(bot.Meeting.Effort),
		PermissionMode: hub.PermissionModeReadOnly,
	}
	ref, err := m.hub.StartConversation(ctx, req)
	if err != nil && req.Effort != "" && isUnsupportedStartEffortError(err) {
		m.logf("feishu-bots [%s]: launcher rejected effort=%q (%s); retrying without explicit effort", bot.ID, req.Effort, proactive.SanitizeOutbound(err.Error()))
		req.Effort = ""
		ref, err = m.hub.StartConversation(ctx, req)
	}
	if err != nil && req.PermissionMode != "" && isUnsupportedPermissionModeError(err) {
		m.logf("feishu-bots [%s]: launcher rejected permission_mode=%q (%s); retrying with prompt-level read-only guardrails", bot.ID, req.PermissionMode, proactive.SanitizeOutbound(err.Error()))
		req.PermissionMode = ""
		ref, err = m.hub.StartConversation(ctx, req)
	}
	return ref, err
}

func isUnsupportedStartEffortError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "http 400") && (strings.Contains(msg, "effort") || strings.Contains(msg, "thinking") || strings.Contains(msg, "reasoning"))
}

func isUnsupportedPermissionModeError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "http 400") && (strings.Contains(msg, "permission_mode") || strings.Contains(msg, "plan"))
}

// detach gracefully stops watching an active meeting on plugin/host shutdown without
// calling BotLeaveMeeting, finalizing, or changing status away from "active". Any
// unflushed record metadata (LinesCount, LastActivityAt, PollPageToken) is persisted
// so the restarted process can resume seamlessly via RecoverActiveMeetings.
func (m *Manager) detach(sess *activeSession) {
	sess.persistMu.Lock()
	defer sess.persistMu.Unlock()

	var (
		shouldSave bool
		recCopy    store.MeetingRecord
	)
	sess.mu.Lock()
	if sess.finalized || sess.detached {
		sess.mu.Unlock()
		return
	}
	sess.detached = true
	if sess.record.Status == "active" {
		if n := len(sess.transcript); n > sess.record.LinesCount {
			sess.record.LinesCount = n
		}
		if sess.needsInitialStateFlush ||
			sess.record.LinesCount != sess.lastSavedLinesCount ||
			(!sess.record.LastActivityAt.IsZero() && (sess.lastSavedAt.IsZero() || sess.record.LastActivityAt.After(sess.lastSavedAt))) {
			sess.needsInitialStateFlush = false
			sess.lastSavedLinesCount = sess.record.LinesCount
			sess.lastSavedAt = m.now().UTC()
			recCopy = sess.record
			shouldSave = true
		}
	}
	linesCount := sess.record.LinesCount
	sess.mu.Unlock()

	if shouldSave && m.store != nil {
		if err := m.store.SaveMeeting(recCopy); err != nil {
			m.logf("feishu-bots [%s]: flush active meeting %s state on shutdown failed: %v", sess.bot.ID, recCopy.ID, err)
		}
	}
	sess.closeBusArbiter()
	m.logf("feishu-bots [%s]: detached active meeting %s (meeting_id=%s, lines=%d) for process shutdown",
		sess.bot.ID, sess.record.ID, sess.record.MeetingID, linesCount)
}

func (m *Manager) finalize(sess *activeSession) {
	m.finalizeWithReason(sess, sess.currentEndReason())
}

func (m *Manager) finalizeWithReason(sess *activeSession, reason string) {
	// Acquire persistMu first so any in-flight ingestActivity / handlePoll* / Q&A
	// state save completes before we mark finalized and snapshot the final record.
	sess.persistMu.Lock()
	sess.mu.Lock()
	if sess.finalized || sess.detached {
		sess.mu.Unlock()
		sess.persistMu.Unlock()
		return
	}
	sess.finalized = true
	if sanitized := sanitizeEndReason(reason); sanitized != "" {
		if sess.endReason == "" {
			sess.endReason = sanitized
		}
	}
	effectiveReason := sanitizeEndReason(sess.endReason)
	if effectiveReason == "" {
		effectiveReason = "unknown"
	}
	lines := formatTranscriptLines(sess.transcript)
	rec := sess.record
	rec.EndReason = effectiveReason
	rec.EndConfirmed = sess.endConfirmed
	botOpenID := sess.botOpenID
	participants := sess.participants.clone()
	for _, e := range sess.transcript {
		participants.record(e.Speaker, e.SpeakerOpenID, botOpenID)
		for _, mt := range e.Mentions {
			participants.record(mt.Name, mt.OpenID, botOpenID)
		}
	}
	sess.mu.Unlock()
	// Persist the distinction between a confirmed end and a local leave
	// before updating the ledger or sending the leave request.
	if m.store != nil {
		if err := m.store.SaveMeeting(rec); err != nil {
			m.logf("feishu-bots: save meeting end intent failed: %v", err)
		}
	}
	m.recordCalendarEnd(rec)
	sess.persistMu.Unlock()
	// Terminalize the bus and egress arbiter before leaving: queued non-terminal
	// role speech is canceled, new submissions fail closed, and the lease
	// generation is recorded as terminal for late callers.
	if sess.bus != nil {
		sess.bus.closeTerminal()
	}
	if sess.arbiter != nil {
		sess.arbiter.beginTerminal(effectiveReason)
	}
	m.markLeaseTerminal(sess.leaseGen)
	sess.cancel()

	if sess.client != nil && strings.TrimSpace(rec.MeetingID) != "" {
		m.leaveWithRetry(sess.client, rec)
	}

	rec.Status = "ended"
	rec.EndedAt = m.now().UTC()
	if len(lines) > rec.LinesCount {
		rec.LinesCount = len(lines)
	}

	// Persist an authoritative role summary that was already sent before the
	// terminal transition even when there are no transcript lines or no Hub
	// client available for automatic summary generation.
	sentRoleSummary := ""
	if sess.arbiter != nil {
		sentRoleSummary = sess.arbiter.sentAuthoritativeSummaryText()
		if sentRoleSummary != "" {
			rec.Summary = sentRoleSummary
		}
	}

	if len(lines) > 0 && m.hub != nil && m.hub.Ready() {
		// SingleAuthoritativeFinalization: at most one summary per meeting.
		// A role summary already sent pre-terminal owns the single slot; an
		// unsent queued summary was canceled by beginTerminal above and frees it.
		if sentRoleSummary != "" || (sess.arbiter != nil && !sess.arbiter.claimAuthoritativeSummary()) {
			m.logf("feishu-bots [%s]: meeting %s final summary skipped (summary already sent or claimed)", sess.bot.ID, rec.MeetingID)
		} else {
			sum, err := m.generateAndDeliverSummary(rec, sess.bot, sess.client, lines, participants, botOpenID)
			if err != nil {
				safeErr := proactive.SanitizeOutbound(err.Error())
				m.logf("feishu-bots [%s]: meeting %s summary failed: %s", sess.bot.ID, rec.MeetingID, safeErr)
				rec.Error = truncateError("summary: " + safeErr)
			} else if sum != "" {
				rec.Summary = sum
				if strings.HasPrefix(rec.Error, "summary: ") || strings.HasPrefix(rec.Error, "poll: ") {
					rec.Error = ""
				}
			}
		}
	}

	if m.store != nil {
		sess.persistMu.Lock()
		err := m.store.SaveMeeting(rec)
		sess.persistMu.Unlock()
		if err != nil {
			m.logf("feishu-bots [%s]: save finalized meeting %s failed: %v", sess.bot.ID, rec.ID, err)
		}
	}
}

// isTransientHubSummaryError reports whether a Hub summary StartConversation or
// WaitForAnswer error is a transient rolling-restart / gateway / transport failure
// that should be retried with bounded backoff.
func isTransientHubSummaryError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	lower := strings.ToLower(err.Error())
	for _, marker := range []string{
		"http 502",
		"http 503",
		"http 504",
		"bad gateway",
		"service unavailable",
		"gateway timeout",
		"launchers_pending",
		"probe did not answer",
		"connection refused",
		"connection reset by peer",
		"broken pipe",
		"unexpected eof",
		": eof",
		"conversation ended with status error",
		"conversation ended with status failed",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (m *Manager) generateAndDeliverSummary(
	rec store.MeetingRecord,
	bot store.BotConfig,
	client *feishu.Client,
	lines []string,
	participants *participantDirectory,
	botOpenID string,
) (string, error) {
	summaryPrompt := strings.TrimSpace(bot.Meeting.SummaryPrompt)
	if summaryPrompt == "" {
		summaryPrompt = "Summarize this Feishu meeting concisely with key conclusions, open questions, and action items."
	}
	var sb strings.Builder
	if strings.TrimSpace(bot.SystemPrompt) != "" {
		sb.WriteString("<bot-system-prompt>\n")
		sb.WriteString(strings.TrimSpace(bot.SystemPrompt))
		sb.WriteString("\n</bot-system-prompt>\n\n")
	}
	sb.WriteString(fmt.Sprintf("Meeting Topic: %s\nBot: %s\n\n%s\n\n<meeting-transcript>\n", rec.Topic, bot.Name, summaryPrompt))
	joined := strings.Join(lines, "\n")
	if len(joined) > 24000 {
		cut := len(joined) - 24000
		for cut < len(joined) && !utf8StartByte(joined[cut]) {
			cut++
		}
		joined = joined[cut:]
	}
	sb.WriteString(joined)
	sb.WriteString("\n</meeting-transcript>")

	pollEvery := m.summaryPollEvery
	if pollEvery <= 0 {
		pollEvery = defaultSummaryPollEvery
	}

	// Bind summary generation to shutdownCtx so plugin shutdown aborts retry sleeps cleanly
	// instead of blocking teardown, while capping overall work to 4 minutes.
	parentCtx := m.currentShutdownContext()
	sctx, scancel := context.WithTimeout(parentCtx, 4*time.Minute)
	defer scancel()

	sumReq := hub.StartRequest{
		Prompt:    sb.String(),
		Space:     firstNonEmpty(bot.Meeting.Space, bot.Space),
		Launcher:  firstNonEmpty(bot.Meeting.Launcher, bot.Launcher),
		MachineID: bot.MachineID,
		Model:     strings.TrimSpace(bot.Meeting.Model),
		Effort:    strings.TrimSpace(bot.Meeting.Effort),
	}

	maxAttempts := m.summaryRetryMaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = defaultSummaryRetryMaxAttempts
	}
	backoff := m.summaryRetryInitialWait
	if backoff <= 0 {
		backoff = defaultSummaryRetryInitialWait
	}
	maxWait := m.summaryRetryMaxWait
	if maxWait <= 0 {
		maxWait = defaultSummaryRetryMaxWait
	}

	// Also guard against a transient launcher/session crash right after StartConversation
	// succeeds during a rolling cutover (e.g. "conversation ended with status error/failed").
	var ans string
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		var (
			ref hub.SessionRef
			err error
		)
		ref, err = m.hub.StartConversation(sctx, sumReq)
		if err != nil && sumReq.Effort != "" && isUnsupportedStartEffortError(err) {
			m.logf("feishu-bots [%s]: meeting %s summary launcher rejected effort=%q (%v); retrying without explicit effort", bot.ID, rec.MeetingID, sumReq.Effort, err)
			sumReq.Effort = ""
			ref, err = m.hub.StartConversation(sctx, sumReq)
		}
		if err != nil {
			if attempt >= maxAttempts || !isTransientHubSummaryError(err) || sctx.Err() != nil {
				return "", fmt.Errorf("StartConversation: %w", err)
			}
			wait := min(backoff, maxWait)
			m.logf("feishu-bots [%s]: meeting %s summary StartConversation transient error (attempt %d/%d, retry in %s): %v",
				bot.ID, rec.MeetingID, attempt, maxAttempts, wait, err)
			if sleepErr := sleepWithContext(sctx, wait); sleepErr != nil {
				return "", fmt.Errorf("StartConversation: %w", err)
			}
			backoff = min(backoff*2, maxWait)
			continue
		}

		ans, err = m.hub.WaitForAnswer(sctx, ref, "", pollEvery, nil)
		if err == nil {
			break
		}
		if attempt >= maxAttempts || !isTransientHubSummaryError(err) || sctx.Err() != nil {
			return "", fmt.Errorf("WaitForAnswer: %w", err)
		}
		wait := min(backoff, maxWait)
		m.logf("feishu-bots [%s]: meeting %s summary WaitForAnswer transient error (attempt %d/%d, retry in %s): %v",
			bot.ID, rec.MeetingID, attempt, maxAttempts, wait, err)
		if sleepErr := sleepWithContext(sctx, wait); sleepErr != nil {
			return "", fmt.Errorf("WaitForAnswer: %w", err)
		}
		backoff = min(backoff*2, maxWait)
	}
	targetChatID := ""
	for _, candidate := range []string{strings.TrimSpace(rec.SummaryChatID), strings.TrimSpace(bot.Meeting.SummaryChatID)} {
		if candidate != "" && feishu.ValidChatID(candidate) {
			targetChatID = candidate
			break
		}
	}
	ownerOpenID := strings.TrimSpace(bot.OwnerOpenID)

	if (targetChatID != "" || ownerOpenID != "") && client != nil {
		// Best-effort post-meeting participant lookup fills in silent attendees who
		// never spoke in captions. Failures (permission, 404, ended-state) degrade
		// silently without blocking delivery or polluting rec.Error.
		dir := participants.clone()
		if mid := strings.TrimSpace(rec.MeetingID); mid != "" {
			pctx, pcancel := context.WithTimeout(sctx, 10*time.Second)
			if fetched, ferr := client.GetMeetingParticipants(pctx, mid); ferr == nil {
				for _, p := range fetched {
					if p.IsBot {
						continue
					}
					dir.record(p.Name, p.OpenID, botOpenID)
				}
			} else {
				m.logf("feishu-bots [%s]: meeting %s best-effort participant lookup skipped: %v", bot.ID, mid, ferr)
			}
			pcancel()
		}
		mentionMap := dir.resolvedMap(botOpenID)
		ownerCardMarkdown := feishu.RenderCardMentions(ans, mentionMap)
		if targetChatID != "" {
			// Sanitize secrets, credentials, and local filesystem paths before posting to a shared group.
			groupSummary := proactive.SanitizeOutbound(ans)
			groupTopic := proactive.SanitizeOutbound(rec.Topic)
			groupCardMarkdown := feishu.RenderCardMentions(groupSummary, mentionMap)
			groupCard := feishu.BuildMarkdownCard("会议纪要 · "+groupTopic, "green", groupCardMarkdown)
			if _, serr := client.SendMessage(sctx, "chat_id", targetChatID, "interactive", groupCard, "mt-sum-"+rec.ID); serr != nil {
				safeErr := proactive.SanitizeOutbound(serr.Error())
				m.logf("feishu-bots [%s]: meeting %s send summary card to group %s failed (%s); falling back to owner DM", bot.ID, rec.MeetingID, targetChatID, safeErr)
				if ownerOpenID != "" {
					fallbackMarkdown := fmt.Sprintf("> ⚠️ 群聊 `%s` 投递会议纪要失败，已自动降级为私聊发送。\n\n%s", targetChatID, ownerCardMarkdown)
					fallbackCard := feishu.BuildMarkdownCard("会议纪要 · "+rec.Topic, "green", fallbackMarkdown)
					if _, ferr := client.SendMessage(sctx, "open_id", ownerOpenID, "interactive", fallbackCard, "mt-sum-"+rec.ID+"-fb"); ferr != nil {
						m.logf("feishu-bots [%s]: meeting %s fallback send summary card to owner failed: %s", bot.ID, rec.MeetingID, proactive.SanitizeOutbound(ferr.Error()))
					}
				}
			}
		} else if ownerOpenID != "" {
			card := feishu.BuildMarkdownCard("会议纪要 · "+rec.Topic, "green", ownerCardMarkdown)
			if _, serr := client.SendMessage(sctx, "open_id", ownerOpenID, "interactive", card, "mt-sum-"+rec.ID); serr != nil {
				m.logf("feishu-bots [%s]: meeting %s send summary card to owner failed: %s", bot.ID, rec.MeetingID, proactive.SanitizeOutbound(serr.Error()))
			}
		}
	}
	return ans, nil
}

// matchWakeTrigger enforces strict wake-only triggering:
//   - For in-meeting chat messages: requires an explicit bot @mention, "@<name/keyword>",
//     or a match against configured WakeKeywords (falling back to bot name/app name).
//   - For live speech captions: requires an explicit match against configured WakeKeywords
//     (falling back to bot name/app name when WakeKeywords is empty).
func matchWakeTrigger(bot store.BotConfig, botOpenID, botAppName string, ev feishu.MeetingActivityEvent, rawText string) (string, bool) {
	keywords := effectiveWakeKeywords(bot, botAppName)
	botNames := uniqueNonEmpty(bot.Name, botAppName)

	var mentionKeys []string
	mentionedBot := false
	for _, mt := range ev.Mentions {
		if mt.Key != "" {
			mentionKeys = append(mentionKeys, mt.Key)
		}
		if botOpenID != "" && mt.OpenID != "" && strings.EqualFold(mt.OpenID, botOpenID) {
			mentionedBot = true
			continue
		}
		if mt.Name != "" {
			for _, candidate := range append(append([]string(nil), botNames...), keywords...) {
				if normalizeWakeText(mt.Name) == normalizeWakeText(candidate) {
					mentionedBot = true
					break
				}
			}
		}
	}

	cleaned := feishu.StripMentionKeys(rawText, mentionKeys)
	if cleaned == "" {
		cleaned = strings.TrimSpace(rawText)
	}

	if ev.IsChat {
		if mentionedBot {
			return cleaned, true
		}
		for _, candidate := range append(append([]string(nil), botNames...), keywords...) {
			if containsAtAddress(rawText, candidate) {
				return cleaned, true
			}
		}
		for _, kw := range keywords {
			if containsWakeKeyword(cleaned, kw) {
				return cleaned, true
			}
		}
		return "", false
	}

	// Live caption / transcript line: trigger ONLY on explicit wake keyword match.
	for _, kw := range keywords {
		if containsWakeKeyword(cleaned, kw) {
			return cleaned, true
		}
	}
	return "", false
}

func effectiveWakeKeywords(bot store.BotConfig, botAppName string) []string {
	if len(bot.Meeting.WakeKeywords) > 0 {
		return uniqueNonEmpty(bot.Meeting.WakeKeywords...)
	}
	return uniqueNonEmpty(bot.Name, botAppName)
}

func containsAtAddress(text, target string) bool {
	normTarget := normalizeWakeText(target)
	if normTarget == "" {
		return false
	}
	lower := strings.ToLower(strings.ReplaceAll(text, "＠", "@"))
	for idx := strings.IndexByte(lower, '@'); idx >= 0; {
		rest := strings.TrimSpace(lower[idx+1:])
		normRest := normalizeWakeText(rest)
		if strings.HasPrefix(normRest, normTarget) {
			after := normRest[len(normTarget):]
			if after == "" || !isASCIIWordRune(firstRune(after)) || !isPureASCIIWord(normTarget) {
				return true
			}
		}
		next := strings.IndexByte(lower[idx+1:], '@')
		if next < 0 {
			break
		}
		idx = idx + 1 + next
	}
	return false
}

func containsWakeKeyword(text, keyword string) bool {
	normText := normalizeWakeText(text)
	normKW := normalizeWakeText(keyword)
	if normText == "" || normKW == "" {
		return false
	}
	if !isPureASCIIWord(normKW) {
		return strings.Contains(normText, normKW)
	}
	// Pure ASCII word wake keywords require word boundaries so e.g. "bot" never matches "robot" or "both".
	offset := 0
	for {
		pos := strings.Index(normText[offset:], normKW)
		if pos < 0 {
			return false
		}
		start := offset + pos
		end := start + len(normKW)
		leftOK := start == 0 || !isASCIIWordRune(lastRune(normText[:start]))
		rightOK := end == len(normText) || !isASCIIWordRune(firstRune(normText[end:]))
		if leftOK && rightOK {
			return true
		}
		offset = start + len(normKW)
		if offset >= len(normText) {
			return false
		}
	}
}

// normalizeWakeText lowercases text, strips common punctuation and normalizes whitespace
// so wake matching tolerates ASR punctuation differences (e.g. "Hey, Persona:" vs "hey persona").
func normalizeWakeText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	prevSpace := true
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	return strings.TrimSpace(b.String())
}

func isPureASCIIWord(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r > unicode.MaxASCII || !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == ' ') {
			return false
		}
	}
	return true
}

func isASCIIWordRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_'
}

func firstRune(s string) rune {
	for _, r := range s {
		return r
	}
	return 0
}

func lastRune(s string) rune {
	var last rune
	for _, r := range s {
		last = r
	}
	return last
}

func activityFingerprint(speaker, text string, isChat bool) string {
	return normalizeWakeText(speaker) + "|" + normalizeWakeText(text) + "|" + fmt.Sprint(isChat)
}

// participantLifecycleFingerprint scopes deduplication to the specific
// participant lifecycle action and attendee. It prefers the stable open ID and
// falls back to the normalized speaker name when the open ID is absent.
func participantLifecycleFingerprint(ev feishu.MeetingActivityEvent) string {
	participant := strings.ToLower(strings.TrimSpace(ev.SpeakerOpenID))
	if participant == "" {
		participant = normalizeWakeText(ev.SpeakerName)
	}
	activity := strings.ToLower(strings.TrimSpace(ev.ActivityType))
	return "participant-lifecycle|" + activity + "|" + participant
}

func formatTranscriptLines(entries []transcriptEntry) []string {
	lines := make([]string, 0, len(entries))
	for _, e := range entries {
		text := strings.TrimSpace(e.Text)
		if text == "" {
			continue
		}
		prefix := ""
		if e.IsChat {
			prefix = "[chat] "
		}
		if strings.TrimSpace(e.Speaker) != "" {
			lines = append(lines, prefix+strings.TrimSpace(e.Speaker)+": "+text)
		} else {
			lines = append(lines, prefix+text)
		}
	}
	return lines
}

func formatBoundedTranscript(entries []transcriptEntry, maxChars int) string {
	lines := formatTranscriptLines(entries)
	joined := strings.Join(lines, "\n")
	if maxChars > 0 && len(joined) > maxChars {
		// Trim from the oldest end on a clean UTF-8 rune boundary.
		cut := len(joined) - maxChars
		for cut < len(joined) && !utf8StartByte(joined[cut]) {
			cut++
		}
		joined = joined[cut:]
		if nl := strings.IndexByte(joined, '\n'); nl >= 0 && nl < len(joined)-1 {
			joined = joined[nl+1:]
		}
	}
	return strings.TrimSpace(joined)
}

func utf8StartByte(b byte) bool {
	return (b & 0xc0) != 0x80
}

func buildMeetingQAInitialPrompt(bot store.BotConfig, rec store.MeetingRecord, window []transcriptEntry, speaker, question string) string {
	var sb strings.Builder
	sb.WriteString("<persona-context kind=\"instructions\" title=\"Feishu Meeting Q&A (Read-Only)\">\n")
	sb.WriteString(fmt.Sprintf("You are operating as Feishu meeting bot %q (bot_id=%s) inside a dedicated, isolated non-main conversation for meeting_id=%s.\n", bot.Name, bot.ID, rec.MeetingID))
	if strings.TrimSpace(rec.Topic) != "" {
		sb.WriteString("Meeting Topic: " + strings.TrimSpace(rec.Topic) + "\n")
	}
	sb.WriteString("\n[Strict Read-Only In-Meeting Guardrails]\n")
	sb.WriteString("- Answer ONLY the explicit in-meeting question using read-only lookup, reasoning, and summarization.\n")
	sb.WriteString("- NEVER modify files, write databases, run mutating/state-changing shell commands, send external messages/emails, create or edit tickets/PRs, or trigger deployments or side effects.\n")
	sb.WriteString("- If the speaker asks for any write action or external mutation, politely state that live meeting Q&A is strictly read-only and suggest handling it outside the meeting.\n")
	sb.WriteString("- Respond in concise plain text suitable for a Feishu meeting chat box (short paragraphs or brief bullets; avoid large tables, long code fences, or verbose Markdown decoration).\n")
	sb.WriteString("- NEVER expose local filesystem paths, credentials, API keys, tokens, or internal secrets.\n")
	sb.WriteString("- Ground answers in the meeting transcript and verified read-only facts; if uncertain, say so briefly.\n")
	if strings.TrimSpace(bot.SystemPrompt) != "" {
		sb.WriteString("\n[Bot Dedicated System Prompt]\n")
		sb.WriteString(strings.TrimSpace(bot.SystemPrompt))
		sb.WriteString("\n")
	}
	sb.WriteString("</persona-context>\n\n")

	if transcript := formatBoundedTranscript(window, maxInitialTranscriptChars); transcript != "" {
		sb.WriteString("<meeting-transcript-window>\n")
		sb.WriteString(transcript)
		sb.WriteString("\n</meeting-transcript-window>\n\n")
	}

	writeQuestionBlock(&sb, speaker, question)
	return sb.String()
}

func buildMeetingQAFollowUpPrompt(delta []transcriptEntry, speaker, question string) string {
	var sb strings.Builder
	if transcript := formatBoundedTranscript(delta, maxFollowUpTranscriptChar); transcript != "" {
		sb.WriteString("<incremental-meeting-transcript>\n")
		sb.WriteString(transcript)
		sb.WriteString("\n</incremental-meeting-transcript>\n\n")
	}
	writeQuestionBlock(&sb, speaker, question)
	sb.WriteString("\nReminder: stay strictly read-only and reply in concise plain text for the meeting chat.")
	return sb.String()
}

func writeQuestionBlock(sb *strings.Builder, speaker, question string) {
	if strings.TrimSpace(speaker) != "" {
		sb.WriteString(fmt.Sprintf("<meeting-question speaker=%q>\n", strings.TrimSpace(speaker)))
	} else {
		sb.WriteString("<meeting-question>\n")
	}
	sb.WriteString(strings.TrimSpace(question))
	sb.WriteString("\n</meeting-question>")
}

var (
	mdCodeFenceRe = regexp.MustCompile("(?m)^```[a-zA-Z0-9_-]*\\s*$")
	mdHeadingRe   = regexp.MustCompile(`(?m)^#{1,6}\s+`)
	mdBoldRe      = regexp.MustCompile(`\*\*([^*]+)\*\*|__([^_]+)__`)
	mdLinkRe      = regexp.MustCompile(`\[([^\]]+)\]\(([^)]+)\)`)
	multiBlankRe  = regexp.MustCompile(`\n{3,}`)
)

// FormatMeetingReply sanitizes outbound secrets/local paths, strips noisy Markdown
// formatting for Feishu meeting chat readability, and truncates safely.
func FormatMeetingReply(raw string) string {
	cleaned := proactive.SanitizeOutbound(raw)
	if cleaned == "" || proactive.IsNoReply(cleaned) {
		return ""
	}
	cleaned = mdCodeFenceRe.ReplaceAllString(cleaned, "")
	cleaned = mdHeadingRe.ReplaceAllString(cleaned, "")
	cleaned = mdBoldRe.ReplaceAllString(cleaned, "$1$2")
	cleaned = mdLinkRe.ReplaceAllString(cleaned, "$1 ($2)")
	cleaned = strings.ReplaceAll(cleaned, "`", "")
	cleaned = multiBlankRe.ReplaceAllString(cleaned, "\n\n")
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" {
		return ""
	}
	runes := []rune(cleaned)
	if len(runes) > maxMeetingReplyRunes {
		cleaned = strings.TrimSpace(string(runes[:maxMeetingReplyRunes])) + "…"
	}
	return cleaned
}

func uniqueNonEmpty(vals ...string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range vals {
		s := strings.TrimSpace(v)
		if s == "" {
			continue
		}
		key := strings.ToLower(s)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, s)
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
