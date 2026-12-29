package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"time"
)

type alertTopic struct {
	ID            string `json:"incident_id"`
	ChatID        string `json:"chat_id"`
	RootMessageID string `json:"root_message_id"`
	CaseID        string `json:"case_id,omitempty"`
	Severity      string `json:"severity"`
	Status        string `json:"status"`
	Summary       string `json:"summary"`
	Count         int    `json:"event_count"`
	CreatedAt     int64  `json:"created_at"`
	UpdatedAt     int64  `json:"updated_at"`
	RecoveredAt   int64  `json:"recovered_at,omitempty"`
	Notified      bool   `json:"notified"`
}

var (
	defaultLink    = regexp.MustCompile(`^https://[A-Za-z0-9.-]+(?::[0-9]+)?/(?:alerts|incidents|alarms)/([a-zA-Z0-9_.:-]+)(?:[?#].*)?$`)
	keywordID      = regexp.MustCompile(`(?i)(?:\b(?:alert|incident|alarm)|告警|障害)\s*#([A-Za-z0-9_.:-]+)(?:$|[\s\]])`)
	validAlertID   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,127}$`)
	alertIDLabel   = regexp.MustCompile(`(?i)(?:\b(?:incident|alert|alarm)[_ ]?id|告警(?:实例|事件)?\s*(?:ID|编号))[*\s]*[:：=][*\s]*([A-Za-z0-9_.:-]+)(?:$|[\s\])>&*?,;，；。#）])`)
	alertLevel     = regexp.MustCompile(`(?i)(?:^|[\s【\[(]|(?:优先级|等级|severity|level)\s*[:：=]\s*)(P[0-4])\b`)
	titleLevel     = regexp.MustCompile(`(?i)^\s*(?:\[已恢复\]\s*)?\[(warning|critical)\]`)
	alertRecovered = regexp.MustCompile(`(?i)已恢复|告警恢复|恢复通知|\b(?:resolved|recovered)\b`)
)

// Only an explicit instance identifier can join cards. A rule or title can
// describe several concurrent incidents, even in a single chat.
type alertMatcher struct{ link, title *regexp.Regexp }

func (c extConfig) alertMatcher() (alertMatcher, error) {
	link, err := compileAlertPattern("alert_url_pattern", c.AlertURLPattern)
	if err != nil {
		return alertMatcher{}, err
	}
	title, err := compileAlertPattern("alert_title_pattern", c.AlertTitlePattern)
	return alertMatcher{link: link, title: title}, err
}

func compileAlertPattern(key, pat string) (*regexp.Regexp, error) {
	if pat == "" {
		return nil, nil
	}
	if len(pat) > 1024 {
		return nil, errors.New(key + " is too long")
	}
	if key == "alert_url_pattern" {
		pat = "^(?:" + pat + ")$"
	}
	re, err := regexp.Compile(pat)
	if err != nil || re.NumSubexp() != 1 {
		return nil, errors.New(key + " requires one valid capture group")
	}
	return re, nil
}

func parseAlertCard(raw string) *alertTopic { return (alertMatcher{}).parse(raw) }

