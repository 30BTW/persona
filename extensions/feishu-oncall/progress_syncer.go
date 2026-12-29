package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	directRunTimeout             = 30 * time.Minute
	defaultProgressPollInterval  = 4 * time.Second
	defaultProgressStartupGrace  = 3 * time.Second
	maxTranscriptTailBytes       = 64 * 1024
	maxTranscriptFullTailBytes   = 256 * 1024
	maxBoundOutputReadBytes      = 2 * 1024 * 1024
	maxProgressPhraseRunes       = 60
	defaultCompletionRemindAfter = 2 * time.Minute
	defaultCompletionCooldown    = 10 * time.Minute
	defaultCompletionMaxRemind   = 2
	completionPendingActionText  = "已完成取证，正在复核并生成最终结论卡片…"
)

type activeInvestigatingCase struct {
	CaseID            string `json:"case_id"`
	CaseSeq           int    `json:"case_seq"`
	ChatName          string `json:"chat_name"`
	AgyConversationID string `json:"agy_conversation_id"`
	PersonaTodoID     string `json:"persona_todo_id"`
	PersonaSessionID  string `json:"persona_session_id"`
	RunID             string `json:"run_id"`
	RunStartedAt      int64  `json:"run_started_at"`
}

type oncallDBReader interface {
	ListActiveInvestigatingCases() ([]activeInvestigatingCase, error)
}

type progressPoster interface {
	PostProgress(ctx context.Context, caseRef, actionText, runID string) (bool, error)
}

func defaultTranscriptBrainDir() string {
	if home := resolveUserHomeDir(); home != "" {
		return filepath.Join(home, ".gemini", "antigravity-cli", "brain")
	}
	return filepath.Join(os.TempDir(), "antigravity-cli", "brain")
}

type completionReminderState struct {
	LastSentAt time.Time
	Count      int
}

type progressSyncer struct {
	cfg                    extConfig
	db                     oncallDBReader
	poster                 progressPoster
	sender                 assistantEventSender
	brainDir               string
	pollEvery              time.Duration
	startupGrace           time.Duration
	remindAfter            time.Duration
	remindCooldown         time.Duration
	remindMaxCount         int
	reviewTimeout          time.Duration
	readyNotifyBaseBackoff time.Duration
	readyNotifyMaxBackoff  time.Duration
	nowFn                  func() time.Time

	mu       sync.Mutex
	lastSent map[string]string
	reminded map[string]completionReminderState
}

func newProgressSyncer(cfg extConfig, db oncallDBReader, poster progressPoster, sender assistantEventSender) *progressSyncer {
	return &progressSyncer{
		cfg:                    cfg,
		db:                     db,
		poster:                 poster,
		sender:                 sender,
		brainDir:               defaultTranscriptBrainDir(),
		pollEvery:              defaultProgressPollInterval,
		startupGrace:           defaultProgressStartupGrace,
		remindAfter:            defaultCompletionRemindAfter,
		remindCooldown:         defaultCompletionCooldown,
		remindMaxCount:         defaultCompletionMaxRemind,
		reviewTimeout:          defaultReviewTimeout,
		readyNotifyBaseBackoff: defaultReadyNotifyBaseBackoff,
		readyNotifyMaxBackoff:  defaultReadyNotifyMaxBackoff,
		nowFn:                  time.Now,
		lastSent:               map[string]string{},
		reminded:               map[string]completionReminderState{},
	}
}

func (s *progressSyncer) Start(ctx context.Context) {
	if s.db == nil || s.poster == nil {
		return
	}
	go s.loop(ctx)
}

func (s *progressSyncer) loop(ctx context.Context) {
	grace := s.startupGrace
	if grace <= 0 {
		grace = defaultProgressStartupGrace
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(grace):
	}
	_ = s.pollOnce(ctx)

	every := s.pollEvery
	if every <= 0 {
		every = defaultProgressPollInterval
	}
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = s.pollOnce(ctx)
		}
	}
}

func (s *progressSyncer) effectiveReviewTimeout() time.Duration {
	if s.reviewTimeout > 0 {
		return s.reviewTimeout
	}
	return defaultReviewTimeout
}

