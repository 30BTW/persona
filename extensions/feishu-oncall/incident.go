package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

// Only operator configuration can link chats. The binding joins the archive,
// never the two chats' case references, replies, or worker sessions.
type incidentBinding struct {
	alertChatID string
	incidentID  string
}

func (c extConfig) incidentBinding(chatID string) *incidentBinding {
	if c.IncidentGroupsJSON == "" || !strings.HasPrefix(chatID, "oc_") {
		return nil
	}
	var groups map[string]*string
	if json.Unmarshal([]byte(c.IncidentGroupsJSON), &groups) != nil || groups[chatID] == nil {
		return nil
	}
	source := strings.TrimSpace(*groups[chatID])
	if source == "" {
		return &incidentBinding{}
	}
	alertChat, id, ok := strings.Cut(source, "/")
	if !ok || !strings.HasPrefix(alertChat, "oc_") || alertChat == chatID || !validAlertID.MatchString(id) {
		return nil
	}
	return &incidentBinding{alertChat, id}
}

func (b *feishuBot) incidentGroup(chatID string) bool {
	return b.cfg.incidentBinding(chatID) != nil
}

// Only forward enumerated fields and the count. Raw card text, people,
// chat identifiers and source case information must not cross chats.
func (b *feishuBot) incidentSummary(chatID string) string {
	link := b.cfg.incidentBinding(chatID)
	if link == nil || link.alertChatID == "" || b.isChatBlocked(chatID) || b.isChatBlocked(link.alertChatID) {
		return ""
	}
	a, err := b.store.incidentAlert(*link)
	if err != nil || a == nil {
		return ""
	}
	status := "告警中"
	switch a.Status {
	case "recovered":
		status = "已恢复"
	case "firing":
	default:
		return ""
	}
	level := a.Severity
	switch level {
	case "P0", "P1", "P2", "P3", "P4":
	default:
		level = "未知等级"
	}
	return fmt.Sprintf("来源告警：%s，%s，累计 %d 次通知。", level, status, a.Count)
}

func (s *oncallStore) incidentAlert(link incidentBinding) (*alertTopic, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, fmt.Errorf("store closed")
	}
	return scanAlert(s.db.QueryRow("SELECT "+alertCols+` FROM oncall_alerts
        WHERE chat_id=?1 AND incident_id=?2 AND EXISTS
        (SELECT 1 FROM oncall_chats WHERE chat_id=?1 AND chat_type='group')`,
		link.alertChatID, link.incidentID))
}

// A case and its group association become visible to the collector together.
func (link incidentBinding) bind(tx *sql.Tx, chatID, caseID string) error {
	result, err := tx.Exec(`INSERT INTO oncall_incidents (chat_id,case_id,alert_chat_id,incident_id)
		SELECT ?1,?2,?3,?4 WHERE EXISTS
		(SELECT 1 FROM oncall_chats WHERE chat_id=?1 AND chat_type='group')
		AND (?3='' OR EXISTS (
			SELECT 1 FROM oncall_alerts a JOIN oncall_chats c ON c.chat_id=a.chat_id
			WHERE a.chat_id=?3 AND a.incident_id=?4 AND c.chat_type='group'))`,
		chatID, caseID, link.alertChatID, link.incidentID)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return fmt.Errorf("incident group or alert not verified")
	}
	return nil
}

func (b *feishuBot) createDispatchCase(in createCaseInput) (*oncallCase, error) {
	if in.ThreadID == "" {
		in.incident = b.cfg.incidentBinding(in.ChatID)
	}
	return b.store.CreateCase(in)
}

func (b *feishuBot) incidentCase(chatID string) (*oncallCase, error) {
	link := b.cfg.incidentBinding(chatID)
	if link == nil {
		return nil, nil
	}
	if b.isChatBlocked(chatID) || (link.alertChatID != "" && b.isChatBlocked(link.alertChatID)) {
		return nil, fmt.Errorf("blocked_chat_id")
	}
	if link.alertChatID != "" {
		a, err := b.store.incidentAlert(*link)
		if err != nil {
			return nil, err
		}
		if a == nil {
			return nil, fmt.Errorf("incident source alert not verified")
		}
	}
	s := b.store
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, fmt.Errorf("store closed")
	}
	var id string
	var saved incidentBinding
	err := s.db.QueryRow(`SELECT case_id,alert_chat_id,incident_id FROM oncall_incidents WHERE chat_id=?`, chatID).
		Scan(&id, &saved.alertChatID, &saved.incidentID)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if saved != *link {
		return nil, fmt.Errorf("incident group already bound to another alert")
	}
	c, err := s.getCaseLocked(id)
	if err != nil {
		return nil, err
	}
	if c == nil || c.ChatID != chatID || c.ThreadID != "" {
		return nil, fmt.Errorf("invalid incident case binding")
	}
	return c, nil
}

func (b *feishuBot) dispatchIncident(chatID, threadID string, explicit *oncallCase) (*oncallCase, error) {
	if !b.incidentGroup(chatID) {
		return explicit, nil
	}
	if threadID != "" {
		if explicit != nil && explicit.ThreadID != threadID {
			return nil, fmt.Errorf("case does not belong to this thread")
		}
		return explicit, nil
	}
	current, err := b.incidentCase(chatID)
	if err != nil {
		return nil, err
	}
	if explicit != nil && (current == nil || explicit.ID != current.ID) {
		return nil, fmt.Errorf("case does not belong to this incident")
	}
	return current, nil
}

// Unlike ordinary event IDs, a successfully delivered join must not expire
// with the seven-day dedupe window.
func (s *oncallStore) claimIncidentJoin(chatID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return false
	}
	res, err := s.db.Exec(`INSERT OR IGNORE INTO kv_meta(key,value)
		SELECT 'incident_join:' || ?1,'1' WHERE NOT EXISTS
		(SELECT 1 FROM oncall_incidents WHERE chat_id=?1)`, chatID)
	if err != nil {
		return false
	}
	n, err := res.RowsAffected()
	return err == nil && n == 1
}

func (s *oncallStore) releaseIncidentJoin(chatID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		_, _ = s.db.Exec("DELETE FROM kv_meta WHERE key=?", "incident_join:"+chatID)
	}
}
