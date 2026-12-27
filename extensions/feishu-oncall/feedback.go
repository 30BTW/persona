package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// Keep feedback receipts as long as the corresponding cards remain actionable.
// Ordinary ingress dedupe keys expire and cannot protect historical buttons.
func initFeedbackSchema(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS feedback_events (
		event_key TEXT PRIMARY KEY,
		case_id TEXT NOT NULL,
		run_id TEXT NOT NULL,
		action TEXT NOT NULL,
		created_at INTEGER NOT NULL
	)`)
	return err
}

type cardFeedback struct {
	caseID, runID, action string
	chatID, messageID     string
	eventKey              string
}

func (f cardFeedback) lockIndex(n int) int {
	key := sha256.Sum256([]byte(f.caseID))
	return int(key[0]) % n
}

func parseCardFeedback(raw map[string]any) (cardFeedback, bool) {
	ev, _ := raw["event"].(map[string]any)
	if ev == nil {
		ev = raw
	}
	action, _ := ev["action"].(map[string]any)
	value, _ := action["value"].(map[string]any)
	scope, _ := ev["context"].(map[string]any)
	f := cardFeedback{
		caseID: strField(value, "case_id"), runID: strField(value, "run_id"),
		action: strField(value, "action"), chatID: strField(scope, "open_chat_id"),
		messageID: strField(scope, "open_message_id"),
	}
	switch f.action {
	case "feedback_up", "feedback_down", "close_case":
	default:
		return cardFeedback{}, false
	}
	if f.chatID == "" || f.caseID == "" || f.messageID == "" {
		return cardFeedback{}, false
	}

	// Some older consumers strip the envelope. In that case use the callback
	// token, then one vote per actor/action/card. Never store tokens or user IDs.
	header, _ := raw["header"].(map[string]any)
	id := nonEmpty(strField(header, "event_id"), nonEmpty(strField(raw, "event_id"), strField(ev, "event_id")))
	key := "event:" + id
	if id == "" {
		if token := strField(ev, "token"); token != "" {
			key = "token:" + token
		} else {
			operator, _ := ev["operator"].(map[string]any)
			actor := nonEmpty(strField(operator, "open_id"), strField(operator, "user_id"))
			key = "legacy:" + f.messageID + ":" + f.action + ":" + actor
		}
	}
	f.eventKey = fmt.Sprintf("%x", sha256.Sum256([]byte(key)))
	return f, true
}

type feedbackCard struct {
	item       oncallCase
	runID      string
	body       string
	durationMs int64
}

// Check the current turn, claim the event and update counters in a single
// transaction. Never infer the run from a case ID or a button alone.
func (s *oncallStore) applyCardFeedback(ctx context.Context, f cardFeedback, groupOnly bool, now int64) (*feedbackCard, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, fmt.Errorf("store closed")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	// The most recent run must itself have completed. Filtering by status
	// before choosing the run would allow an older card during investigation.
	// For pre-delivery-ledger cards, accept only the exact persisted job
	// message. A failed or pending modern delivery may never use this fallback.
	var card feedbackCard
	err = tx.QueryRowContext(ctx, `SELECT r.id,r.duration_ms,COALESCE(d.body,r.output_text)
		FROM oncall_cases c
		JOIN oncall_runs r ON r.rowid=(SELECT max(rowid) FROM oncall_runs WHERE case_id=c.id)
		JOIN bot_messages b ON b.case_id=c.id AND b.chat_id=c.chat_id AND b.thread_id=c.thread_id
			AND b.message_id=c.last_card_message_id
		LEFT JOIN oncall_deliveries d ON d.run_id=r.id
		WHERE c.id=? AND c.chat_id=? AND b.message_id=? AND c.status!='investigating'
		AND (NOT ? OR EXISTS(SELECT 1 FROM oncall_chats WHERE chat_id=c.chat_id AND chat_type='group'))
		AND r.status='completed' AND (?='' OR r.id=?)
		AND ((d.status='sent' AND d.case_id=c.id AND d.chat_id=c.chat_id
			AND (d.thread_id='' OR d.thread_id=c.thread_id) AND d.message_id=b.message_id)
			OR (d.run_id IS NULL AND EXISTS(SELECT 1 FROM persona_jobs j WHERE j.case_id=c.id
				AND j.run_id=r.id AND j.chat_id=c.chat_id AND j.thread_id=c.thread_id
				AND j.progress_message_id=b.message_id AND j.status='completed')))`,
		f.caseID, f.chatID, f.messageID, groupOnly, f.runID, f.runID).Scan(&card.runID, &card.durationMs, &card.body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(card.body) == "" || noReplyOnlyRe.MatchString(card.body) {
		return nil, nil
	}
	receipt, err := tx.ExecContext(ctx, `INSERT INTO feedback_events(event_key,case_id,run_id,action,created_at)
		VALUES(?,?,?,?,?) ON CONFLICT(event_key) DO NOTHING`, f.eventKey, f.caseID, card.runID, f.action, now)
	if err != nil {
		return nil, err
	}
	if n, err := receipt.RowsAffected(); err != nil || n == 0 {
		return nil, err
	}
	switch f.action {
	case "feedback_up":
		_, err = tx.ExecContext(ctx, `UPDATE oncall_cases SET feedback_up=feedback_up+1,
			status=CASE WHEN status='closed' THEN status ELSE 'verified' END,updated_at=? WHERE id=?`, now, f.caseID)
	case "feedback_down":
		_, err = tx.ExecContext(ctx, `UPDATE oncall_cases SET feedback_down=feedback_down+1,
			status='needs_correction',closed_at=NULL,updated_at=? WHERE id=?`, now, f.caseID)
	case "close_case":
		_, err = tx.ExecContext(ctx, `UPDATE oncall_cases SET status='closed',
			closed_at=COALESCE(closed_at,?),updated_at=? WHERE id=?`, now, now, f.caseID)
	default:
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	card.item, err = scanCaseRow(tx.QueryRowContext(ctx, "SELECT "+selectCaseCols+" FROM oncall_cases WHERE id=?", f.caseID))
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return &card, nil
}