func (s *progressSyncer) pollOnce(ctx context.Context) error {
	if s.db == nil || s.poster == nil {
		return nil
	}
	cases, err := s.db.ListActiveInvestigatingCases()
	if err != nil {
		return err
	}

	// Independent cases may wait on different executors. Keep turns of one
	// case ordered, and bound concurrent scans and hub calls across cases.
	activeSet := make(map[string]bool, len(cases))
	groups := make(map[string][]activeInvestigatingCase)
	for _, c := range cases {
		if isSafeConversationID(c.AgyConversationID) {
			activeSet[c.CaseID+":"+c.RunID] = true
		}
		groups[c.CaseID] = append(groups[c.CaseID], c)
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for _, group := range groups {
		if ctx.Err() != nil {
			break
		}
		slots <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			for _, c := range group {
				if ctx.Err() != nil {
					return
				}
				s.pollRun(ctx, c)
			}
		}()
	}
	wg.Wait()
	// Clean up cached state for cases that are no longer investigating.
	s.mu.Lock()
	for id := range s.lastSent {
		if !activeSet[id] {
			delete(s.lastSent, id)
		}
	}
	for rk := range s.reminded {
		if !activeSet[rk] {
			delete(s.reminded, rk)
		}
	}
	s.mu.Unlock()
	return nil
}

func (s *progressSyncer) pollRun(ctx context.Context, c activeInvestigatingCase) {
	hStore, _ := s.db.(handoffStore)
	caseID, runID, convID := c.CaseID, c.RunID, c.AgyConversationID
	if caseID == "" || runID == "" {
		return
	}
	now := s.now()
	nowMs := now.UnixMilli()
	cacheKey := caseID + ":" + runID
	var ho *oncallRunHandoff
	if isSafeConversationID(convID) {
		var err error
		ho, err = s.inspectHandoff(c, hStore, nowMs)
		if err != nil {
			// A storage fault is not proof of a worker timeout. Retry next tick.
			log.Printf("[feishu-oncall] handoff read/write deferred case=#%d", c.CaseSeq)
			return
		}
	}

	// Step 2: Pending-review runs (ready / suspect) survive restart and use Phase 2 review timer.
	if ho != nil && (ho.State == handoffStateReady || ho.State == handoffStateSuspect) {

		detectedAt := now
		if ho.DetectedAt > 0 {
			detectedAt = time.UnixMilli(ho.DetectedAt)
		}
		if bot, ok := s.poster.(*feishuBot); ok && now.Sub(detectedAt) >= s.effectiveReviewTimeout() {
			if _, err := bot.CompletePersonaInvestigation(ctx, caseID, completeInvestigationInput{
				RunID:              runID,
				Error:              reviewTimeoutErrorReason,
				reviewFinishedAtMs: nowMs,
			}); err != nil {
				log.Printf("[feishu-oncall] failed to close review-timed-out run %s: %v", runID, err)
			}
			return
		}

		handledReadyNotify := s.maybeSendReadyNotification(ctx, c, ho, hStore)
		if !handledReadyNotify && ho.ReadyNotifiedAt > 0 {
			s.maybeSendCompletionReminderWithStore(ctx, c, ho, hStore, time.UnixMilli(ho.ReadyNotifiedAt))
		}

		phrase := completionPendingActionText
		if ho.State == handoffStateSuspect {
			phrase = completionSuspectActionText
		}
		s.postProgressIfChanged(ctx, cacheKey, caseID, runID, phrase)
		return
	}

	// A persisted job, including a pending notification, can outlive the
	// plugin. Restart is not evidence that the external executor stopped.
	if bot, ok := s.poster.(*feishuBot); ok && now.Sub(time.UnixMilli(c.RunStartedAt)) >= directRunTimeout {
		if _, err := bot.CompletePersonaInvestigation(ctx, caseID, completeInvestigationInput{RunID: runID, Error: "本轮排查超时，请重新提问。"}); err != nil {
			log.Printf("[feishu-oncall] failed to close interrupted run %s: %T", runID, err)
		}
		return
	}

	// Only runs bound via feishuoncall_bind_session with an agy_conversation_id have a CLI transcript.
	if caseID == "" || !isSafeConversationID(convID) {
		return
	}

	logDir := filepath.Join(s.brainDir, convID, ".system_generated", "logs")
	if !safeTranscriptParents(logDir) {
		return
	}
	transcriptPath := filepath.Join(logDir, "transcript.jsonl")
	tail, readErr := readFileTail(transcriptPath, maxTranscriptTailBytes)
	if readErr != nil || len(tail) == 0 {
		return
	}
	phrase := extractLatestProgressFromTranscript(tail)
	if phrase == "" {
		return
	}
	s.postProgressIfChanged(ctx, cacheKey, caseID, runID, phrase)
}