func (m alertMatcher) parse(raw string) *alertTopic {
	var card map[string]any
	d := json.NewDecoder(strings.NewReader(raw))
	d.UseNumber()
	if len(raw) > 1<<20 || !json.Valid([]byte(raw)) || d.Decode(&card) != nil {
		return nil
	}
	a := &alertTopic{Status: "firing"}
	var parts []string
	ambiguous, explicitState := false, false
	setID := func(id string) {
		if !validAlertID.MatchString(id) || a.ID != "" && a.ID != id {
			ambiguous = true
		}
		a.ID = id
	}
	match := func(pattern *regexp.Regexp, v string) {
		for _, hit := range pattern.FindAllStringSubmatch(v, -1) {
			setID(hit[1])
		}
	}
	link := m.link
	if link == nil {
		link = defaultLink
	}
	checkLink := func(v string) {
		if u, err := url.Parse(v); err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil {
			match(link, v)
		}
	}
	var headerLevel string
	var walk func(any)
	walk = func(node any) {
		switch v := node.(type) {
		case []any:
			for _, item := range v {
				walk(item)
			}
		case map[string]any:
			if href, ok := v["href"].(string); ok {
				checkLink(href)
			}
			if title, ok := v["title"]; ok && m.title != nil {
				if obj, ok := title.(map[string]any); ok {
					title = obj["content"]
				}
				if text, ok := title.(string); ok {
					match(m.title, text)
				}
			}
			for _, key := range []string{"incident_id", "alert_id", "alarm_id"} {
				switch id := v[key].(type) {
				case string:
					setID(strings.TrimSpace(id))
				case json.Number:
					setID(id.String())
				}
			}
			if level, ok := v["severity"].(string); ok {
				switch strings.ToUpper(strings.TrimSpace(level)) {
				case "P0", "P1", "P2", "P3", "P4", "CRITICAL", "WARNING":
					a.Severity = strings.ToUpper(strings.TrimSpace(level))
				}
			}
			if status, ok := v["status"].(string); ok {
				switch strings.ToLower(status) {
				case "firing", "active", "告警中":
					explicitState = true
				case "recovered", "resolved", "已恢复", "告警恢复":
					a.Status, explicitState = "recovered", true
				}
			}
			for _, key := range []string{"header", "title", "text", "content", "body", "elements", "columns", "fields", "value", "url", "card", "actions", "action", "multi_url", "zh_cn", "en_us"} {
				if child, ok := v[key]; ok {
					walk(child)
				}
			}
		case string:
			if strings.HasPrefix(v, "https://") {
				checkLink(v)
			} else {
				match(keywordID, v)
			}
			// Feishu links can embed the target URL as an escaped parameter.
			decoded, err := url.PathUnescape(v)
			if err != nil {
				decoded = v
			}
			for _, match := range alertIDLabel.FindAllStringSubmatch(decoded, -1) {
				setID(match[1])
			}
			if !strings.HasPrefix(v, "https://") && !strings.HasPrefix(v, "http://") {
				parts = append(parts, v)
				if headerLevel == "" {
					if m := titleLevel.FindStringSubmatch(v); m != nil {
						headerLevel = strings.ToUpper(m[1])
					}
				}
				if a.Severity == "" {
					if m := alertLevel.FindStringSubmatch(strings.TrimSpace(v)); m != nil {
						a.Severity = strings.ToUpper(m[1])
					}
				}
			}
		}
	}
	walk(card)
	if ambiguous || a.ID == "" {
		return nil
	}
	a.Severity = nonEmpty(a.Severity, headerLevel)
	text := strings.Join(parts, " ")
	if !explicitState && alertRecovered.MatchString(text) {
		a.Status = "recovered"
	}
	a.Summary = truncRunesRaw(strings.Join(strings.Fields(text), " "), 400)
	return a
}

