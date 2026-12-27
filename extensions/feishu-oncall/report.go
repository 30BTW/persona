package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

var (
	// Bound assignment value at common field/markdown delimiters so safe flags or
	// masked tokens in comma/query/code lists (e.g. hasAccessToken=false,uid=1) are
	// evaluated individually while any adjacent real credential still triggers.
	reportSecretAssignRe = regexp.MustCompile(`(?i)(?:token|secret|password|passwd|apikey|api_key|cookie|authorization|bearer|credential)(?:\\?["'])?\s*[:=]\s*([^\s,;)\]}，；。）】` + "`" + `&]+)`)
	quotedAssignment     = regexp.MustCompile(`("(?:[^"\\]|\\.)*")\s*:\s*("(?:[^"\\]|\\.)*"|[^\s,}\]]+)`)
	protectedKey         = regexp.MustCompile(`(?i)(?:token|secret|password|passwd|api[_-]?key|cookie|authorization|bearer|credential)$`)
	maskedAsterisksRe    = regexp.MustCompile(`\*{3,}`)
)

func isSafeSecretAssignmentValue(raw string) bool {
	v := strings.TrimSpace(raw)
	for range 2 {
		v = strings.TrimPrefix(v, `\"`)
		v = strings.TrimSuffix(v, `\"`)
		v = strings.Trim(v, `"'`)
		if strings.HasSuffix(v, "**") && !strings.HasSuffix(v, "***") {
			v = strings.TrimSuffix(v, "**")
		}
		v = strings.TrimRight(v, ".。")
	}
	if v == "" {
		return true
	}
	switch strings.ToLower(v) {
	case "true", "false", "redacted", "<redacted>", "[redacted]", "(redacted)", "已脱敏", "<已脱敏>", "[已脱敏]":
		return true
	}
	// Accept explicitly masked placeholders containing >=3 consecutive asterisks
	// (e.g. DocToken=demo***xyz, secret=****) while still rejecting long unmasked
	// prefixes/suffixes with asterisks appended.
	if maskedAsterisksRe.MatchString(v) {
		parts := maskedAsterisksRe.Split(v, -1)
		totalRunes := 0
		for _, p := range parts {
			n := len([]rune(p))
			if n > 8 {
				return false
			}
			totalRunes += n
		}
		if totalRunes <= 12 {
			return true
		}
	}
	return false
}

func checkVisible(parts ...string) error {
	for _, part := range parts {
		if detectUnsafeLocalAbsPath(part) != "" {
			return errors.New("unsafe_output_absolute_path: remove local paths before submitting")
		}
		if hasUnsafeSecret(part) {
			return errors.New("unsafe_output_secret: redact credentials before submitting")
		}
	}
	return nil
}

func hasUnsafeSecret(s string) bool {
	// Decode quoted JSON pairs even inside Markdown or a larger report.
	for _, pair := range quotedAssignment.FindAllStringSubmatch(s, -1) {
		var key, value string
		if json.Unmarshal([]byte(pair[1]), &key) != nil || !protectedKey.MatchString(key) {
			continue
		}
		if json.Unmarshal([]byte(pair[2]), &value) != nil {
			value = pair[2]
		}
		if !isSafeSecretAssignmentValue(value) {
			return true
		}
	}
	if bearerTokenRe.MatchString(s) {
		return true
	}
	for _, m := range reportSecretAssignRe.FindAllStringSubmatch(s, -1) {
		if len(m) > 1 && !isSafeSecretAssignmentValue(m[1]) {
			return true
		}
	}
	return false
}