func (s *progressSyncer) inspectHandoff(c activeInvestigatingCase, store handoffStore, nowMs int64) (*oncallRunHandoff, error) {
	live := inspectBoundTranscriptForRun(s.brainDir, c.AgyConversationID, c.RunID, c.RunStartedAt, 0)
	snap := oncallRunHandoff{CaseID: c.CaseID, RunID: c.RunID, ConversationID: c.AgyConversationID,
		State: handoffStateSuspect, ReportSHA256: live.ReportSHA256, SuspectReason: live.SuspectReason,
		DetectedAt: handoffTimestampMs(live.CompletedAt, nowMs), CreatedAt: nowMs, UpdatedAt: nowMs}
	if c.RunStartedAt > 0 {
		snap.WorkerDurationMs = max(0, snap.DetectedAt-c.RunStartedAt)
	}
	switch live.Status {
	case boundTranscriptReady:
		clean, err := validateReviewedReport(live.CleanReply, "", live.Meta)
		if err != nil {
			snap.SuspectReason = classifyValidationSuspectReason(err)
		} else {
			snap.State, snap.CleanReply, snap.MetaInner = handoffStateReady, clean, live.MetaInner
			snap.ReportSHA256 = computeReportSnapshotHash(clean, live.MetaInner)
		}
	case boundTranscriptSuspect:
		// Only the reason and fingerprint are retained for a suspect turn.
	default:
		if store == nil {
			return nil, nil
		}
		saved, err := store.GetRunHandoff(c.RunID)
		if err != nil || saved == nil || live.ErrCode == "bound_transcript_not_found" || saved.State == handoffStateSuspect {
			return saved, err
		}
		snap.SuspectReason = "post_snapshot_activity"
	}
	if store == nil {
		return &snap, nil
	}
	saved, _, err := store.UpsertRunHandoffSnapshot(snap)
	return saved, err
}

func (s *progressSyncer) postProgressIfChanged(ctx context.Context, cacheKey, caseID, runID, phrase string) {
	if phrase == "" {
		return
	}
	s.mu.Lock()
	prev := s.lastSent[cacheKey]
	s.mu.Unlock()
	if prev == phrase {
		return
	}

	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	_, postErr := s.poster.PostProgress(pctx, caseID, phrase, strings.TrimSpace(runID))
	cancel()
	if postErr == nil {
		s.mu.Lock()
		s.lastSent[cacheKey] = phrase
		s.mu.Unlock()
	}
}

