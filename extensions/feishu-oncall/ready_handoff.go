package main

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	handoffStateReady   = "ready"
	handoffStateSuspect = "suspect"

	defaultReviewTimeout           = 20 * time.Minute
	defaultReadyNotifyBaseBackoff  = 4 * time.Second
	defaultReadyNotifyMaxBackoff   = 60 * time.Second
	maxPostReceiptRepliesScan      = 100
	maxReceiptAckRunes             = 800
	shortReceiptAckRunes           = 120
	maxPermissionNoticeLineRunes   = 240
	completionSuspectActionText    = "已完成取证，检测到报告后待核查回复，等待主脑复核…"
	reviewTimeoutErrorReason       = "已完成取证，但等待主脑复核超时，请重新提问或人工核查。"
	snapshotHashChangedSuspectCode = "snapshot_report_hash_changed"
	unsafePathSuspectCode          = "unsafe_output_absolute_path"
	unsafeSecretSuspectCode        = "unsafe_output_secret"
)

// oncall_run_handoffs stores only sanitized ready snapshots (never raw unredacted replies),
// report signatures, notification dedupe/retry state, and segmented timing per run.
const readyHandoffSchema = `
CREATE TABLE IF NOT EXISTS oncall_run_handoffs (
	run_id TEXT PRIMARY KEY,
	case_id TEXT NOT NULL,
	state TEXT NOT NULL DEFAULT '',
	conversation_id TEXT NOT NULL DEFAULT '',
	clean_reply TEXT NOT NULL DEFAULT '',
	meta_inner TEXT NOT NULL DEFAULT '',
	report_sha256 TEXT NOT NULL DEFAULT '',
	detected_at INTEGER NOT NULL DEFAULT 0,
	worker_duration_ms INTEGER NOT NULL DEFAULT 0,
	review_duration_ms INTEGER NOT NULL DEFAULT 0,
	review_finished_at INTEGER NOT NULL DEFAULT 0,
	suspect_reason TEXT NOT NULL DEFAULT '',
	ready_notified_at INTEGER NOT NULL DEFAULT 0,
	suspect_notified_at INTEGER NOT NULL DEFAULT 0,
	ready_notify_attempts INTEGER NOT NULL DEFAULT 0,
	ready_notify_last_at INTEGER NOT NULL DEFAULT 0,
	ready_notify_error TEXT NOT NULL DEFAULT '',
	remind_count INTEGER NOT NULL DEFAULT 0,
	last_remind_at INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_run_handoffs_case_state ON oncall_run_handoffs(case_id, state);
`

func initReadyHandoffSchema(db *sql.DB) error {
	if db == nil {
		return nil
	}
	_, err := db.Exec(readyHandoffSchema)
	return err
}

type oncallRunHandoff struct {
	RunID               string `json:"run_id"`
	CaseID              string `json:"case_id"`
	State               string `json:"state"`
	ConversationID      string `json:"conversation_id"`
	CleanReply          string `json:"clean_reply,omitempty"`
	MetaInner           string `json:"meta_inner,omitempty"`
	ReportSHA256        string `json:"report_sha256,omitempty"`
	DetectedAt          int64  `json:"detected_at"`
	WorkerDurationMs    int64  `json:"worker_duration_ms"`
	ReviewDurationMs    int64  `json:"review_duration_ms"`
	ReviewFinishedAt    int64  `json:"review_finished_at"`
	SuspectReason       string `json:"suspect_reason,omitempty"`
	ReadyNotifiedAt     int64  `json:"ready_notified_at"`
	SuspectNotifiedAt   int64  `json:"suspect_notified_at"`
	ReadyNotifyAttempts int    `json:"ready_notify_attempts"`
	ReadyNotifyLastAt   int64  `json:"ready_notify_last_at"`
	ReadyNotifyError    string `json:"ready_notify_error,omitempty"`
	RemindCount         int    `json:"remind_count"`
	LastRemindAt        int64  `json:"last_remind_at"`
	CreatedAt           int64  `json:"created_at"`
	UpdatedAt           int64  `json:"updated_at"`
}

type handoffStore interface {
	GetRunHandoff(runID string) (*oncallRunHandoff, error)
	UpsertRunHandoffSnapshot(snap oncallRunHandoff) (*oncallRunHandoff, bool, error)
	RecordReadyNotifySuccess(runID string, notifiedAtMs int64, markSuspect bool) error
	RecordReadyNotifyFailure(runID string, attemptAtMs int64, errMsg string) error
	RecordHandoffReminderSent(runID string, remindAtMs int64) error
	RecordHandoffReviewFinished(runID string, finishedAtMs int64) error
}

const selectRunHandoffCols = `
	run_id, case_id, COALESCE(state,''), COALESCE(conversation_id,''),
	COALESCE(clean_reply,''), COALESCE(meta_inner,''), COALESCE(report_sha256,''),
	COALESCE(detected_at,0), COALESCE(worker_duration_ms,0),
	COALESCE(review_duration_ms,0), COALESCE(review_finished_at,0),
	COALESCE(suspect_reason,''), COALESCE(ready_notified_at,0), COALESCE(suspect_notified_at,0),
	COALESCE(ready_notify_attempts,0), COALESCE(ready_notify_last_at,0), COALESCE(ready_notify_error,''),
	COALESCE(remind_count,0), COALESCE(last_remind_at,0),
	COALESCE(created_at,0), COALESCE(updated_at,0)
`

func scanRunHandoffRow(sc rowScanner) (oncallRunHandoff, error) {
	var h oncallRunHandoff
	err := sc.Scan(
		&h.RunID, &h.CaseID, &h.State, &h.ConversationID,
		&h.CleanReply, &h.MetaInner, &h.ReportSHA256,
		&h.DetectedAt, &h.WorkerDurationMs,
		&h.ReviewDurationMs, &h.ReviewFinishedAt,
		&h.SuspectReason, &h.ReadyNotifiedAt, &h.SuspectNotifiedAt,
		&h.ReadyNotifyAttempts, &h.ReadyNotifyLastAt, &h.ReadyNotifyError,
		&h.RemindCount, &h.LastRemindAt,
		&h.CreatedAt, &h.UpdatedAt,
	)
	return h, err
}

