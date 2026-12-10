package meetingbot

import (
	"context"
	"errors"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

const (
	defaultPollInterval       = 3 * time.Second
	defaultStatusPollInterval = 20 * time.Second
	defaultUploadInterval     = 30 * time.Second
	defaultAloneTimeout       = 2 * time.Minute
	defaultInactivityTimeout  = 15 * time.Minute
	defaultMaxDuration        = 4 * time.Hour
	defaultEventsPageSize     = 50
	meetingCallTimeout        = 15 * time.Second
	wrapUpTimeout             = 15 * time.Second
	maxPagesPerPoll           = 20
)

// meetingClient matches botport.MeetingClient structurally so this module never imports botport.
type meetingClient = interface {
	AppID() string
	Domain() string
	BotInfo(ctx context.Context) (botcard.BotInfo, error)
	BotJoin(ctx context.Context, meetingNo, callID string) (string, error)
	BotLeave(ctx context.Context, meetingID string) error
	BotEvents(ctx context.Context, meetingID, pageToken string, pageSize int) (larkmeetingwire.EventsPage, error)
	MeetingGet(ctx context.Context, meetingID string) (larkmeetingwire.MeetingInfo, error)
	RealtimeEndpoint(ctx context.Context, meetingID string) (larkmeetingwire.RealtimeEndpoint, error)
	ReadSharedDoc(ctx context.Context, rawURL string, objType larkmeetingwire.DocObjType, token larkmeetingwire.DocToken) (larkmeetingwire.SharedDoc, error)
	Resource(ctx context.Context, messageID, key, kind string, limit int64) ([]byte, string, error)
	Send(ctx context.Context, idType, id, msgType, content, uuid string) (string, error)
	SendUser(ctx context.Context, openID, msgType, content, uuid string) (messageID, chatID string, err error)
	UpdateCard(ctx context.Context, messageID, card string) error
	UserName(ctx context.Context, openID string) (string, error)
}

// meetingAudioConn matches botport.MeetingAudioConn structurally so this module never imports botport.
type meetingAudioConn = interface {
	Read(ctx context.Context) (isBinary bool, data []byte, err error)
	WriteText(ctx context.Context, data []byte) error
	WriteBinary(ctx context.Context, data []byte) error
	Close() error
}

// meetingVoiceConn matches botport.MeetingVoiceConn structurally so this module never imports botport.
type meetingVoiceConn = interface {
	Read(ctx context.Context) (isBinary bool, data []byte, err error)
	WriteText(ctx context.Context, data []byte) error
	WriteBinary(ctx context.Context, data []byte) error
	Close() error
}

// Host is what the Lark meeting service asks of the extension manager (matching botport.MeetingHost).
type Host interface {
	BotClient() (client meetingClient, ownerOpenID, ownerChatID, botOpenID string, ok bool)
	MeetingsEnabled() bool
	Capture() recordingwire.Capture
	HasMeetingAudio(kind string) bool
	DialMeetingAudio(ctx context.Context, kind string) (meetingAudioConn, error)
	DialVoice(ctx context.Context) (meetingVoiceConn, error)
	MeetingPreferences(ctx context.Context) (transcription, attendance string)
	RunContext() context.Context
	Logf(format string, args ...any)
	UserLang() i18n.Lang
	UserLocation() *time.Location
	WebBase() string
	DecorateOwnerCard(ctx context.Context, cardJSON string) string
	Audit(ctx context.Context, action string, detail map[string]any)
	IsMember() bool
}

// Service manages concurrent Feishu / Lark meeting sessions behind botport.MeetingService.
type Service struct {
	host Host

	mu                 sync.Mutex
	runCtx             context.Context
	byMeetingNo        map[string]*session
	byMeetingID        map[string]*session
	cards              map[string]*cardRecord
	cachedBotID        string
	pollInterval       time.Duration
	statusPollInterval time.Duration
	statusPollCustom   bool
	uploadInterval     time.Duration
	aloneTimeout       time.Duration
	inactivityTimeout  time.Duration
	maxDuration        time.Duration
	cardInterval       time.Duration
	cardRetryDelays    []time.Duration
	eventsPageSize     int
	audioRetry         time.Duration
	realtimeGrace      time.Duration
	realtimeRefused    []time.Duration
	voiceOutdated      []time.Duration
	voiceRetry         time.Duration
	voiceRoomPoll      time.Duration
	now                func() time.Time

	// owners: the meetings whose owner was asked to authorize realtime audio (owner_identity.go).
	owners ownerAsked

	startOnce sync.Once
	wg        sync.WaitGroup
}

// NewService constructs a meeting session service bound to host. A nil host is safe and behaves as a no-op.
func NewService(host Host) *Service {
	s := &Service{
		host:               host,
		byMeetingNo:        map[string]*session{},
		byMeetingID:        map[string]*session{},
		cards:              map[string]*cardRecord{},
		pollInterval:       defaultPollInterval,
		statusPollInterval: defaultStatusPollInterval,
		uploadInterval:     defaultUploadInterval,
		aloneTimeout:       defaultAloneTimeout,
		inactivityTimeout:  defaultInactivityTimeout,
		maxDuration:        defaultMaxDuration,
		cardInterval:       defaultCardInterval,
		eventsPageSize:     defaultEventsPageSize,
		audioRetry:         audioRetryBaseDelay,
		realtimeGrace:      defaultRealtimeJoinGrace,
		realtimeRefused:    defaultRealtimeRefusedDelays,
		voiceOutdated:      defaultVoiceOutdatedDelays,
		now:                time.Now,
	}
	if host != nil {
		s.ensureMinutesHandler(host.Capture())
	}
	return s
}

func (s *Service) ensureMinutesHandler(capPort recordingwire.Capture) {
	if s == nil || capPort == nil {
		return
	}
	capPort.RegisterMinutesHandler(recordingwire.CaptureKindLark, s.OnMinutesReady)
}

// SetIntervals overrides the event poll and device-text upload intervals (primarily for tests).
// Zero or negative values keep the current interval. When poll is shortened below the default
// poll interval and no explicit status poll interval was set, the status poll interval shrinks
// alongside it so existing tests that only tune SetIntervals observe status changes promptly.
func (s *Service) SetIntervals(poll, upload time.Duration) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if poll > 0 {
		s.pollInterval = poll
		if !s.statusPollCustom && poll < defaultPollInterval && poll < s.statusPollInterval {
			s.statusPollInterval = poll
		}
	}
	if upload > 0 {
		s.uploadInterval = upload
	}
}