func (s *progressSyncer) maybeSendReadyNotification(ctx context.Context, c activeInvestigatingCase, ho *oncallRunHandoff, hStore handoffStore) bool {
	if s.sender == nil || ho == nil {
		return false
	}
	needReady := ho.ReadyNotifiedAt == 0
	needSuspect := ho.State == handoffStateSuspect && ho.SuspectNotifiedAt == 0
	if !needReady && !needSuspect {
		return false
	}

	now := s.now()
	nowMs := now.UnixMilli()
	if ho.ReadyNotifyError != "" && ho.ReadyNotifyAttempts > 0 && ho.ReadyNotifyLastAt > 0 {
		backoff := readyNotifyBackoff(ho.ReadyNotifyAttempts, s.readyNotifyBaseBackoff, s.readyNotifyMaxBackoff)
		if now.Sub(time.UnixMilli(ho.ReadyNotifyLastAt)) < backoff {
			return true
		}
	}

	ev := buildResultReadyEvent(c, *ho)
	evCtx, cancelEvent := context.WithTimeout(ctx, 10*time.Second)
	_, err := s.sender.sendEvent(evCtx, conversationTarget{runID: strings.TrimSpace(c.RunID)}, ev)
	cancelEvent()
	if err != nil {
		if hStore != nil {
			_ = hStore.RecordReadyNotifyFailure(c.RunID, nowMs, classifyHandoffError(err))
		}
		log.Printf("[feishu-oncall] ready notify failed case=%s run=%s attempt=%d: %T", c.CaseID, c.RunID, ho.ReadyNotifyAttempts+1, err)
		return true
	}
	if hStore != nil {
		_ = hStore.RecordReadyNotifySuccess(c.RunID, nowMs, ho.State == handoffStateSuspect)
	}
	if ho.ReadyNotifiedAt == 0 {
		ho.ReadyNotifiedAt = nowMs
	}
	if ho.State == handoffStateSuspect && ho.SuspectNotifiedAt == 0 {
		ho.SuspectNotifiedAt = nowMs
	}
	return true
}

func (s *progressSyncer) maybeSendCompletionReminderWithStore(ctx context.Context, c activeInvestigatingCase, ho *oncallRunHandoff, hStore handoffStore, completedAt time.Time) {
	if s.sender == nil || completedAt.IsZero() {
		return
	}
	remindAfter := s.remindAfter
	if remindAfter <= 0 {
		remindAfter = defaultCompletionRemindAfter
	}
	cooldown := s.remindCooldown
	if cooldown <= 0 {
		cooldown = defaultCompletionCooldown
	}
	maxCount := s.remindMaxCount
	if maxCount <= 0 {
		maxCount = defaultCompletionMaxRemind
	}

	now := s.now()
	age := now.Sub(completedAt)
	if age <= remindAfter {
		return
	}

	caseID := strings.TrimSpace(c.CaseID)
	runID := strings.TrimSpace(c.RunID)
	remindKey := caseID + ":" + runID

	s.mu.Lock()
	st := s.reminded[remindKey]
	if ho != nil && ho.RemindCount > st.Count {
		st.Count = ho.RemindCount
		if ho.LastRemindAt > 0 {
			st.LastSentAt = time.UnixMilli(ho.LastRemindAt)
		}
	}
	if st.Count >= maxCount || (st.Count > 0 && now.Sub(st.LastSentAt) < cooldown) {
		s.reminded[remindKey] = st
		s.mu.Unlock()
		return
	}
	attempt := st.Count + 1
	s.mu.Unlock()

	ev := buildCompletionReminderEvent(c, int64(age.Seconds()), attempt, maxCount)
	evCtx, cancelEvent := context.WithTimeout(ctx, 10*time.Second)
	_, err := s.sender.sendEvent(evCtx, conversationTarget{runID: runID}, ev)
	cancelEvent()
	if err == nil {
		if hStore != nil {
			_ = hStore.RecordHandoffReminderSent(runID, now.UnixMilli())
		}
		s.mu.Lock()
		s.reminded[remindKey] = completionReminderState{
			LastSentAt: now,
			Count:      attempt,
		}
		s.mu.Unlock()
	}
}

func (s *progressSyncer) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

// detectCaseCompletion checks whether the transcript's latest response contains a complete,
// tool-call-free <ONCALL_META>...</ONCALL_META> produced on or after runStartedAtMs (preventing
// cross-turn race bugs where a reused Case/conversation still ends with an earlier turn's <ONCALL_META>).
func (s *progressSyncer) detectCaseCompletion(convID, runID string, runStartedAtMs int64) (bool, time.Time) {
	res := inspectBoundTranscriptForRun(s.brainDir, convID, runID, runStartedAtMs, 0)
	if res.Status != boundTranscriptReady {
		return false, time.Time{}
	}
	return true, res.CompletedAt
}