// One serial consumer per queue, including an immediate recovery pass on startup.
// Database claims, not the ticker, determine when individual records are due.
func recoverPending(ctx context.Context, retry func(context.Context)) {
	ticker := time.NewTicker(4 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		retry(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Run before either completion path mutates a case. Reject unsafe data rather
// than silently dropping evidence. Only the view is subject to Card 2.0 limits.
func validateReviewedReport(body, failure string, meta parsedOncallMeta) (string, error) {
	fields, err := json.Marshal(meta)
	if err != nil {
		return "", err
	}
	if err := checkVisible(body, failure, string(fields)); err != nil {
		return "", err
	}
	if strings.Contains(strings.ToUpper(body), "</ONCALL_META>") {
		return "", errors.New("invalid_oncall_meta: submit a single report envelope")
	}
	// len(body) is a byte count and thus always >= the number of runes.
	clean := sanitizeReplyText(body, len(body)+1)
	if clean == "" && failure == "" {
		return "", errors.New("empty report after sanitization")
	}
	return clean, nil
}

// A callback can lose its position as latest run while waiting for I/O. Read
// the current generation inside the file writer lock. Never hold the DB lock
// during filesystem work. All completed turns remain in oncall_runs.
func (b *feishuBot) writeLatestReport(runID string, item oncallCase, senderName, triggerText, replyMarkdown string) string {
	s := b.store
	s.archiveMu.Lock()
	defer s.archiveMu.Unlock()
	s.mu.Lock()
	var latest string
	if s.db != nil {
		_ = s.db.QueryRow("SELECT id FROM oncall_runs WHERE case_id=? ORDER BY rowid DESC LIMIT 1", item.ID).Scan(&latest)
	}
	s.mu.Unlock()
	if latest == "" || latest != runID {
		return ""
	}
	return writeCaseReportMarkdown(b.cfg.effectiveDataDir(), item, senderName, triggerText, replyMarkdown)
}

func (s *oncallStore) readRunReport(ref, runID string) (string, error) {
	c, err := s.GetCaseByRef(ref)
	if err != nil || c == nil {
		return "", errors.New("case not found")
	}
	r, err := s.GetRun(runID)
	if err != nil || r == nil || r.CaseID != c.ID {
		return "", errors.New("run not found in this case")
	}
	if r.Status == "running" {
		h, err := s.GetRunHandoff(r.ID)
		if err != nil {
			return "", err
		}
		if h != nil && h.CaseID == c.ID && h.State == handoffStateReady {
			if computeReportSnapshotHash(h.CleanReply, h.MetaInner) != h.ReportSHA256 || checkVisible(h.CleanReply, h.MetaInner) != nil {
				return "", errors.New("review snapshot unavailable")
			}
			return fmt.Sprintf("Review before completing.\nreviewed_hash: %s\nreply_markdown:\n%s\n<ONCALL_META>%s</ONCALL_META>", h.ReportSHA256, h.CleanReply, h.MetaInner), nil
		}
	}
	return fmt.Sprintf("# 诊断助手 #%d · %s\n- 排查状态 %s，耗时 %d ms\n%s\n%s",
		c.Seq, r.ID, r.Status, r.DurationMs, s.deliverySummary(c.ID, r.ID), nonEmpty(r.OutputText, r.Error)), nil
}

// Select from runs first so an active or historical turn never inherits a
// different turn's delivery acknowledgement. Never return payloads or API errors.
func (s *oncallStore) deliverySummary(caseID, runID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return ""
	}
	var id, status, mention string
	var count int
	var trigger, start, done, sent, ready, notified int64
	err := s.db.QueryRow(`SELECT r.id,coalesce(d.status,''),coalesce(d.attempts,0),coalesce(d.handoff_status,''),
 r.started_at,coalesce(r.finished_at,0),coalesce(d.sent_at,0),coalesce(h.detected_at,0),coalesce(h.ready_notified_at,0),
 coalesce((SELECT j.triggered_at FROM persona_jobs j WHERE j.run_id=r.id AND j.case_id=r.case_id LIMIT 1),0)
 FROM oncall_runs r LEFT JOIN oncall_deliveries d ON d.run_id=r.id AND d.case_id=r.case_id
 LEFT JOIN oncall_run_handoffs h ON h.run_id=r.id AND h.case_id=r.case_id
 WHERE r.case_id=? AND (?='' OR r.id=?) ORDER BY r.rowid DESC LIMIT 1`, caseID, runID, runID).Scan(&id, &status, &count, &mention, &start, &done, &sent, &ready, &notified, &trigger)
	if err != nil {
		return ""
	}
	var b strings.Builder
	if status != "" {
		fmt.Fprintf(&b, "- 轮次 %s，卡片投递 %s，尝试 %d 次，下游提醒 %s\n", id, status, count, nonEmpty(mention, "无"))
	}
	segment := func(label string, a, z int64) {
		if a > 0 && z >= a {
			fmt.Fprintf(&b, "- %s %d ms\n", label, z-a)
		}
	}
	segment("建轮至报告产出", start, ready)
	segment("报告产出至就绪通知确认", ready, notified)
	segment("报告产出至结案入库", ready, done)
	segment("结案入库至飞书确认", done, sent)
	segment("建轮至飞书确认", start, sent)
	segment("消息触发至飞书确认", trigger, sent)
	return b.String()
}