// SetStatusPollInterval overrides the periodic MeetingGet status poll interval (primarily for tests).
// Zero or negative values keep the current interval.
func (s *Service) SetStatusPollInterval(d time.Duration) {
	if s == nil || d <= 0 {
		return
	}
	s.mu.Lock()
	s.statusPollInterval = d
	s.statusPollCustom = true
	s.mu.Unlock()
}

// SetAutoLeaveTimeouts overrides the alone, inactivity, and hard total-duration timeouts (for tests).
// Zero keeps the current value; a negative duration disables that rule.
func (s *Service) SetAutoLeaveTimeouts(alone, inactivity, maxDuration time.Duration) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if alone != 0 {
		s.aloneTimeout = max(alone, 0)
	}
	if inactivity != 0 {
		s.inactivityTimeout = max(inactivity, 0)
	}
	if maxDuration != 0 {
		s.maxDuration = max(maxDuration, 0)
	}
}

// SetClock overrides the service clock (primarily for tests). Nil restores time.Now.
func (s *Service) SetClock(now func() time.Time) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if now == nil {
		s.now = time.Now
		return
	}
	s.now = now
}

// Wait blocks until all active meeting session goroutines have finished or ctx is canceled.
func (s *Service) Wait(ctx context.Context) error {
	if s == nil {
		return nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.wg.Wait()
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) clock() time.Time {
	s.mu.Lock()
	fn := s.now
	s.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return time.Now()
}

// SetAudioRetryDelay overrides the reconnect backoff when the meeting_audio stream ends unexpectedly (for tests).
func (s *Service) SetAudioRetryDelay(d time.Duration) {
	if s == nil || d <= 0 {
		return
	}
	s.mu.Lock()
	s.audioRetry = d
	s.mu.Unlock()
}

func (s *Service) audioRetryDelay() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.audioRetry
}

// SetRealtimeRefusal overrides, for tests, how long after the join a realtime-endpoint refusal is taken for the join
// race (a negative grace: none) and the waits before probing a refused meeting again (the last repeats). Zero and
// empty keep the current values.
func (s *Service) SetRealtimeRefusal(grace time.Duration, delays ...time.Duration) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if grace != 0 {
		s.realtimeGrace = max(grace, 0)
	}
	if len(delays) > 0 {
		s.realtimeRefused = slices.Clone(delays)
	}
}

func (s *Service) realtimeJoinGrace() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.realtimeGrace
}

// realtimeRefusedDelay is the wait before the probe after n earlier refusals in a row (n from 0), capped at the last.
func (s *Service) realtimeRefusedDelay(n int) time.Duration {
	s.mu.Lock()
	delays := s.realtimeRefused
	s.mu.Unlock()
	if len(delays) == 0 {
		delays = defaultRealtimeRefusedDelays
	}
	return delays[min(max(n, 0), len(delays)-1)]
}