func (s *progressSyncer) maybeSendCompletionReminder(ctx context.Context, c activeInvestigatingCase, completedAt time.Time) {
	var hStore handoffStore
	var ho *oncallRunHandoff
	if hs, ok := s.db.(handoffStore); ok {
		hStore = hs
		ho, _ = hs.GetRunHandoff(c.RunID)
	}
	s.maybeSendCompletionReminderWithStore(ctx, c, ho, hStore, completedAt)
}

func buildCompletionReminderEvent(c activeInvestigatingCase, completedAgeSec int64, attempt, maxCount int) wire.AssistantEventParams {
	chatName := nonEmpty(c.ChatName, "未知群")
	runID := nonEmpty(strings.TrimSpace(c.RunID), "(无)")
	todoID := nonEmpty(strings.TrimSpace(c.PersonaTodoID), "(无)")
	sessionID := nonEmpty(strings.TrimSpace(c.PersonaSessionID), "(无)")
	key := truncRunes("oncall-complete-remind:"+strings.TrimSpace(c.CaseID)+":"+strings.TrimSpace(c.RunID), 128)
	title := truncRunes(fmt.Sprintf("[诊断助手待收口提醒] Case #%d · %s", c.CaseSeq, chatName), 200)

	var b strings.Builder
	fmt.Fprintf(&b, "- case_id: %s\n", strings.TrimSpace(c.CaseID))
	fmt.Fprintf(&b, "- case_seq: %d\n", c.CaseSeq)
	fmt.Fprintf(&b, "- run_id: %s\n", runID)
	fmt.Fprintf(&b, "- persona_todo_id: %s\n", todoID)
	fmt.Fprintf(&b, "- persona_session_id: %s\n", sessionID)
	fmt.Fprintf(&b, "- agy_conversation_id: %s\n", strings.TrimSpace(c.AgyConversationID))
	fmt.Fprintf(&b, "- completed_age_sec: %d\n", completedAgeSec)
	fmt.Fprintf(&b, "- reminder_attempt: %d/%d\n", attempt, maxCount)
	b.WriteString("\n### 兜底收口说明\n")
	actionHint := "请先用 agent_read 复核已绑定排障子 Agent 的最终输出（确认只读边界、脱敏安全与 Card 2.0 限制）；安全合规时直接调用 feishuoncall_complete(case_ref, run_id, use_bound_output=true) 原地刷卡收口，若需脱敏修正再显式传 reply_markdown 并完成任务验收闭环。"
	b.WriteString(actionHint)
	return wire.AssistantEventParams{
		Key:        key,
		Severity:   wire.AssistantEventSeverityWarning,
		Title:      title,
		Body:       truncRunes(b.String(), 3900),
		ActionHint: truncRunes(actionHint, 480),
		State:      wire.AssistantEventState("pending_completion"),
		Replace:    wire.AssistantEventReplaceTrue,
	}
}

func (s *progressSyncer) cachedCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.lastSent)
}

func (s *progressSyncer) remindedCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.reminded)
}

var safeConvIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

func isSafeConversationID(convID string) bool {
	return safeConvIDRe.MatchString(convID)
}

// Check each component below the configured root on both the progress and
// completion paths. Missing directories are normal for a rotated transcript.
func safeTranscriptParents(dir string) bool {
	for range 4 {
		st, err := os.Lstat(dir)
		if err == nil && !st.IsDir() || err != nil && !os.IsNotExist(err) {
			return false
		}
		dir = filepath.Dir(dir)
	}
	return true
}

func readFileTail(path string, maxBytes int64) ([]byte, error) {
	buf, _, err := readFileTailWithModTime(path, maxBytes)
	return buf, err
}