func (s *oncallStore) initAlertSchema() error {
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS oncall_alerts (
	chat_id TEXT NOT NULL, incident_id TEXT NOT NULL, root_message_id TEXT NOT NULL,
	case_id TEXT NOT NULL DEFAULT '', notified_message_id TEXT NOT NULL DEFAULT '',
	severity TEXT NOT NULL, status TEXT NOT NULL, summary TEXT NOT NULL,
	event_count INTEGER NOT NULL, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, touched_at INTEGER NOT NULL,
	PRIMARY KEY(chat_id, incident_id)
);
CREATE INDEX IF NOT EXISTS alert_touch ON oncall_alerts(touched_at);
CREATE TABLE IF NOT EXISTS oncall_alert_events (
	chat_id TEXT NOT NULL, incident_id TEXT NOT NULL, message_id TEXT NOT NULL,
	severity TEXT NOT NULL, status TEXT NOT NULL, summary TEXT NOT NULL, created_at INTEGER NOT NULL,
	PRIMARY KEY(chat_id, message_id)
);
CREATE INDEX IF NOT EXISTS alert_history ON oncall_alert_events(chat_id,incident_id,created_at);
CREATE TABLE IF NOT EXISTS oncall_alert_refs (
	chat_id TEXT NOT NULL, message_id TEXT NOT NULL, incident_id TEXT NOT NULL,
	PRIMARY KEY(chat_id, message_id)
);`)
	return err
}

const alertCols = `incident_id,chat_id,root_message_id,case_id,severity,status,summary,event_count,created_at,updated_at,
 COALESCE((SELECT MIN(e.created_at) FROM oncall_alert_events e WHERE e.chat_id=oncall_alerts.chat_id AND e.incident_id=oncall_alerts.incident_id AND e.status='recovered'),0), notified_message_id!=''`

func scanAlert(row rowScanner) (*alertTopic, error) {
	var a alertTopic
	err := row.Scan(&a.ID, &a.ChatID, &a.RootMessageID, &a.CaseID, &a.Severity, &a.Status, &a.Summary, &a.Count, &a.CreatedAt, &a.UpdatedAt, &a.RecoveredAt, &a.Notified)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

var errAlertClosed = errors.New("store closed")

// A human mention already wakes Main. Reserve the same notification slot as
// a live card before the history poll can replay the quoted message.
func (s *oncallStore) RecordMentionedAlert(chatID, messageID, raw string, createdAt int64, manualMessageID string) (*alertTopic, error) {
	return s.recordAlert(chatID, messageID, raw, createdAt, manualMessageID)
}

func (s *oncallStore) recordAlert(chatID, messageID, raw string, createdAt int64, manualMessageID string) (*alertTopic, error) {
	a := s.matcher.parse(raw)
	if a == nil || messageID == "" {
		return nil, nil
	}
	if err := s.RecordChatType(chatID, "group"); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errAlertClosed
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	now := time.Now().UnixMilli()
	if createdAt <= 0 {
		createdAt = now
	}
	result, err := tx.Exec(`INSERT INTO oncall_alert_refs(chat_id,message_id,incident_id) VALUES(?,?,?)
		ON CONFLICT DO NOTHING`, chatID, messageID, a.ID)
	if err != nil {
		return nil, err
	}
	if n, err := result.RowsAffected(); err != nil {
		return nil, err
	} else if n > 0 {
		_, err = tx.Exec(`INSERT INTO oncall_alert_events(chat_id,incident_id,message_id,severity,status,summary,created_at)
			VALUES(?,?,?,?,?,?,?)`, chatID, a.ID, messageID, a.Severity, a.Status, a.Summary, createdAt)
		if err != nil {
			return nil, err
		}
		_, err = tx.Exec(`INSERT INTO oncall_alerts(chat_id,incident_id,root_message_id,severity,status,summary,event_count,created_at,updated_at,touched_at)
			VALUES(?,?,?,?,?,?,1,?,?,?)
			ON CONFLICT(chat_id,incident_id) DO UPDATE SET
				severity=CASE WHEN excluded.updated_at>=updated_at AND status!='recovered'
					THEN COALESCE(NULLIF(excluded.severity,''),severity) ELSE severity END,
				status=CASE WHEN status='recovered' THEN status ELSE excluded.status END,
				summary=CASE WHEN excluded.updated_at>=updated_at AND status!='recovered'
					THEN COALESCE(NULLIF(excluded.summary,''),summary) ELSE summary END,
				event_count=event_count+1,created_at=MIN(created_at,excluded.created_at),updated_at=MAX(updated_at,excluded.updated_at), touched_at=excluded.touched_at`,
			chatID, a.ID, messageID, a.Severity, a.Status, a.Summary, createdAt, createdAt, now)
		if err != nil {
			return nil, err
		}
	}
	topic, err := scanAlert(tx.QueryRow("SELECT "+alertCols+" FROM oncall_alerts WHERE chat_id=? AND incident_id=?", chatID, a.ID))
	if err != nil || topic == nil {
		return nil, err
	}
	if manualMessageID != "" && topic.Status == "firing" && topic.CaseID == "" && !topic.Notified {
		if _, err = tx.Exec(`UPDATE oncall_alerts SET notified_message_id=? WHERE chat_id=? AND incident_id=?`, manualMessageID, chatID, a.ID); err != nil {
			return nil, err
		}
		topic.Notified = true
	}
	return topic, tx.Commit()
}

// The store lock serializes the policy check and claim with manual mentions,
// recovery and dispatch. Only a trusted card can be the automatic trigger.
func (s *oncallStore) claimAlert(chat, id string, now int64, cfg extConfig) (*alertTopic, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errAlertClosed
	}
	a, err := scanAlert(s.db.QueryRow("SELECT "+alertCols+` FROM oncall_alerts WHERE chat_id=? AND incident_id=? AND status='firing' AND case_id='' AND notified_message_id=''`, chat, id))
	if err != nil || a == nil {
		return nil, err
	}
	var eligible bool
	switch a.Severity {
	case "P0", "P1":
		eligible = cfg.AlertPriorityAuto
	case "CRITICAL":
		eligible = cfg.AlertCriticalAuto
	case "WARNING":
		eligible = cfg.WarningDuration > 0 && now-a.CreatedAt >= int64(cfg.WarningDuration)*60000
		if !eligible && cfg.WarningCount > 0 && a.Count >= cfg.WarningCount {
			var n int
			err = s.db.QueryRow(`SELECT count(*) FROM oncall_alert_events WHERE chat_id=? AND incident_id=? AND status='firing' AND severity='WARNING' AND created_at BETWEEN ? AND ?`, chat, id, now-int64(cfg.WarningWindow)*60000, now).Scan(&n)
			if err != nil {
				return nil, err
			}
			eligible = n >= cfg.WarningCount
		}
	}
	if !eligible {
		return nil, nil
	}
	result, err := s.db.Exec(`UPDATE oncall_alerts SET notified_message_id=root_message_id WHERE chat_id=? AND incident_id=? AND notified_message_id='' AND case_id='' AND status='firing'`, chat, id)
	if err != nil {
		return nil, err
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		return nil, err
	}
	a.Notified = true
	return a, nil
}

func (s *oncallStore) pendingAlerts(chat string, since int64) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errAlertClosed
	}
	rows, err := s.db.Query(`SELECT incident_id FROM oncall_alerts WHERE chat_id=? AND updated_at>=? AND status='firing' AND case_id='' AND notified_message_id='' AND severity IN ('WARNING','CRITICAL','P0','P1') ORDER BY updated_at`, chat, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *oncallStore) ReleaseAlertNotification(chatID, messageID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errAlertClosed
	}
	_, err := s.db.Exec("UPDATE oncall_alerts SET notified_message_id='' WHERE chat_id=? AND notified_message_id=?", chatID, messageID)
	return err
}

func (s *oncallStore) AlertByID(chatID, incidentID string) (*alertTopic, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errAlertClosed
	}
	return scanAlert(s.db.QueryRow("SELECT "+alertCols+" FROM oncall_alerts WHERE chat_id=? AND incident_id=?", chatID, incidentID))
}

const byAlertMessage = ` WHERE chat_id=?1 AND incident_id=(SELECT incident_id FROM oncall_alert_refs WHERE chat_id=?1 AND message_id=?2)`

func (s *oncallStore) AlertByMessage(chatID, messageID string) (*alertTopic, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errAlertClosed
	}
	return scanAlert(s.db.QueryRow("SELECT "+alertCols+" FROM oncall_alerts"+byAlertMessage, chatID, messageID))
}

// IsAlertEventMessage reports whether messageID was recorded as an automated
// alert card in chatID (as opposed to a human mention stored only in refs).
func (s *oncallStore) IsAlertEventMessage(chatID, messageID string) (bool, error) {
	chatID = strings.TrimSpace(chatID)
	messageID = strings.TrimSpace(messageID)
	if chatID == "" || messageID == "" {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return false, errAlertClosed
	}
	var exists bool
	err := s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM oncall_alert_events WHERE chat_id=? AND message_id=?)", chatID, messageID).Scan(&exists)
	return exists, err
}

// Human mentions are references, never additional occurrences of the alert.
func (s *oncallStore) ReferenceAlert(chatID, messageID, originalMessageID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errAlertClosed
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO oncall_alert_refs(chat_id,message_id,incident_id)
		SELECT chat_id,?,incident_id FROM oncall_alert_refs WHERE chat_id=? AND message_id=?
		ON CONFLICT DO NOTHING`, messageID, chatID, originalMessageID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE oncall_alerts SET notified_message_id=?2`+byAlertMessage+`
		AND notified_message_id='' AND status='firing' AND case_id=''`, chatID, messageID); err != nil {
		return err
	}
	return tx.Commit()
}

// Link at creation so the collector cannot observe a case with a temporary
// standalone trace, even if the process stops before dispatch returns.
func (a *alertTopic) bind(tx *sql.Tx, chatID, caseID string) error {
	if chatID != a.ChatID {
		return errors.New("alert does not belong to chat")
	}
	res, err := tx.Exec(`UPDATE oncall_alerts SET case_id=?,touched_at=?
        WHERE chat_id=? AND incident_id=? AND case_id=''
        AND EXISTS(SELECT 1 FROM oncall_chats c WHERE c.chat_id=oncall_alerts.chat_id AND c.chat_type='group')`, caseID, time.Now().UnixMilli(), chatID, a.ID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errors.New("alert unavailable or already bound")
	}
	return nil
}

func (s *oncallStore) ListAlerts(chatID string, limit int) ([]alertTopic, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errAlertClosed
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := s.db.Query("SELECT "+alertCols+` FROM oncall_alerts WHERE (?1='' OR chat_id=?1)
		ORDER BY updated_at DESC,rowid DESC LIMIT ?2`, chatID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]alertTopic, 0, limit)
	for rows.Next() {
		topic, err := scanAlert(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *topic)
	}
	return out, rows.Err()
}