// SetVoiceOutdatedDelays overrides, for tests, the waits before asking an outdated voice extension again (the last
// repeats). Empty keeps the current values.
func (s *Service) SetVoiceOutdatedDelays(delays ...time.Duration) {
	if s == nil || len(delays) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.voiceOutdated = slices.Clone(delays)
}

// voiceOutdatedDelay is the wait before the next voice call after n earlier answers in a row without continuous
// meeting mode (n from 0), capped at the last.
func (s *Service) voiceOutdatedDelay(n int) time.Duration {
	s.mu.Lock()
	delays := s.voiceOutdated
	s.mu.Unlock()
	if len(delays) == 0 {
		delays = defaultVoiceOutdatedDelays
	}
	return delays[min(max(n, 0), len(delays)-1)]
}

func (s *Service) intervals() (poll, upload, status time.Duration, pageSize int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pollInterval, s.uploadInterval, s.statusPollInterval, s.eventsPageSize
}

func (s *Service) autoLeaveTimeouts() (alone, inactivity, maxDuration time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.aloneTimeout, s.inactivityTimeout, s.maxDuration
}

func (s *Service) logf(format string, args ...any) {
	if s != nil && s.host != nil {
		s.host.Logf(format, args...)
	}
}

func (s *Service) baseContext(fallback context.Context) context.Context {
	s.mu.Lock()
	ctx := s.runCtx
	s.mu.Unlock()
	if ctx != nil {
		return ctx
	}
	if s.host != nil {
		if hctx := s.host.RunContext(); hctx != nil {
			return hctx
		}
	}
	if fallback != nil {
		return fallback
	}
	return context.Background()
}

// Start records the lifecycle context and recovers any unfinished Lark captures from before a restart.
func (s *Service) Start(ctx context.Context) {
	if s == nil || s.host == nil {
		return
	}
	if ctx == nil {
		ctx = s.host.RunContext()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.startOnce.Do(func() {
		s.mu.Lock()
		s.runCtx = ctx
		s.mu.Unlock()
		s.ensureMinutesHandler(s.host.Capture())
		s.recoverActive(ctx)
	})
}

// OnInvite joins an accepted owner meeting invitation and runs its capture session until the meeting ends.
func (s *Service) OnInvite(ctx context.Context, inv larkmeetingwire.Invite) {
	if s == nil || s.host == nil {
		return
	}
	if !s.host.MeetingsEnabled() || s.host.IsMember() {
		return
	}
	client, ownerOpenID, _, hostBotOpenID, ok := s.host.BotClient()
	if !ok || client == nil {
		s.logf("meetingbot: ignoring invite because Feishu bot client is unavailable")
		return
	}
	if ownerOpenID != "" && inv.InviterOpenID != "" && string(inv.InviterOpenID) != ownerOpenID {
		s.logf("meetingbot: ignoring invite from non-owner")
		return
	}
	meetingNo := strings.TrimSpace(inv.MeetingNo)
	if meetingNo == "" {
		s.logf("meetingbot: ignoring invite without meeting_no")
		return
	}
	capPort := s.host.Capture()
	if capPort == nil {
		s.logf("meetingbot: ignoring invite because recording capture port is unavailable")
		return
	}
	s.ensureMinutesHandler(capPort)

	runCtx := s.baseContext(ctx)
	if runCtx.Err() != nil {
		return
	}

	// Reserve a slot by meeting_no (and invite meeting_id when present) before BotJoin so
	// duplicate concurrent invites collapse into one session.
	placeholder := newSession(s, client, capPort, meetingNo, strings.TrimSpace(string(inv.MeetingID)), strings.TrimSpace(inv.Topic))
	if !s.reserveSlot(placeholder) {
		s.logf("meetingbot: already active for meeting_no=%s", meetingNo)
		return
	}

	joinCtx, cancelJoin := context.WithTimeout(runCtx, meetingCallTimeout)
	liveMeetingID, err := client.BotJoin(joinCtx, meetingNo, string(inv.CallID))
	cancelJoin()
	if err != nil {
		s.releaseSlot(placeholder)
		s.logf("meetingbot: join failed meeting_no=%s: %v", meetingNo, err)
		return
	}
	liveMeetingID = strings.TrimSpace(liveMeetingID)
	if !s.bindMeetingID(placeholder, liveMeetingID) {
		s.releaseSlot(placeholder)
		s.logf("meetingbot: duplicate active session for meeting_id=%s", liveMeetingID)
		return
	}

	botOpenID := s.resolveBotOpenID(runCtx, client, hostBotOpenID, string(inv.BotOpenID))
	var existing *recordingwire.ActiveCapture
	if actives, err := capPort.ActiveCaptures(runCtx, recordingwire.CaptureKindLark); err == nil {
		recID := RecordingID(liveMeetingID)
		for i := range actives {
			if string(actives[i].ID) == recID {
				ac := actives[i]
				existing = &ac
				break
			}
		}
	}

	s.launchSession(runCtx, placeholder, inv, botOpenID, existing)
}

// OnEnded signals an active session that Feishu delivered vc.bot.meeting_ended_v1.
func (s *Service) OnEnded(_ context.Context, ended larkmeetingwire.Ended) {
	if s == nil {
		return
	}
	sess := s.findSession(strings.TrimSpace(string(ended.MeetingID)), strings.TrimSpace(ended.MeetingNo))
	if sess == nil {
		return
	}
	sess.requestEnd("meeting_ended_event")
}

func (s *Service) reserveSlot(sess *session) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess.meetingNo != "" {
		if existing, ok := s.byMeetingNo[sess.meetingNo]; ok {
			existing.setTopicIfEmpty(sess.topic)
			return false
		}
	}
	if sess.meetingID != "" {
		if existing, ok := s.byMeetingID[sess.meetingID]; ok {
			existing.setTopicIfEmpty(sess.topic)
			return false
		}
	}
	if sess.meetingNo != "" {
		s.byMeetingNo[sess.meetingNo] = sess
	}
	if sess.meetingID != "" {
		s.byMeetingID[sess.meetingID] = sess
	}
	return true
}