func readFileTailWithModTime(path string, maxBytes int64) ([]byte, time.Time, error) {
	if maxBytes <= 0 {
		maxBytes = maxTranscriptTailBytes
	}
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() {
		return nil, time.Time{}, fmt.Errorf("unavailable or non-regular transcript")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil || !os.SameFile(before, st) {
		return nil, time.Time{}, fmt.Errorf("transcript changed while opening")
	}
	modTime := st.ModTime()
	size := st.Size()
	if size == 0 {
		return nil, modTime, nil
	}

	offset := int64(0)
	truncated := false
	if size > maxBytes {
		offset = size - maxBytes
		truncated = true
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, modTime, err
	}
	buf, err := io.ReadAll(io.LimitReader(f, maxBytes))
	if err != nil {
		return nil, modTime, err
	}
	if truncated {
		if idx := bytes.IndexByte(buf, '\n'); idx >= 0 {
			buf = buf[idx+1:]
		} else {
			return nil, modTime, nil
		}
	}
	return buf, modTime, nil
}

func hasCompletedOncallMeta(text string) bool {
	_, _, _, ok := findLastOncallMetaSpan(text)
	return ok
}

func parseTranscriptTimestamp(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}
	}
	if ts, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return ts
	}
	if ts, err := time.Parse(time.RFC3339, s); err == nil {
		return ts
	}
	return time.Time{}
}

func detectCompletedMetaInTranscript(tail []byte, fallbackModTime time.Time, runID string) (bool, time.Time) {
	res := inspectBoundTranscriptTail(tail, fallbackModTime, runID, 0)
	if res.Status != boundTranscriptReady {
		return false, time.Time{}
	}
	return true, res.CompletedAt
}

var (
	httpURLStripRe       = regexp.MustCompile(`(?i)https?://[^\s<>"'` + "`" + `)\]]+`)
	fileURILocalPathRe   = regexp.MustCompile(`(?i)file:///(?:data\d+/home(?:/|$)|(?:home|Users)/[A-Za-z0-9._-]+(?:/|$)|root/)`)
	unsafeLocalAbsPathRe = regexp.MustCompile(`(?:^|[^A-Za-z0-9._/-])(/(?:data\d+/home(?:/[^\s` + "`" + `'")\]，。；：、]*)?|(?:home|Users)/[A-Za-z0-9._-]+(?:/[^\s` + "`" + `'")\]，。；：、]*)?|root/[^\s` + "`" + `'")\]，。；：、]*))`)
)

// detectUnsafeLocalAbsPath checks sanitized reply text (with <ONCALL_META> already stripped)
// for host-local absolute paths (user home, data-disk home, or root directories).
func detectUnsafeLocalAbsPath(cleanBody string) string {
	if m := fileURILocalPathRe.FindString(cleanBody); m != "" {
		return m
	}
	noHTTP := httpURLStripRe.ReplaceAllString(cleanBody, " ")
	if m := unsafeLocalAbsPathRe.FindStringSubmatch(noHTTP); len(m) > 1 && m[1] != "" {
		return m[1]
	}
	return ""
}

func prevNonEmptyTranscriptEntry(lines [][]byte, beforeIdx int) (string, bool) {
	for j := beforeIdx - 1; j >= 0; j-- {
		line := bytes.TrimSpace(lines[j])
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var prev struct {
			Type    string `json:"type"`
			Role    string `json:"role"`
			Content string `json:"content"`
			Text    string `json:"text"`
		}
		if err := json.Unmarshal(line, &prev); err != nil {
			continue
		}
		b := strings.TrimSpace(prev.Content)
		if b == "" {
			b = strings.TrimSpace(prev.Text)
		}
		isUser := strings.EqualFold(prev.Type, "USER_INPUT") || strings.EqualFold(prev.Role, "user")
		return b, isUser
	}
	return "", false
}

// readBoundTranscriptLatestReply safely reads the latest assistant turn for runID from
// <brainDir>/<convID>/.system_generated/logs/transcript_full.jsonl (falling back to transcript.jsonl).
// Fail-closed: rejects unsafe convID/path traversal/symlinks, stops at non-/compact/non-receipt USER_INPUT,
// requires a valid tool-call-free <ONCALL_META> block whose run_id matches runID, and never guesses prior turns.
func readBoundTranscriptLatestReply(brainDir, convID, runID string) (rawReply string, cleanReply string, meta parsedOncallMeta, err error) {
	res := inspectBoundTranscriptForRun(brainDir, convID, runID, 0, maxBoundOutputReadBytes)
	if res.Status != boundTranscriptReady {
		return "", "", parsedOncallMeta{}, res.asError()
	}
	return res.RawReply, res.CleanReply, res.Meta, nil
}

