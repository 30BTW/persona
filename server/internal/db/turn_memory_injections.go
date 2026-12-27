package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const turnMemoryInjectionsPerConvCap = 300

// UpsertTurnMemoryInjection records the sanitized reference memories injected for one turn.
// When ClientMsgID is present, repeated context reads for the same send overwrite the previous row.
func (d *DB) UpsertTurnMemoryInjection(ctx context.Context, rec proto.TurnMemoryRecord) error {
	if rec.ConversationID == "" || len(rec.Items) == 0 {
		return errors.New("turn memory injection: conversation_id and items are required")
	}
	payload, err := json.Marshal(rec.Items)
	if err != nil {
		return err
	}
	at := rec.DeliveredAt
	if at.IsZero() {
		at = time.Now().UTC()
	}
	if rec.ClientMsgID != "" {
		_, err = d.pool.Exec(ctx, `INSERT INTO assistant_turn_memory_injections
			(conversation_id, machine_id, session_id, client_msg_id, query_hash, delivered_at, items_json)
			VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb)
			ON CONFLICT (conversation_id, client_msg_id) WHERE client_msg_id <> ''
			DO UPDATE SET machine_id = excluded.machine_id,
			              session_id = excluded.session_id,
			              query_hash = excluded.query_hash,
			              delivered_at = excluded.delivered_at,
			              items_json = excluded.items_json`,
			rec.ConversationID, rec.MachineID, rec.SessionID, rec.ClientMsgID, rec.QueryHash, at, payload)
	} else {
		_, err = d.pool.Exec(ctx, `INSERT INTO assistant_turn_memory_injections
			(conversation_id, machine_id, session_id, client_msg_id, query_hash, delivered_at, items_json)
			VALUES ($1, $2, $3, '', $4, $5, $6::jsonb)`,
			rec.ConversationID, rec.MachineID, rec.SessionID, rec.QueryHash, at, payload)
	}
	if err != nil {
		return err
	}
	// Keep per-conversation rows bounded without failing the write on prune errors.
	_, _ = d.pool.Exec(ctx, `DELETE FROM assistant_turn_memory_injections
		WHERE conversation_id = $1
		  AND id NOT IN (
		      SELECT id FROM assistant_turn_memory_injections
		      WHERE conversation_id = $1
		      ORDER BY delivered_at DESC, id DESC
		      LIMIT $2
		  )`, rec.ConversationID, turnMemoryInjectionsPerConvCap)
	return nil
}

// ListTurnMemoryInjections returns recorded turn memory injections for conversationID, oldest first within the latest limit rows.
func (d *DB) ListTurnMemoryInjections(ctx context.Context, conversationID string, limit int) ([]proto.TurnMemoryRecord, error) {
	if conversationID == "" {
		return nil, nil
	}
	if limit <= 0 || limit > turnMemoryInjectionsPerConvCap {
		limit = 200
	}
	rows, err := d.pool.Query(ctx, `SELECT conversation_id, machine_id, session_id, client_msg_id, query_hash, delivered_at, items_json
		FROM (
			SELECT id, conversation_id, machine_id, session_id, client_msg_id, query_hash, delivered_at, items_json
			FROM assistant_turn_memory_injections
			WHERE conversation_id = $1
			ORDER BY delivered_at DESC, id DESC
			LIMIT $2
		) recent
		ORDER BY delivered_at ASC, id ASC`, conversationID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []proto.TurnMemoryRecord
	for rows.Next() {
		var r proto.TurnMemoryRecord
		var raw []byte
		if err := rows.Scan(&r.ConversationID, &r.MachineID, &r.SessionID, &r.ClientMsgID, &r.QueryHash, &r.DeliveredAt, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &r.Items); err != nil || len(r.Items) == 0 {
			continue
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