func (s *Service) bindMeetingID(sess *session, liveMeetingID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if liveMeetingID == "" {
		return false
	}
	if existing, ok := s.byMeetingID[liveMeetingID]; ok && existing != sess {
		return false
	}
	if sess.meetingID != "" && sess.meetingID != liveMeetingID {
		if s.byMeetingID[sess.meetingID] == sess {
			delete(s.byMeetingID, sess.meetingID)
		}
	}
	sess.mu.Lock()
	sess.meetingID = liveMeetingID
	sess.recordingID = RecordingID(liveMeetingID)
	sess.mu.Unlock()
	s.byMeetingID[liveMeetingID] = sess
	return true
}

func (s *Service) releaseSlot(sess *session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess.mu.Lock()
	mno, mid := sess.meetingNo, sess.meetingID
	sess.mu.Unlock()
	if mno != "" && s.byMeetingNo[mno] == sess {
		delete(s.byMeetingNo, mno)
	}
	if mid != "" && s.byMeetingID[mid] == sess {
		delete(s.byMeetingID, mid)
	}
}

func (s *Service) findSession(meetingID, meetingNo string) *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	if meetingID != "" {
		if sess, ok := s.byMeetingID[meetingID]; ok {
			return sess
		}
	}
	if meetingNo != "" {
		if sess, ok := s.byMeetingNo[meetingNo]; ok {
			return sess
		}
	}
	return nil
}

func (s *Service) resolveBotOpenID(ctx context.Context, client meetingClient, candidates ...string) string {
	for _, c := range candidates {
		if id := strings.TrimSpace(c); id != "" {
			s.mu.Lock()
			s.cachedBotID = id
			s.mu.Unlock()
			return id
		}
	}
	s.mu.Lock()
	cached := s.cachedBotID
	s.mu.Unlock()
	if cached != "" {
		return cached
	}
	infoCtx, cancel := context.WithTimeout(ctx, meetingCallTimeout)
	defer cancel()
	info, err := client.BotInfo(infoCtx)
	if err != nil {
		s.logf("meetingbot: BotInfo failed (self-echo filter inactive until known): %v", err)
		return ""
	}
	id := strings.TrimSpace(info.OpenID)
	if id != "" {
		s.mu.Lock()
		s.cachedBotID = id
		s.mu.Unlock()
	}
	return id
}

func (s *Service) resolveMeetingPreferences(ctx context.Context) (transcription, attendance string) {
	prefTr, prefAtt := "", ""
	if s.host != nil {
		prefTr, prefAtt = s.host.MeetingPreferences(ctx)
	}
	switch strings.ToLower(strings.TrimSpace(prefTr)) {
	case recordingwire.TranscriptionDevice:
		transcription = recordingwire.TranscriptionDevice
	default:
		if s.host != nil && s.host.HasMeetingAudio(string(recordingwire.CaptureKindLark)) {
			transcription = recordingwire.TranscriptionHub
		} else {
			transcription = recordingwire.TranscriptionDevice
		}
	}
	switch strings.ToLower(strings.TrimSpace(prefAtt)) {
	case recordingwire.AttendanceOff, recordingwire.AttendanceNotes,
		recordingwire.AttendanceListener, recordingwire.AttendanceParticipant:
		attendance = strings.ToLower(strings.TrimSpace(prefAtt))
	default:
		attendance = recordingwire.AttendanceListener
	}
	return transcription, attendance
}