func decodeTranscriptArg(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, `"`) && strings.HasSuffix(s, `"`) {
		var unq string
		if err := json.Unmarshal([]byte(s), &unq); err == nil {
			return strings.TrimSpace(unq)
		}
	}
	return s
}

func extractLatestProgressFromTranscript(tail []byte) string {
	lines := bytes.Split(tail, []byte{'\n'})
	for i := len(lines) - 1; i >= 0; i-- {
		line := bytes.TrimSpace(lines[i])
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var raw struct {
			ToolCalls []struct {
				Name string         `json:"name"`
				Args map[string]any `json:"args"`
			} `json:"tool_calls"`
		}
		if err := json.Unmarshal(line, &raw); err != nil || len(raw.ToolCalls) == 0 {
			continue
		}
		for j := len(raw.ToolCalls) - 1; j >= 0; j-- {
			tc := raw.ToolCalls[j]
			name := strings.TrimSpace(tc.Name)
			if name == "" || name == "update_steps" {
				continue
			}
			args := make(map[string]string, len(tc.Args))
			for k, v := range tc.Args {
				if sv, ok := v.(string); ok {
					args[k] = decodeTranscriptArg(sv)
				} else if v != nil {
					if b, err := json.Marshal(v); err == nil {
						args[k] = strings.TrimSpace(string(b))
					}
				}
			}
			phrase := summarizeToolCall(name, args)
			if phrase != "" {
				return phrase
			}
		}
	}
	return ""
}

func summarizeToolCall(toolName string, args map[string]string) string {
	name := strings.ToLower(strings.TrimSpace(toolName))
	pathArg := strings.ToLower(args["Path"])
	if pathArg == "" {
		pathArg = strings.ToLower(args["path"])
	}
	cmdArg := strings.ToLower(args["CommandLine"])
	summaryArg := strings.TrimSpace(args["toolSummary"])
	queryArg := strings.ToLower(args["Query"] + " " + args["query"])

	var phrase string
	switch name {
	case "read_file", "view_file":
		switch {
		case isImagePath(pathArg) || strings.Contains(pathArg, "attachments/"):
			phrase = "正在分析群聊截图"
		case strings.Contains(pathArg, ".thrift") || strings.Contains(pathArg, ".proto") || strings.Contains(pathArg, "/idl"):
			phrase = "正在核对 IDL 与接口定义"
		case strings.Contains(pathArg, "skill.md") || strings.Contains(pathArg, "/docs/") || strings.HasSuffix(pathArg, ".md"):
			phrase = "正在查阅排障知识库与规范"
		default:
			phrase = "正在核对 IDL 与服务源码"
		}

	case "run_command":
		hay := cmdArg + " " + strings.ToLower(summaryArg)
		switch {
		case containsAny(hay, "logs", "logid", "log_id", "log search", "trace", "日志"):
			phrase = "正在检索 监控 日志与服务指标"
		case containsAny(hay, "apm", "qps", "metric", "monitor", "错误率", "延迟"):
			phrase = "正在核查 APM 监控指标与异常趋势"
		case containsAny(hay, "config", "feature", "rollout", "deploy", "release", "发布", "变更", "配置"):
			phrase = "正在核对近期发布与 配置 变更"
		case containsAny(hay, "rg ", "ripgrep", "grep ", "git grep"):
			phrase = "正在检索服务源码与关键逻辑"
		case containsAny(hay, "sqlite", "rds", "hive", "sql", "mysql", "postgres"):
			phrase = "正在只读核查库表数据与状态"
		case containsAny(hay, "lark-cli"):
			phrase = "正在核对群聊上下文与记录"
		case containsAny(hay, diagnosticTool):
			phrase = "正在通过只读工具采集排障证据"
		case containsAny(hay, "curl", "wget", "http"):
			phrase = "正在核查接口响应与健康状态"
		default:
			if safe := sanitizeFreeSummary(summaryArg); safe != "" {
				phrase = safe
			} else {
				phrase = "正在采集日志与线上诊断证据"
			}
		}

	case "grep_search", "find_by_name", "search_code", "code_search":
		phrase = "正在检索服务源码与关键逻辑"

	case "search_web":
		phrase = "正在检索技术资料与错误码说明"

	case "call_mcp_tool":
		hay := strings.ToLower(args["ServerName"] + " " + args["ToolName"] + " " + queryArg)
		switch {
		case containsAny(hay, "log", "logs", "trace"):
			phrase = "正在检索 监控 日志与服务指标"
		case containsAny(hay, "apm", "metric", "monitor", "qps"):
			phrase = "正在核查 APM 监控指标与异常趋势"
		case containsAny(hay, "config", "rollout", "deploy", "config", "release"):
			phrase = "正在核对近期发布与 配置 变更"
		case containsAny(hay, "doc", "wiki", "knowledge", "memory"):
			phrase = "正在查阅排障知识库与历史档案"
		case containsAny(hay, "oncall", "case"):
			phrase = "正在核对历史排障案例"
		default:
			phrase = "正在调用只读诊断工具取证"
		}

	case "invoke_subagent", "send_message":
		phrase = "正在协同子任务并行核查证据"

	case "write_file", "edit_file":
		phrase = "正在整理诊断证据与分析结论"

	default:
		phrase = "正在推进只读排查取证"
	}

	return sanitizeProgressPhrase(phrase)
}