func (s *oncallStore) getRunHandoffLocked(runID string) (*oncallRunHandoff, error) {
	row := s.db.QueryRow("SELECT "+selectRunHandoffCols+" FROM oncall_run_handoffs WHERE run_id = ?", strings.TrimSpace(runID))
	h, err := scanRunHandoffRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &h, nil
}

func (s *oncallStore) GetRunHandoff(runID string) (*oncallRunHandoff, error) {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, fmt.Errorf("store closed")
	}
	return s.getRunHandoffLocked(runID)
}

// UpsertRunHandoffSnapshot stores an immutable first snapshot for run_id.
// Unsafe/suspect snapshots never persist clean_reply or meta_inner; if an existing
// report_sha256 changes later, state escalates to "suspect" without overwriting.
func (s *oncallStore) UpsertRunHandoffSnapshot(snap oncallRunHandoff) (*oncallRunHandoff, bool, error) {
	snap.RunID = strings.TrimSpace(snap.RunID)
	snap.CaseID = strings.TrimSpace(snap.CaseID)
	if snap.RunID == "" || snap.CaseID == "" {
		return nil, false, fmt.Errorf("run_id and case_id are required")
	}
	if snap.State != handoffStateReady {
		snap.CleanReply = ""
		snap.MetaInner = ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, false, fmt.Errorf("store closed")
	}
	nowMs := snap.UpdatedAt
	if nowMs <= 0 {
		nowMs = time.Now().UnixMilli()
	}
	if snap.CreatedAt <= 0 {
		snap.CreatedAt = nowMs
	}
	if snap.DetectedAt <= 0 {
		snap.DetectedAt = nowMs
	}
	if snap.WorkerDurationMs < 0 {
		snap.WorkerDurationMs = 0
	}

	existing, err := s.getRunHandoffLocked(snap.RunID)
	if err != nil {
		return nil, false, err
	}
	if existing == nil {
		_, err := s.db.Exec(`INSERT INTO oncall_run_handoffs (
			run_id, case_id, state, conversation_id,
			clean_reply, meta_inner, report_sha256,
			detected_at, worker_duration_ms, suspect_reason,
			created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			snap.RunID, snap.CaseID, snap.State, snap.ConversationID,
			snap.CleanReply, snap.MetaInner, snap.ReportSHA256,
			snap.DetectedAt, snap.WorkerDurationMs, snap.SuspectReason,
			snap.CreatedAt, nowMs,
		)
		if err != nil {
			return nil, false, err
		}
		cur, err := s.getRunHandoffLocked(snap.RunID)
		return cur, false, err
	}

	if existing.ReportSHA256 != "" && snap.ReportSHA256 != "" && existing.ReportSHA256 != snap.ReportSHA256 {
		reason := snapshotHashChangedSuspectCode
		if existing.State != handoffStateSuspect || existing.SuspectReason != reason {
			if _, err := s.db.Exec(
				`UPDATE oncall_run_handoffs SET state = ?, suspect_reason = ?, clean_reply = '', meta_inner = '', updated_at = ? WHERE run_id = ?`,
				handoffStateSuspect, reason, nowMs, snap.RunID,
			); err != nil {
				return nil, false, err
			}
		}
		cur, err := s.getRunHandoffLocked(snap.RunID)
		return cur, true, err
	}

	if snap.State == handoffStateSuspect && (existing.State != handoffStateSuspect || existing.SuspectReason != snap.SuspectReason) {
		reason := nonEmpty(snap.SuspectReason, existing.SuspectReason)
		if _, err := s.db.Exec(
			`UPDATE oncall_run_handoffs SET state = ?, suspect_reason = ?, clean_reply = '', meta_inner = '', updated_at = ? WHERE run_id = ?`,
			handoffStateSuspect, reason, nowMs, snap.RunID,
		); err != nil {
			return nil, false, err
		}
		cur, err := s.getRunHandoffLocked(snap.RunID)
		return cur, false, err
	}
	return existing, false, nil
}

func (s *oncallStore) RecordReadyNotifySuccess(runID string, notifiedAtMs int64, markSuspect bool) error {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return nil
	}
	if notifiedAtMs <= 0 {
		notifiedAtMs = time.Now().UnixMilli()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return fmt.Errorf("store closed")
	}
	if markSuspect {
		_, err := s.db.Exec(`UPDATE oncall_run_handoffs
			SET ready_notified_at = CASE WHEN ready_notified_at = 0 THEN ? ELSE ready_notified_at END,
			    suspect_notified_at = CASE WHEN suspect_notified_at = 0 THEN ? ELSE suspect_notified_at END,
			    ready_notify_attempts = ready_notify_attempts + 1,
			    ready_notify_last_at = ?, ready_notify_error = '', updated_at = ?
			WHERE run_id = ?`, notifiedAtMs, notifiedAtMs, notifiedAtMs, notifiedAtMs, runID)
		return err
	}
	_, err := s.db.Exec(`UPDATE oncall_run_handoffs
		SET ready_notified_at = CASE WHEN ready_notified_at = 0 THEN ? ELSE ready_notified_at END,
		    ready_notify_attempts = ready_notify_attempts + 1,
		    ready_notify_last_at = ?, ready_notify_error = '', updated_at = ?
		WHERE run_id = ?`, notifiedAtMs, notifiedAtMs, notifiedAtMs, runID)
	return err
}

func (s *oncallStore) RecordReadyNotifyFailure(runID string, attemptAtMs int64, errMsg string) error {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return nil
	}
	if attemptAtMs <= 0 {
		attemptAtMs = time.Now().UnixMilli()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return fmt.Errorf("store closed")
	}
	_, err := s.db.Exec(`UPDATE oncall_run_handoffs
		SET ready_notify_attempts = ready_notify_attempts + 1,
		    ready_notify_last_at = ?, ready_notify_error = ?, updated_at = ?
		WHERE run_id = ?`, attemptAtMs, truncRunesRaw(strings.TrimSpace(errMsg), 300), attemptAtMs, runID)
	return err
}

func (s *oncallStore) RecordHandoffReminderSent(runID string, remindAtMs int64) error {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return nil
	}
	if remindAtMs <= 0 {
		remindAtMs = time.Now().UnixMilli()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return fmt.Errorf("store closed")
	}
	_, err := s.db.Exec(`UPDATE oncall_run_handoffs
		SET remind_count = remind_count + 1, last_remind_at = ?, updated_at = ?
		WHERE run_id = ?`, remindAtMs, remindAtMs, runID)
	return err
}

func (s *oncallStore) RecordHandoffReviewFinished(runID string, finishedAtMs int64) error {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return nil
	}
	if finishedAtMs <= 0 {
		finishedAtMs = time.Now().UnixMilli()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return fmt.Errorf("store closed")
	}
	_, err := s.db.Exec(`UPDATE oncall_run_handoffs
		SET review_finished_at = CASE WHEN review_finished_at = 0 THEN ? ELSE review_finished_at END,
		    review_duration_ms = CASE
		        WHEN review_finished_at = 0 AND detected_at > 0 AND ? >= detected_at THEN ? - detected_at
		        ELSE review_duration_ms
		    END,
		    updated_at = ?
		WHERE run_id = ?`, finishedAtMs, finishedAtMs, finishedAtMs, finishedAtMs, runID)
	return err
}

func computeReportSnapshotHash(cleanReply, metaInner string) string {
	h := sha256.New()
	h.Write([]byte(strings.TrimSpace(cleanReply)))
	h.Write([]byte{0})
	h.Write([]byte(strings.TrimSpace(metaInner)))
	return hex.EncodeToString(h.Sum(nil))
}

func classifyValidationSuspectReason(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, unsafePathSuspectCode):
		return unsafePathSuspectCode
	case strings.Contains(msg, unsafeSecretSuspectCode):
		return unsafeSecretSuspectCode
	case strings.Contains(msg, "invalid_oncall_meta"):
		return "invalid_oncall_meta"
	default:
		return "unsafe_output_validation_failed"
	}
}

// --- Structured permission-receipt & post-receipt reply classification ---

var (
	additionalMetaBlockRe  = regexp.MustCompile(`(?is)<ADDITIONAL_METADATA>.*?</ADDITIONAL_METADATA>`)
	userRequestWrapRe      = regexp.MustCompile(`(?is)^\s*<USER_REQUEST>(.*)</USER_REQUEST>\s*$`)
	personaContextBlockRe  = regexp.MustCompile(`(?is)<persona-context\b[^>]*>(.*?)</persona-context>`)
	permissionNoticeLineRe = regexp.MustCompile(`(?i)^\[permission\s+[A-Za-z0-9_.:-]+\s+#[A-Za-z0-9_.:-]+\]\s+.+$`)
	markdownHeadingLineRe  = regexp.MustCompile(`(?m)^\s*#{1,6}\s+`)
	markdownFenceLineRe    = regexp.MustCompile("(?m)^\\s*(?:`{3,}|~{3,})")
	runIDMentionRe         = regexp.MustCompile(`\brrun_[A-Za-z0-9_]+\b`)
)

var permissionLineUserPromptKeywords = []string{
	"?", "？", "请帮", "请查", "请排查", "请重新", "请补充", "请核查",
	"再查", "顺便", "修正", "更正", "纠偏", "改判", "推翻", "重新检查", "重新核查", "另外",
}

const personaNotUserDecisionSuffix = "这不是用户本人的决定。"

func isPurePermissionNoticeLine(line string) bool {
	if !permissionNoticeLineRe.MatchString(line) || len([]rune(line)) > maxPermissionNoticeLineRunes {
		return false
	}
	if idx := strings.Index(line, personaNotUserDecisionSuffix); idx >= 0 {
		if strings.TrimSpace(line[idx+len(personaNotUserDecisionSuffix):]) != "" {
			return false
		}
	}
	if len(extractLogIDs(line)) > 0 {
		return false
	}
	for _, kw := range permissionLineUserPromptKeywords {
		if strings.Contains(line, kw) {
			return false
		}
	}
	return true
}

// isPermissionReceiptUserInput strictly recognizes Persona permission card receipts
// in both wrapped (<USER_REQUEST>...<persona-context>...</persona-context>[permission ...]</USER_REQUEST><ADDITIONAL_METADATA>...)
// and bare (<persona-context>...</persona-context>[permission ...]) forms.
// Rejects any user input containing real user text on the same line or extra lines.
func isPermissionReceiptUserInput(body string) bool {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return false
	}
	clean := strings.TrimSpace(additionalMetaBlockRe.ReplaceAllString(trimmed, ""))
	if clean == "" {
		return false
	}
	if strings.Contains(strings.ToLower(clean), "<user_request>") || strings.Contains(strings.ToLower(clean), "</user_request>") {
		m := userRequestWrapRe.FindStringSubmatch(clean)
		if len(m) != 2 {
			return false
		}
		clean = strings.TrimSpace(m[1])
	}

	ctxMatches := personaContextBlockRe.FindAllStringSubmatch(clean, -1)
	if len(ctxMatches) == 0 {
		return false
	}
	hasCardReceiptCtx := false
	for _, m := range ctxMatches {
		var pc struct {
			Kind    string `json:"kind"`
			Title   string `json:"title"`
			RelayID string `json:"relay_id"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(m[1])), &pc); err != nil {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(pc.Kind), "notice") &&
			strings.HasPrefix(strings.TrimSpace(pc.RelayID), "card-receipt-") &&
			(strings.TrimSpace(pc.Title) == "" || strings.EqualFold(strings.TrimSpace(pc.Title), "Persona")) {
			hasCardReceiptCtx = true
		}
	}
	if !hasCardReceiptCtx {
		return false
	}

	rest := strings.TrimSpace(personaContextBlockRe.ReplaceAllString(clean, "\n"))
	if rest == "" {
		return false
	}
	permLines := 0
	for _, rawLine := range strings.Split(rest, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if !isPurePermissionNoticeLine(line) {
			return false
		}
		permLines++
	}
	return permLines > 0
}

func isExactCompactCommand(body string) bool {
	trimmed := strings.TrimSpace(body)
	if strings.EqualFold(trimmed, "/compact") {
		return true
	}
	unwrapped := strings.TrimSpace(additionalMetaBlockRe.ReplaceAllString(trimmed, ""))
	if m := userRequestWrapRe.FindStringSubmatch(unwrapped); len(m) == 2 {
		inner := strings.TrimSpace(personaContextBlockRe.ReplaceAllString(m[1], ""))
		if strings.EqualFold(inner, "/compact") {
			return true
		}
	}
	return false
}

func isIgnorableReceiptUserInput(body string) bool {
	return isExactCompactCommand(body) || isPermissionReceiptUserInput(body)
}

var (
	receiptAckOpeners = []string{
		"收到该工具调用放行回执", "收到工具调用放行回执", "已收到该工具调用放行回执",
		"已收到工具调用放行回执", "收到该放行回执", "收到放行回执", "已收到该放行回执",
		"已收到放行回执", "收到权限放行回执", "收到上述放行回执", "收到权限回执",
	}
	receiptAckShortKeywords = []string{
		"放行回执", "权限回执", "收到该放行", "收到放行", "无新增动作",
		"已交付", "已完成并交付", "已在上一轮完成输出",
	}
	receiptAckPriorDeliveryKeywords = []string{
		"已在上一轮完成输出", "已在上轮完成输出", "已完成输出", "已交付",
		"已完成并交付", "无新增动作", "无新增排查", "无需新增", "无需重复",
		"无需再", "保持原结论", "沿用原结论", "维持原结论", "不再重复", "无变化", "结论不变",
	}
	receiptAckCorrectionKeywords = []string{
		"修正", "更正", "纠偏", "有误", "错误结论", "推翻", "改判", "新发现",
		"重新排查", "重新核查", "重新检查", "更新结论", "结论变更", "补充说明新",
		"补充新", "其实不是", "实际上是", "并非之前", "刚才看错", "遗漏了", "改写结论", "重新定位",
	}
)

func classifyPostReceiptAssistantReply(ackBody, origRawReply, runID string) (bool, string) {
	trimmed := strings.TrimSpace(ackBody)
	if trimmed == "" {
		return true, ""
	}
	if hasCompletedOncallMeta(trimmed) {
		return false, "post_receipt_contains_oncall_meta"
	}
	if markdownHeadingLineRe.MatchString(trimmed) || cardTableSepRe.MatchString(trimmed) || markdownFenceLineRe.MatchString(trimmed) {
		return false, "post_receipt_structured_markdown"
	}
	for _, kw := range receiptAckCorrectionKeywords {
		if strings.Contains(trimmed, kw) {
			return false, "post_receipt_possible_correction"
		}
	}
	runeLen := len([]rune(trimmed))
	if runeLen > maxReceiptAckRunes {
		return false, "post_receipt_reply_too_long"
	}
	for _, lid := range extractLogIDs(trimmed) {
		if !strings.Contains(origRawReply, lid) {
			return false, "post_receipt_new_log_id"
		}
	}
	for _, rid := range runIDMentionRe.FindAllString(trimmed, -1) {
		if rid != runID && !strings.Contains(origRawReply, rid) {
			return false, "post_receipt_different_run_id"
		}
	}

	hasOpener := false
	for _, op := range receiptAckOpeners {
		if strings.HasPrefix(trimmed, op) {
			hasOpener = true
			break
		}
	}
	hasPriorDelivery := false
	for _, kw := range receiptAckPriorDeliveryKeywords {
		if strings.Contains(trimmed, kw) {
			hasPriorDelivery = true
			break
		}
	}

	if runeLen > shortReceiptAckRunes {
		if !hasOpener {
			return false, "post_receipt_missing_ack_opener"
		}
		if !hasPriorDelivery {
			return false, "post_receipt_missing_prior_delivery_confirm"
		}
		return true, ""
	}
	if hasOpener {
		return true, ""
	}
	for _, kw := range receiptAckShortKeywords {
		if strings.Contains(trimmed, kw) {
			return true, ""
		}
	}
	return false, "post_receipt_unverified_reply"
}

// --- Unified fail-closed bound transcript inspection ---

type boundTranscriptStatus string

const (
	boundTranscriptIncomplete boundTranscriptStatus = "incomplete"
	boundTranscriptReady      boundTranscriptStatus = "ready"
	boundTranscriptSuspect    boundTranscriptStatus = "suspect"
)

type boundTranscriptInspection struct {
	Status          boundTranscriptStatus
	RawReply        string
	CleanReply      string
	MetaInner       string
	Meta            parsedOncallMeta
	ReportSHA256    string
	CompletedAt     time.Time
	SuspectReason   string
	ErrCode         string
	ErrDetail       string
	SkippedReceipts int
	SkippedAcks     int
}

func (r boundTranscriptInspection) asError() error {
	if r.Status == boundTranscriptReady {
		return nil
	}
	code := nonEmpty(r.ErrCode, "missing_reply_for_run")
	detail := nonEmpty(r.ErrDetail, r.SuspectReason)
	if detail == "" {
		return fmt.Errorf("%s", code)
	}
	return fmt.Errorf("%s: %s", code, detail)
}

type transcriptEntry struct {
	Type      string            `json:"type"`
	Role      string            `json:"role"`
	Status    string            `json:"status"`
	CreatedAt string            `json:"created_at"`
	Timestamp string            `json:"timestamp"`
	Content   string            `json:"content"`
	Text      string            `json:"text"`
	ToolCalls []json.RawMessage `json:"tool_calls"`
}

func (e transcriptEntry) body() string {
	if e.Content != "" {
		return e.Content
	}
	return e.Text
}

func (e transcriptEntry) isUser() bool {
	return strings.EqualFold(e.Type, "USER_INPUT") || strings.EqualFold(e.Role, "user")
}

func (e transcriptEntry) isAssistant() bool {
	return strings.EqualFold(e.Type, "PLANNER_RESPONSE") || (e.Type == "" && strings.EqualFold(e.Role, "assistant"))
}

func isTerminalAssistantStatus(status string) bool {
	s := strings.TrimSpace(status)
	return s == "" || strings.EqualFold(s, "DONE") || strings.EqualFold(s, "COMPLETED")
}

func inspectBoundTranscriptTail(tail []byte, fallbackModTime time.Time, runID string, enforceRunStartMs int64) boundTranscriptInspection {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return boundTranscriptInspection{
			Status: boundTranscriptIncomplete, ErrCode: "run_id_mismatch", ErrDetail: "expected non-empty run_id",
		}
	}

	lines := bytes.Split(tail, []byte{'\n'})
	var postReceiptReplies []string
	skippedReceipts := 0

	for i := len(lines) - 1; i >= 0; i-- {
		line := bytes.TrimSpace(lines[i])
		if len(line) == 0 {
			continue
		}
		// Fail closed on corrupted/partial trailing JSON lines instead of skipping to stale turns.
		var entry transcriptEntry
		if line[0] != '{' || json.Unmarshal(line, &entry) != nil {
			return boundTranscriptInspection{
				Status:    boundTranscriptIncomplete,
				ErrCode:   "corrupted_transcript_tail",
				ErrDetail: fmt.Sprintf("malformed or partial transcript line encountered while scanning run %s", runID),
			}
		}
		body := strings.TrimSpace(entry.body())
		if entry.isUser() {
			if isIgnorableReceiptUserInput(body) {
				if isPermissionReceiptUserInput(body) {
					skippedReceipts++
				}
				continue
			}
			return boundTranscriptInspection{
				Status:    boundTranscriptIncomplete,
				ErrCode:   "missing_reply_for_run",
				ErrDetail: fmt.Sprintf("encountered USER_INPUT before assistant reply for run %s", runID),
			}
		}
		if !entry.isAssistant() {
			continue
		}
		// Reject non-DONE/in-progress/failed assistant entries instead of skipping past them.
		if !isTerminalAssistantStatus(entry.Status) {
			return boundTranscriptInspection{
				Status:    boundTranscriptIncomplete,
				ErrCode:   "planner_response_not_done",
				ErrDetail: fmt.Sprintf("latest assistant entry has non-terminal status %q for run %s", strings.TrimSpace(entry.Status), runID),
			}
		}
		if len(entry.ToolCalls) > 0 {
			return boundTranscriptInspection{
				Status:    boundTranscriptIncomplete,
				ErrCode:   "missing_reply_for_run",
				ErrDetail: fmt.Sprintf("latest assistant turn is still invoking tools for run %s", runID),
			}
		}
		if body == "" {
			continue
		}

		_, _, metaInner, hasMeta := findLastOncallMetaSpan(body)
		if !hasMeta {
			if prevBody, isUser := prevNonEmptyTranscriptEntry(lines, i); isUser && isPermissionReceiptUserInput(prevBody) {
				if len(postReceiptReplies) < maxPostReceiptRepliesScan {
					postReceiptReplies = append(postReceiptReplies, body)
					continue
				}
				return boundTranscriptInspection{
					Status:    boundTranscriptIncomplete,
					ErrCode:   "missing_oncall_meta",
					ErrDetail: "exceeded maximum post-receipt scan depth without locating <ONCALL_META>; pass explicit reply_markdown",
				}
			}
			return boundTranscriptInspection{
				Status:    boundTranscriptIncomplete,
				ErrCode:   "missing_oncall_meta",
				ErrDetail: "latest bound reply lacks complete <ONCALL_META>; pass explicit reply_markdown",
			}
		}

		var strictMeta parsedOncallMeta
		if err := json.Unmarshal([]byte(metaInner), &strictMeta); err != nil {
			return boundTranscriptInspection{
				Status:    boundTranscriptIncomplete,
				ErrCode:   "invalid_oncall_meta",
				ErrDetail: "invalid JSON inside <ONCALL_META>; pass explicit reply_markdown",
			}
		}
		clean, parsed := parseAndStripOncallMeta(body)
		if strings.TrimSpace(parsed.RunID) != runID {
			return boundTranscriptInspection{
				Status:    boundTranscriptIncomplete,
				ErrCode:   "run_id_mismatch",
				ErrDetail: fmt.Sprintf("bound <ONCALL_META>.run_id=%q does not match expected %q; pass explicit reply_markdown", strings.TrimSpace(parsed.RunID), runID),
			}
		}
		if strings.TrimSpace(clean) == "" {
			return boundTranscriptInspection{
				Status:    boundTranscriptIncomplete,
				ErrCode:   "missing_reply_for_run",
				ErrDetail: "bound reply body is empty after stripping <ONCALL_META>",
			}
		}

		ts := parseTranscriptTimestamp(entry.CreatedAt)
		if ts.IsZero() {
			ts = parseTranscriptTimestamp(entry.Timestamp)
		}
		if ts.IsZero() {
			ts = fallbackModTime
		}
		if enforceRunStartMs > 0 && (ts.IsZero() || ts.UnixMilli() < enforceRunStartMs) {
			return boundTranscriptInspection{
				Status:    boundTranscriptIncomplete,
				ErrCode:   "stale_turn_reply",
				ErrDetail: fmt.Sprintf("bound reply timestamp predates run %s start", runID),
			}
		}

		// Keep only the typed contract. Unknown fields and discarded private
		// notes must never enter the durable snapshot, even when quoted in JSON.
		canonical, err := json.Marshal(parsed)
		if err != nil {
			return boundTranscriptInspection{Status: boundTranscriptIncomplete, ErrCode: "invalid_oncall_meta"}
		}
		metaInner = string(canonical)
		reportHash := computeReportSnapshotHash(clean, metaInner)
		for _, ackBody := range postReceiptReplies {
			if ok, suspectReason := classifyPostReceiptAssistantReply(ackBody, body, runID); !ok {
				return boundTranscriptInspection{
					Status:          boundTranscriptSuspect,
					RawReply:        body,
					CleanReply:      clean,
					MetaInner:       metaInner,
					Meta:            parsed,
					ReportSHA256:    reportHash,
					CompletedAt:     ts,
					SuspectReason:   suspectReason,
					ErrCode:         "suspect_post_report_reply",
					ErrDetail:       fmt.Sprintf("post-receipt assistant reply requires Main Agent review (%s); inspect via agent_read and pass explicit reply_markdown", suspectReason),
					SkippedReceipts: skippedReceipts,
					SkippedAcks:     len(postReceiptReplies),
				}
			}
		}

		return boundTranscriptInspection{
			Status:          boundTranscriptReady,
			RawReply:        body,
			CleanReply:      clean,
			MetaInner:       metaInner,
			Meta:            parsed,
			ReportSHA256:    reportHash,
			CompletedAt:     ts,
			SkippedReceipts: skippedReceipts,
			SkippedAcks:     len(postReceiptReplies),
		}
	}

	return boundTranscriptInspection{
		Status:          boundTranscriptIncomplete,
		ErrCode:         "missing_reply_for_run",
		ErrDetail:       fmt.Sprintf("no assistant reply found for run %s", runID),
		SkippedReceipts: skippedReceipts,
		SkippedAcks:     len(postReceiptReplies),
	}
}

func inspectBoundTranscriptForRun(brainDir, convID, runID string, enforceRunStartMs int64, initialMaxBytes int64) boundTranscriptInspection {
	convID = strings.TrimSpace(convID)
	runID = strings.TrimSpace(runID)
	if !isSafeConversationID(convID) {
		return boundTranscriptInspection{
			Status: boundTranscriptIncomplete, ErrCode: "invalid_bound_conversation_id", ErrDetail: fmt.Sprintf("unsafe conversation id %q", convID),
		}
	}
	if runID == "" {
		return boundTranscriptInspection{
			Status: boundTranscriptIncomplete, ErrCode: "run_id_mismatch", ErrDetail: "expected non-empty run_id",
		}
	}

	root := strings.TrimSpace(brainDir)
	if root == "" {
		root = defaultTranscriptBrainDir()
	}
	absRoot, absErr := filepath.Abs(root)
	if absErr != nil {
		return boundTranscriptInspection{Status: boundTranscriptIncomplete, ErrCode: "invalid_bound_transcript_path", ErrDetail: absErr.Error()}
	}
	prefix := absRoot + string(os.PathSeparator)

	convDir := filepath.Join(absRoot, convID)
	if !strings.HasPrefix(convDir, prefix) {
		return boundTranscriptInspection{Status: boundTranscriptIncomplete, ErrCode: "invalid_bound_conversation_id", ErrDetail: "path escapes brain dir"}
	}
	if dirInfo, lErr := os.Lstat(convDir); lErr == nil && dirInfo.Mode()&os.ModeSymlink != 0 {
		return boundTranscriptInspection{Status: boundTranscriptIncomplete, ErrCode: "invalid_bound_conversation_id", ErrDetail: "symlink rejected"}
	}

	logDir := filepath.Join(convDir, ".system_generated", "logs")
	if !safeTranscriptParents(logDir) {
		return boundTranscriptInspection{Status: boundTranscriptIncomplete, ErrCode: "invalid_bound_transcript_path", ErrDetail: "unsafe transcript directory"}
	}
	candidates := []struct {
		path      string
		baseBytes int64
	}{
		{path: filepath.Join(logDir, "transcript_full.jsonl"), baseBytes: maxTranscriptFullTailBytes},
		{path: filepath.Join(logDir, "transcript.jsonl"), baseBytes: maxTranscriptTailBytes},
	}

	for _, cand := range candidates {
		absCand, cErr := filepath.Abs(cand.path)
		if cErr != nil || !strings.HasPrefix(absCand, prefix) {
			return boundTranscriptInspection{Status: boundTranscriptIncomplete, ErrCode: "invalid_bound_transcript_path", ErrDetail: "path escapes brain dir"}
		}
		st, lErr := os.Lstat(absCand)
		if lErr != nil {
			if os.IsNotExist(lErr) {
				continue
			}
			return boundTranscriptInspection{Status: boundTranscriptIncomplete, ErrCode: "bound_transcript_read_failed", ErrDetail: lErr.Error()}
		}
		if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
			return boundTranscriptInspection{Status: boundTranscriptIncomplete, ErrCode: "invalid_bound_transcript_path", ErrDetail: "symlink or non-regular file rejected"}
		}
		if st.Size() == 0 {
			continue
		}

		readBytes := cand.baseBytes
		if initialMaxBytes > readBytes {
			readBytes = initialMaxBytes
		}
		tail, modTime, rErr := readFileTailWithModTime(absCand, readBytes)
		if rErr != nil {
			return boundTranscriptInspection{Status: boundTranscriptIncomplete, ErrCode: "bound_transcript_read_failed", ErrDetail: rErr.Error()}
		}
		if len(tail) == 0 && st.Size() > readBytes && readBytes < maxBoundOutputReadBytes {
			tail, modTime, rErr = readFileTailWithModTime(absCand, maxBoundOutputReadBytes)
		}
		if rErr != nil || len(tail) == 0 {
			return boundTranscriptInspection{Status: boundTranscriptIncomplete, ErrCode: "bound_transcript_read_failed", ErrDetail: "no complete line within read budget"}
		}
		res := inspectBoundTranscriptTail(tail, modTime, runID, enforceRunStartMs)
		if res.Status == boundTranscriptIncomplete &&
			res.ErrCode == "missing_reply_for_run" &&
			(res.SkippedReceipts > 0 || res.SkippedAcks > 0) &&
			st.Size() > readBytes && readBytes < maxBoundOutputReadBytes {
			if bigTail, bigMod, bigErr := readFileTailWithModTime(absCand, maxBoundOutputReadBytes); bigErr == nil && len(bigTail) > 0 {
				res = inspectBoundTranscriptTail(bigTail, bigMod, runID, enforceRunStartMs)
			}
		}
		return res
	}

	return boundTranscriptInspection{
		Status:    boundTranscriptIncomplete,
		ErrCode:   "bound_transcript_not_found",
		ErrDetail: fmt.Sprintf("no readable transcript for conversation %s", convID),
	}
}

// --- CompletePersonaInvestigation bound-output resolver (preserves full report, no 4500 truncation) ---

type resolvedBoundOutput struct {
	CleanReply   string
	Meta         parsedOncallMeta
	ReportSHA256 string
}

func resolveBoundOutputForComplete(store *oncallStore, brainDir, caseID string, run *oncallRun, reviewedHash string, nowMs int64) (resolvedBoundOutput, error) {
	return inspectBoundOutput(store, brainDir, caseID, run, reviewedHash, nowMs, true)
}
func inspectBoundOutput(store *oncallStore, brainDir, caseID string, run *oncallRun, reviewedHash string, nowMs int64, recordChange bool) (resolvedBoundOutput, error) {
	convID, bErr := store.GetRunBoundAgyConversationID(run.ID)
	if bErr != nil {
		return resolvedBoundOutput{}, bErr
	}
	if convID == "" {
		return resolvedBoundOutput{}, fmt.Errorf("missing_bound_conversation: no bound agy_conversation_id for case %s run %s (non-AGY runtimes or unbound runs must pass explicit reply_markdown)", caseID, run.ID)
	}

	snap, sErr := store.GetRunHandoff(run.ID)
	if sErr != nil {
		return resolvedBoundOutput{}, sErr
	}
	if snap != nil && snap.State == handoffStateSuspect {
		if snap.SuspectReason == snapshotHashChangedSuspectCode {
			return resolvedBoundOutput{}, fmt.Errorf("bound_output_changed: run %s snapshot hash changed after ready lock; inspect via agent_read and pass explicit reply_markdown", run.ID)
		}
		return resolvedBoundOutput{}, fmt.Errorf("suspect_post_report_reply: inspect current turn and submit explicit reply_markdown")
	}

	wantHash := strings.ToLower(strings.TrimSpace(reviewedHash))
	live := inspectBoundTranscriptForRun(brainDir, convID, run.ID, 0, maxBoundOutputReadBytes)

	var (
		cleanReply   string
		meta         parsedOncallMeta
		reportSHA256 string
	)

	switch live.Status {
	case boundTranscriptSuspect:
		return resolvedBoundOutput{}, live.asError()

	case boundTranscriptReady:
		safeClean, vErr := validateReviewedReport(live.CleanReply, "", live.Meta)
		if vErr != nil {
			return resolvedBoundOutput{}, vErr
		}
		liveHash := computeReportSnapshotHash(safeClean, live.MetaInner)
		if snap != nil && snap.State == handoffStateReady && snap.ReportSHA256 != "" && liveHash != snap.ReportSHA256 {
			if recordChange {
				_, _, _ = store.UpsertRunHandoffSnapshot(oncallRunHandoff{
					RunID:          run.ID,
					CaseID:         caseID,
					State:          handoffStateSuspect,
					ConversationID: convID,
					ReportSHA256:   liveHash,
					SuspectReason:  snapshotHashChangedSuspectCode,
					UpdatedAt:      nowMs,
				})
			}
			return resolvedBoundOutput{}, fmt.Errorf("bound_output_changed: bound transcript report hash changed since ready snapshot (snapshot=%s, current=%s); please re-review via agent_read and pass explicit reply_markdown",
				snap.ReportSHA256, liveHash)
		}
		cleanReply = safeClean
		meta = live.Meta
		reportSHA256 = liveHash

	default:
		// Missing/rotated transcript may ONLY fall back to a same-run, same-conversation safe snapshot
		// when caller explicitly proves review via reviewed_hash; otherwise fail closed.
		if live.ErrCode == "bound_transcript_not_found" &&
			wantHash != "" &&
			snap != nil && snap.State == handoffStateReady &&
			snap.RunID == run.ID && snap.ConversationID == convID &&
			strings.TrimSpace(snap.CleanReply) != "" && strings.TrimSpace(snap.MetaInner) != "" &&
			strings.EqualFold(wantHash, snap.ReportSHA256) {
			var snapMeta parsedOncallMeta
			if err := json.Unmarshal([]byte(snap.MetaInner), &snapMeta); err != nil {
				return resolvedBoundOutput{}, fmt.Errorf("invalid_oncall_meta: invalid snapshot metadata; pass explicit reply_markdown")
			}
			snapMeta.Problem = nonEmpty(snapMeta.Problem, snapMeta.Signal)
			snapMeta.RootCause = nonEmpty(snapMeta.RootCause, snapMeta.Finding)
			if snapMeta.Kind == "correction" {
				snapMeta.FollowupType = "correction"
			}
			if strings.TrimSpace(snapMeta.RunID) != run.ID {
				return resolvedBoundOutput{}, fmt.Errorf("run_id_mismatch: snapshot run_id mismatch; pass explicit reply_markdown")
			}
			safeClean, vErr := validateReviewedReport(snap.CleanReply, "", snapMeta)
			if vErr != nil {
				return resolvedBoundOutput{}, vErr
			}
			cleanReply = safeClean
			meta = snapMeta
			reportSHA256 = computeReportSnapshotHash(safeClean, snap.MetaInner)
		} else {
			return resolvedBoundOutput{}, live.asError()
		}
	}

	if wantHash != "" && !strings.EqualFold(wantHash, reportSHA256) {
		return resolvedBoundOutput{}, fmt.Errorf("reviewed_hash_mismatch: expected %s, got %s; please re-review via agent_read", wantHash, reportSHA256)
	}
	if strings.TrimSpace(cleanReply) == "" {
		return resolvedBoundOutput{}, fmt.Errorf("missing_reply_for_run: bound output empty after sanitization")
	}
	return resolvedBoundOutput{
		CleanReply:   cleanReply,
		Meta:         meta,
		ReportSHA256: reportSHA256,
	}, nil
}

func handoffTimestampMs(ts time.Time, fallbackMs int64) int64 {
	if !ts.IsZero() {
		return ts.UnixMilli()
	}
	return fallbackMs
}

func readyNotifyBackoff(attempts int, base, maxDur time.Duration) time.Duration {
	if attempts <= 0 {
		return 0
	}
	if base <= 0 {
		base = defaultReadyNotifyBaseBackoff
	}
	if maxDur <= 0 {
		maxDur = defaultReadyNotifyMaxBackoff
	}
	d := base
	for i := 1; i < attempts && d < maxDur; i++ {
		d *= 2
		if d >= maxDur {
			return maxDur
		}
	}
	if d > maxDur {
		return maxDur
	}
	return d
}

func buildResultReadyEvent(c activeInvestigatingCase, ho oncallRunHandoff) wire.AssistantEventParams {
	chatName := nonEmpty(c.ChatName, "未知群")
	runID := nonEmpty(strings.TrimSpace(c.RunID), "(无)")
	todoID := nonEmpty(strings.TrimSpace(c.PersonaTodoID), "(无)")
	sessionID := nonEmpty(strings.TrimSpace(c.PersonaSessionID), "(无)")
	isSuspect := ho.State == handoffStateSuspect

	keyPrefix := "oncall-result-ready:"
	titlePrefix := "[诊断助手结果就绪]"
	state := wire.AssistantEventState("result_ready")
	severity := wire.AssistantEventSeverityInfo
	if isSuspect {
		keyPrefix = "oncall-result-review:"
		titlePrefix = "[诊断助手结果待复核]"
		state = wire.AssistantEventState("review_required")
		severity = wire.AssistantEventSeverityWarning
	}
	key := truncRunes(keyPrefix+strings.TrimSpace(c.CaseID)+":"+strings.TrimSpace(c.RunID), 128)
	title := truncRunes(fmt.Sprintf("%s Case #%d · %s", titlePrefix, c.CaseSeq, chatName), 200)

	var b strings.Builder
	fmt.Fprintf(&b, "- case_id: %s\n", strings.TrimSpace(c.CaseID))
	fmt.Fprintf(&b, "- case_seq: %d\n", c.CaseSeq)
	fmt.Fprintf(&b, "- run_id: %s\n", runID)
	fmt.Fprintf(&b, "- persona_todo_id: %s\n", todoID)
	fmt.Fprintf(&b, "- persona_session_id: %s\n", sessionID)
	fmt.Fprintf(&b, "- agy_conversation_id: %s\n", strings.TrimSpace(c.AgyConversationID))
	fmt.Fprintf(&b, "- handoff_state: %s\n", nonEmpty(ho.State, handoffStateReady))
	if ho.ReportSHA256 != "" {
		fmt.Fprintf(&b, "- reviewed_hash: %s\n", ho.ReportSHA256)
	}
	if ho.WorkerDurationMs > 0 {
		fmt.Fprintf(&b, "- worker_duration_ms: %d\n", ho.WorkerDurationMs)
	}
	if ho.SuspectReason != "" {
		fmt.Fprintf(&b, "- suspect_reason: %s\n", ho.SuspectReason)
	}

	var actionHint string
	if isSuspect {
		actionHint = "检测到报告后存在待核查回复、签名变更或脱敏拦截（" + nonEmpty(ho.SuspectReason, "suspect") + "）。请先用 agent_read 完整复核确认最终版本与脱敏安全，再显式传 reply_markdown 调用 feishuoncall_complete(case_ref, run_id, reply_markdown=...)；若本轮已收口则幂等忽略。"
		b.WriteString("\n### 存疑复核说明\n")
	} else {
		actionHint = "AGY 排障子 Agent 已输出完整同轮结论并完成安全快照锁定。请先用 agent_read 复核只读边界与脱敏安全；合规时直接调 feishuoncall_complete(case_ref, run_id, use_bound_output=true, reviewed_hash=...) 原地刷卡（若需脱敏修正则显式传 reply_markdown）；若原生督办已先完成本轮则按 run_id 幂等忽略。"
		b.WriteString("\n### 快速交接说明\n")
	}
	b.WriteString(actionHint)

	return wire.AssistantEventParams{
		Key:        key,
		Severity:   severity,
		Title:      title,
		Body:       truncRunes(b.String(), 3900),
		ActionHint: truncRunes(actionHint, 480),
		State:      state,
		Replace:    wire.AssistantEventReplaceFalse,
	}
}