func (s *Service) launchSession(
	runCtx context.Context,
	sess *session,
	inv larkmeetingwire.Invite,
	botOpenID string,
	existing *recordingwire.ActiveCapture,
) {
	now := s.clock().UTC()
	transcription, attendance := s.resolveMeetingPreferences(runCtx)

	sess.mu.Lock()
	sess.botOpenID = botOpenID
	sess.sessionOpenedAt = now
	sess.lastSpeechAt = now
	sess.lastStatusCheck = now
	if existing != nil {
		sess.seedFromActiveLocked(*existing, botOpenID, transcription, attendance)
	} else {
		sess.startedAt = now
		sess.joinedAt = now
		sess.transcription = transcription
		sess.attendance = attendance
		sess.clock = newCaptionClock(now)
	}
	if inv.InviterName != "" && (botOpenID == "" || string(inv.InviterOpenID) != botOpenID) {
		sess.addAttendeeLocked(inv.InviterName)
	}
	meetingID := sess.meetingID
	sess.mu.Unlock()

	// Best-effort initial meeting metadata (topic + participants).
	metaCtx, cancelMeta := context.WithTimeout(runCtx, meetingCallTimeout)
	if info, err := sess.client.MeetingGet(metaCtx, meetingID); err == nil {
		sess.applyMeetingInfo(info)
		if info.Status.IsEnded() {
			sess.requestEnd("meeting_status_ended")
		}
	} else if isTerminalMeetingError(err) {
		sess.requestEnd(terminalEndReason(err))
	}
	cancelMeta()

	// Initial recording upload establishes transcription mode (falling back to device if hub is not ready),
	// room attendance, calendar metadata, device="lark", and capture metadata.
	put, err := sess.uploadState(runCtx, false)
	if err != nil {
		s.logf("meetingbot: initial recording upload failed meeting_id=%s: %v", meetingID, err)
		s.leaveBestEffort(runCtx, sess.client, meetingID)
		s.releaseSlot(sess)
		return
	}
	if put.Status == recordingwire.RecordingExpired || put.Stopped {
		s.logf("meetingbot: recording %s unavailable after initial upload (status=%s stopped=%v); leaving", sess.recordingID, put.Status, put.Stopped)
		s.leaveBestEffort(runCtx, sess.client, meetingID)
		s.releaseSlot(sess)
		return
	}

	sess.mu.Lock()
	if put.Transcription != "" {
		sess.transcription = put.Transcription
	}
	effectiveTranscription := sess.transcription
	effectiveAttendance := sess.attendance
	recID := sess.recordingID
	sess.mu.Unlock()

	// Seed already-persisted artifacts and live log cursor on restart recovery / re-invite so
	// replayed events do not duplicate or unnecessarily re-fetch shared documents or live lines.
	if existing != nil {
		artCtx, cancelArt := context.WithTimeout(runCtx, meetingCallTimeout)
		if arts, err := sess.capture.Artifacts(artCtx, recID); err == nil && len(arts) > 0 {
			sess.mu.Lock()
			sess.seedArtifactsLocked(arts)
			sess.mu.Unlock()
		}
		if snap, err := sess.capture.LiveSnapshot(artCtx, recID); err == nil {
			sess.mu.Lock()
			sess.liveNext = snap.LiveLinesCount
			if sess.cardMessageID == "" && snap.CardMessageID != "" {
				sess.cardMessageID = string(snap.CardMessageID)
			}
			if sess.cardChatID == "" && snap.CardChatID != "" {
				sess.cardChatID = string(snap.CardChatID)
			}
			sess.mu.Unlock()
		}
		cancelArt()
	}

	// Send the owner's live meeting card on join (or refresh the persisted card on restart recovery).
	// Best-effort: failures are logged and retried by the background card loop without blocking capture.
	_, _ = sess.syncLiveCard(runCtx, larkmeetingwire.MeetingCardRecording)

	if effectiveTranscription == recordingwire.TranscriptionHub {
		if err := sess.openFeed(runCtx, recID, effectiveAttendance); err != nil {
			if errors.Is(err, recordingwire.ErrRecordingStopped) {
				s.logf("meetingbot: recording %s stopped before feed opened; leaving", recID)
				s.leaveBestEffort(runCtx, sess.client, meetingID)
				s.releaseSlot(sess)
				return
			}
			if !errors.Is(err, recordingwire.ErrNotHub) {
				s.logf("meetingbot: open capture feed failed recording=%s: %v", recID, err)
			}
		}
	}

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.releaseSlot(sess)
		sess.run(runCtx)
	}()
}