func isImagePath(p string) bool {
	for _, ext := range []string{".png", ".jpg", ".jpeg", ".webp", ".gif", ".heic", ".heif", ".bmp"} {
		if strings.HasSuffix(p, ext) {
			return true
		}
	}
	return false
}

func containsAny(hay string, needles ...string) bool {
	for _, n := range needles {
		if n != "" && strings.Contains(hay, n) {
			return true
		}
	}
	return false
}

var (
	urlStripRe      = regexp.MustCompile(`(?i)(?:https?|file)://\S+`)
	unixPathStripRe = regexp.MustCompile(`/(?:[A-Za-z0-9._-]+/){1,}[A-Za-z0-9._-]*`)
	winPathStripRe  = regexp.MustCompile(`[A-Za-z]:\\\S+`)
	secretAssignRe  = regexp.MustCompile(`(?i)(?:token|secret|password|passwd|apikey|api_key|cookie|authorization|bearer|credential)\s*[:=]\s*\S+`)
	bearerTokenRe   = regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/-]+=*`)
	feishuIDStripRe = regexp.MustCompile(`\b(?:ou|oc|om|omt|cli)_[A-Za-z0-9_-]{6,}\b`)
	longOpaqueTokRe = regexp.MustCompile(`[A-Za-z0-9+/=_-]{24,}`)
	unsafeSummaryRe = regexp.MustCompile(`(?i)(?:https?://|file://|/home/|/data\d+/|/srv/|/tmp/|/etc/|/var/|/usr/|token|secret|password|cookie|bearer|api_key|apikey|authorization|\\|sk-|ghp_|cli_|ou_|oc_|om_)`)
)

func sanitizeFreeSummary(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if unsafeSummaryRe.MatchString(s) || longOpaqueTokRe.MatchString(s) || unixPathStripRe.MatchString(s) {
		return ""
	}
	hasCJK := false
	for _, r := range s {
		if r >= 0x4e00 && r <= 0x9fff {
			hasCJK = true
			break
		}
	}
	if !hasCJK {
		return ""
	}
	return sanitizeProgressPhrase("正在" + strings.TrimPrefix(s, "正在"))
}

func sanitizeProgressPhrase(s string) string {
	out := urlStripRe.ReplaceAllString(s, "")
	out = bearerTokenRe.ReplaceAllString(out, "")
	out = secretAssignRe.ReplaceAllString(out, "")
	out = winPathStripRe.ReplaceAllString(out, "")
	out = unixPathStripRe.ReplaceAllString(out, "")
	out = feishuIDStripRe.ReplaceAllString(out, "")
	out = longOpaqueTokRe.ReplaceAllString(out, "")
	out = strings.Join(strings.Fields(out), " ")
	out = strings.TrimSpace(out)
	if out == "" {
		return "正在推进只读排查取证"
	}
	return truncRunes(out, maxProgressPhraseRunes)
}