// recoverActive resumes or wraps up any unfinished Lark meeting captures persisted before a restart.
func (s *Service) recoverActive(ctx context.Context) {
	if !s.host.MeetingsEnabled() || s.host.IsMember() {
		return
	}
	capPort := s.host.Capture()
	if capPort == nil {
		return
	}
	client, _, _, hostBotOpenID, ok := s.host.BotClient()
	if !ok || client == nil {
		return
	}
	actives, err := capPort.ActiveCaptures(ctx, recordingwire.CaptureKindLark)
	if err != nil {
		s.logf("meetingbot: list active captures for recovery failed: %v", err)
		return
	}
	for _, ac := range actives {
		if ctx.Err() != nil {
			return
		}
		s.recoverOne(ctx, client, capPort, hostBotOpenID, ac)
	}
}

func (s *Service) recoverOne(
	ctx context.Context,
	client meetingClient,
	capPort recordingwire.Capture,
	hostBotOpenID string,
	ac recordingwire.ActiveCapture,
) {
	meetingID := strings.TrimSpace(string(ac.Capture.MeetingID))
	meetingNo := strings.TrimSpace(ac.Capture.MeetingNo)
	if meetingID == "" {
		return
	}
	if s.findSession(meetingID, meetingNo) != nil {
		return
	}

	checkCtx, cancelCheck := context.WithTimeout(ctx, meetingCallTimeout)
	info, infoErr := client.MeetingGet(checkCtx, meetingID)
	cancelCheck()
	if infoErr == nil {
		if meetingNo == "" && info.MeetingNo != "" {
			meetingNo = strings.TrimSpace(info.MeetingNo)
		}
		if info.Status.IsEnded() {
			s.finalizeRecoveredEnded(ctx, client, capPort, ac, info)
			return
		}
	} else if isTerminalMeetingError(infoErr) {
		s.finalizeRecoveredEnded(ctx, client, capPort, ac, info)
		return
	}

	_, _, maxDur := s.autoLeaveTimeouts()
	if maxDur > 0 && !ac.StartedAt.IsZero() && s.clock().UTC().Sub(ac.StartedAt) >= maxDur {
		s.logf("meetingbot: finalizing recovered meeting_id=%s past max duration (%s)", meetingID, maxDur)
		s.finalizeRecoveredEnded(ctx, client, capPort, ac, info)
		return
	}

	if meetingNo == "" {
		s.logf("meetingbot: cannot recover meeting_id=%s without meeting_no", meetingID)
		return
	}

	topic := ac.Title
	if topic == "" && ac.Calendar != nil {
		topic = ac.Calendar.Title
	}
	if topic == "" && infoErr == nil {
		topic = info.Topic
	}

	sess := newSession(s, client, capPort, meetingNo, meetingID, topic)
	sess.recordingID = string(ac.ID)
	if !s.reserveSlot(sess) {
		return
	}

	joinCtx, cancelJoin := context.WithTimeout(ctx, meetingCallTimeout)
	liveMeetingID, err := client.BotJoin(joinCtx, meetingNo, "")
	cancelJoin()
	if err != nil {
		s.releaseSlot(sess)
		if isEndedJoinError(err) {
			s.finalizeRecoveredEnded(ctx, client, capPort, ac, info)
			return
		}
		s.logf("meetingbot: recovery join failed meeting_id=%s meeting_no=%s: %v", meetingID, meetingNo, err)
		return
	}
	if liveMeetingID = strings.TrimSpace(liveMeetingID); liveMeetingID != "" && liveMeetingID != meetingID {
		// Preserve the original recording ID when recovering an existing capture, while updating live meeting_id.
		s.mu.Lock()
		if s.byMeetingID[meetingID] == sess {
			delete(s.byMeetingID, meetingID)
		}
		sess.mu.Lock()
		sess.meetingID = liveMeetingID
		sess.mu.Unlock()
		s.byMeetingID[liveMeetingID] = sess
		s.mu.Unlock()
	}

	botOpenID := s.resolveBotOpenID(ctx, client, string(ac.Capture.BotOpenID), hostBotOpenID)
	acCopy := ac
	s.launchSession(ctx, sess, larkmeetingwire.Invite{MeetingNo: meetingNo, MeetingID: larkmeetingwire.MeetingID(meetingID), Topic: topic}, botOpenID, &acCopy)
}

func (s *Service) finalizeRecoveredEnded(
	ctx context.Context,
	client meetingClient,
	capPort recordingwire.Capture,
	ac recordingwire.ActiveCapture,
	info larkmeetingwire.MeetingInfo,
) {
	wrapCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), wrapUpTimeout)
	defer cancel()

	endedAt := s.clock().UTC()
	duration := ac.Duration
	if !ac.StartedAt.IsZero() {
		if elapsed := endedAt.Sub(ac.StartedAt).Seconds(); elapsed > duration {
			duration = roundMillis(elapsed)
		}
	}
	for _, seg := range ac.Segments {
		if seg.End > duration {
			duration = seg.End
		}
	}

	cal := ac.Calendar
	participants := slices.Clone(ac.Capture.Participants)
	if info.Topic != "" || len(info.Participants) > 0 {
		var cp recordingwire.RecordingCalendar
		if cal != nil {
			cp = *cal
			cp.Attendees = append([]string(nil), cal.Attendees...)
		}
		if cp.Title == "" {
			cp.Title = info.Topic
		}
		// A meeting room is a place, not an attendee; who joined are the participants (#28751). Names compare on one
		// line, as the session stores them.
		var rooms []string
		bot := strings.TrimSpace(string(ac.Capture.BotOpenID))
		for _, p := range info.Participants {
			name := strings.Join(strings.Fields(p.UserName), " ")
			if name == "" || (bot != "" && strings.TrimSpace(string(p.OpenID)) == bot) {
				continue
			}
			if p.UserType == larkmeetingwire.ParticipantUserRoom {
				rooms = append(rooms, name)
				continue
			}
			if !containsString(cp.Attendees, name) {
				cp.Attendees = append(cp.Attendees, name)
			}
			if joinedMeeting(p) && !containsString(participants, name) {
				participants = append(participants, name)
			}
		}
		isRoom := func(n string) bool { return containsString(rooms, strings.Join(strings.Fields(n), " ")) }
		cp.Attendees = slices.DeleteFunc(cp.Attendees, isRoom)
		participants = slices.DeleteFunc(participants, isRoom)
		cal = nil // a calendar left with nothing but a room says nothing
		if cp.Title != "" || len(cp.Attendees) > 0 {
			cal = &cp
		}
	}

	segs := ac.Segments
	if segs == nil {
		segs = []kbwire.RecordingSegment{}
	}
	title := ac.Title
	if title == "" && cal != nil {
		title = cal.Title
	}
	attendance := ac.Attendance
	if attendance == "" {
		attendance = recordingwire.AttendanceListener
	}
	capCopy := ac.Capture
	capCopy.Participants = participants
	u := recordingwire.RecordingUpload{
		Revision:      ac.Revision + 1,
		StartedAt:     ac.StartedAt,
		EndedAt:       &endedAt,
		Duration:      duration,
		Language:      ac.Language,
		Device:        recordingwire.DeviceLark,
		Title:         title,
		Segments:      segs,
		Complete:      true,
		Kind:          recordingwire.RecordingMeeting,
		Calendar:      cal,
		Transcription: ac.Transcription,
		Capture:       &capCopy,
	}
	u.SetRoom(attendance)
	if put, err := capPort.Put(wrapCtx, string(ac.ID), u); err != nil {
		s.logf("meetingbot: finalize recovered recording %s failed: %v", ac.ID, err)
	} else if put.Status == recordingwire.RecordingStale && put.Revision >= u.Revision {
		u.Revision = put.Revision + 1
		if _, err := capPort.Put(wrapCtx, string(ac.ID), u); err != nil {
			s.logf("meetingbot: finalize recovered recording %s retry failed: %v", ac.ID, err)
		}
	}
	var attendees []string
	if cal != nil {
		attendees = cal.Attendees
	}
	hasSpeech := len(segs) > 0 || ac.Transcription == recordingwire.TranscriptionHub
	s.updateRecoveredEndedCard(wrapCtx, capPort, ac, title, attendees, endedAt, duration, hasSpeech)
	s.leaveBestEffort(wrapCtx, client, string(ac.Capture.MeetingID))
}

func (s *Service) leaveBestEffort(ctx context.Context, client meetingClient, meetingID string) {
	if client == nil || strings.TrimSpace(meetingID) == "" {
		return
	}
	leaveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), meetingCallTimeout)
	defer cancel()
	if err := client.BotLeave(leaveCtx, meetingID); err != nil {
		s.logf("meetingbot: leave failed meeting_id=%s: %v", meetingID, err)
	}
}

func isEndedJoinError(err error) bool {
	return isTerminalMeetingError(err)
}

// isTerminalMeetingError reports whether an error from Feishu's meeting APIs (BotEvents, MeetingGet,
// BotJoin) indicates the meeting has ended, no longer exists, or the bot is no longer in the meeting.
// Network, timeout, cancellation, rate-limit, token, and permission errors always return false.
func isTerminalMeetingError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, larkmeetingwire.ErrMeetingEnded) {
		return true
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return false
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return false
	}
	rawMsg := err.Error()
	var apiErr *botcard.APIError
	if errors.As(err, &apiErr) {
		rawMsg = apiErr.Msg
	}
	lower := strings.ToLower(rawMsg)
	isAuthOrThrottleMsg := strings.Contains(lower, "permission") ||
		strings.Contains(lower, "forbidden") ||
		strings.Contains(lower, "scope") ||
		strings.Contains(lower, "rate limit") ||
		strings.Contains(lower, "too many requests")

	if code := botcard.ErrorCode(err); code != 0 {
		switch {
		case botcard.TokenGone(code):
			return false
		case code == 99991672 || code == 99991676 || code == 99991679 || code == 99991401 || code == 99991400 || code == 230429:
			return false
		case code == 20001 || code == 121104:
			return true
		case code == 121005 || code == 131006:
			return !isAuthOrThrottleMsg
		}
	}
	if isAuthOrThrottleMsg {
		return false
	}
	if larkmeetingwire.IsMeetingEndedMessage(rawMsg) {
		return true
	}
	return strings.Contains(lower, "meeting ended") ||
		strings.Contains(lower, "meeting is ended") ||
		strings.Contains(lower, "meeting not exist") ||
		strings.Contains(lower, "meeting does not exist") ||
		strings.Contains(lower, "meeting not found") ||
		strings.Contains(lower, "not in meeting") ||
		strings.Contains(lower, "not in the meeting") ||
		strings.Contains(lower, "not a participant") ||
		strings.Contains(lower, "not participant") ||
		strings.Contains(lower, "removed from meeting") ||
		strings.Contains(lower, "removed from the meeting") ||
		(strings.Contains(lower, "kicked") && (strings.Contains(lower, "meeting") || strings.Contains(lower, "bot"))) ||
		strings.Contains(rawMsg, "会议不存在") || // i18n-ignore: third-party Feishu error text
		strings.Contains(rawMsg, "不在会议中") || // i18n-ignore: third-party Feishu error text
		strings.Contains(rawMsg, "已离会") || // i18n-ignore: third-party Feishu error text
		strings.Contains(rawMsg, "被移出") // i18n-ignore: third-party Feishu error text
}

func terminalEndReason(err error) string {
	switch botcard.ErrorCode(err) {
	case 20001:
		return "events_20001"
	case 121104:
		return "bot_not_in_meeting"
	case 131006, 121005:
		return "meeting_not_found"
	}
	if errors.Is(err, larkmeetingwire.ErrMeetingEnded) {
		return "events_20001"
	}
	return "meeting_terminal_error"
}

func containsString(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

func (s *Service) sessionByRecordingID(recordingID string) *session {
	id := strings.ToLower(strings.TrimSpace(recordingID))
	if id == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sess := range s.byMeetingID {
		if strings.EqualFold(sess.recordingID, id) {
			return sess
		}
	}
	return nil
}

// SetAttendance switches an active meeting session between participant and listener from a Feishu card button,
// immediately updating the full-duplex voice session, recording timeline, meeting.json, and returning the updated card.
func (s *Service) SetAttendance(ctx context.Context, recordingID, attendance string) (*botcard.CardResponse, error) {
	if s == nil || s.host == nil || !s.host.MeetingsEnabled() || s.host.IsMember() {
		return nil, nil
	}
	lang := s.userLang()
	target := strings.ToLower(strings.TrimSpace(attendance))
	if target != recordingwire.AttendanceParticipant && target != recordingwire.AttendanceListener {
		return &botcard.CardResponse{
			Toast: &botcard.Toast{Type: "error", Content: i18n.T(lang, "botcard-meeting.toast_unavailable")},
		}, nil
	}
	sess := s.sessionByRecordingID(recordingID)
	if sess == nil || !sess.SupportsSpeak() {
		return &botcard.CardResponse{
			Toast: &botcard.Toast{Type: "error", Content: i18n.T(lang, "botcard-meeting.toast_unavailable")},
		}, nil
	}
	sess.setAttendance(target)
	if sess.capture != nil {
		if err := sess.capture.SetAttendance(ctx, sess.recordingID, target); err != nil {
			s.logf("meetingbot: persist attendance recording=%s role=%s failed: %v", sess.recordingID, target, err)
		}
	}
	data, _, _ := sess.buildLiveCardData(ctx, larkmeetingwire.MeetingCardRecording)
	card := botcard.BuildMeetingCard(lang, data)
	rec := s.cardRec(sess.recordingID)
	rec.mu.Lock()
	rec.lastJSON = card.JSON()
	rec.mu.Unlock()

	toastKey := "botcard-meeting.toast_listener"
	if target == recordingwire.AttendanceParticipant {
		toastKey = "botcard-meeting.toast_participant"
	}
	return &botcard.CardResponse{
		Toast: &botcard.Toast{Type: "success", Content: i18n.T(lang, toastKey)},
		Card:  card.Raw(),
	}, nil
}
