package db

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// AppendInteractionAttempt uses the same writer lease as the manager's interaction table.
func (d *DB) AppendInteractionAttempt(ctx context.Context, key string, a assistantwire.CardAttempt) error {
	return d.fencedWrite(ctx, "interaction_attempts", func(ctx context.Context, q writerFenceQuerier) error {
		_, err := q.Exec(ctx, `INSERT INTO interaction_attempts
			(occurrence, attempted_at, channel, status, error_code, selected_count, kept)
			VALUES ($1,$2,$3,$4,$5,$6,$7)`, key, a.At, a.Channel, a.Status, a.ErrorCode, a.Devices, a.Kept)
		return err
	})
}

// Keep a peer's unfamiliar kind or status out of the public projection and
// allow a newer occurrence to replace it during a rolling upgrade.
const cardMetadataColumns = `id, payload->>'created_at' AS occurrence_time, created_at,
	CASE WHEN kind IN ('question','plan','permission','screen','elicitation') THEN kind ELSE 'unknown' END AS kind,
	CASE WHEN status IN ('pending','resolved','dismissed','cancelled','expired','failed') THEN status ELSE 'unknown' END AS status,
	resolved_at, COALESCE(NULLIF(payload->>'todo_id',''),todo_id,'') AS todo_id`

// InteractionMetadata projects only named scalar columns. Never load full payloads or answers here.
func (d *DB) InteractionMetadata(ctx context.Context, id string, limit int) (assistantwire.CardMetadataPage, error) {
	var page assistantwire.CardMetadataPage
	rows, err := d.pool.Query(ctx, `WITH candidates AS (
		SELECT `+cardMetadataColumns+`
		FROM interactions WHERE $1 = '' OR id = $1
		UNION ALL
		SELECT id, occurrence_time, created_at, kind, status, resolved_at, todo_id
		FROM interaction_prior_metadata WHERE $1 = '' OR id = $1
	), recent AS (
		SELECT * FROM candidates
		ORDER BY created_at DESC, id DESC, `+interactionOccurrenceTimeSQL("occurrence_time")+` DESC LIMIT $2
	)
	SELECT r.id,r.occurrence_time,r.kind,r.status,r.resolved_at,r.todo_id,COALESCE(t.direction_id,'')
	FROM recent r LEFT JOIN `+todosTable+` t ON t.id = r.todo_id
	ORDER BY r.created_at DESC,r.id DESC,`+interactionOccurrenceTimeSQL("r.occurrence_time")+` DESC`, pgx.QueryExecModeExec, id, limit)
	if err != nil {
		return page, err
	}
	page.Interactions, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (assistantwire.CardMetadata, error) {
		c := assistantwire.CardMetadata{Attempts: []assistantwire.CardAttempt{}}
		var created string
		if err := row.Scan(&c.ID, &created, &c.Kind, &c.Status, &c.ResolvedAt, &c.TodoID, &c.DirectionID); err != nil {
			return c, err
		}
		at, err := time.Parse(time.RFC3339Nano, created)
		c.CreatedAt = at.UTC()
		return c, err
	})
	if err != nil {
		return page, err
	}
	if len(page.Interactions) == 0 {
		return page, nil
	}
	keys, byKey := cardOccurrenceIndex(page.Interactions)
	rows, err = d.pool.Query(ctx, `SELECT occurrence, attempted_at, channel, status, error_code, selected_count, kept
		FROM interaction_attempts WHERE occurrence = ANY($1) ORDER BY seq`, keys)
	if err != nil {
		return page, err
	}
	return page, collectCardAttempts(rows, byKey)
}

// AddCardDeliveries joins the hub's device outcomes only within the authenticated manager.
func (d *DB) AddCardDeliveries(ctx context.Context, manager string, cards []assistantwire.CardMetadata) error {
	if manager == "" {
		return pgx.ErrNoRows
	}
	if len(cards) == 0 {
		return nil
	}
	keys, byKey := cardOccurrenceIndex(cards)
	rows, err := d.pool.Query(ctx, `SELECT occurrence, attempted_at, channel, status, error_code, 0, 0
		FROM card_delivery_attempts WHERE occurrence = ANY($1) AND manager = $2 ORDER BY seq`, keys, manager)
	if err != nil {
		return err
	}
	return collectCardAttempts(rows, byKey)
}

func cardOccurrenceIndex(cards []assistantwire.CardMetadata) ([]string, map[string]*assistantwire.CardMetadata) {
	byKey := make(map[string]*assistantwire.CardMetadata, len(cards))
	keys := make([]string, len(cards))
	for i := range cards {
		keys[i] = cards[i].Occurrence()
		byKey[keys[i]] = &cards[i]
	}
	return keys, byKey
}

func collectCardAttempts(rows pgx.Rows, byKey map[string]*assistantwire.CardMetadata) error {
	defer rows.Close()
	for rows.Next() {
		var key string
		var a assistantwire.CardAttempt
		if err := rows.Scan(&key, &a.At, &a.Channel, &a.Status, &a.ErrorCode, &a.Devices, &a.Kept); err != nil {
			return err
		}
		c := byKey[key]
		c.Attempts = append(c.Attempts, a)
	}
	for _, card := range byKey {
		slices.SortStableFunc(card.Attempts, func(a, b assistantwire.CardAttempt) int { return a.At.Compare(b.At) })
	}
	return rows.Err()
}

func (d *DB) AppendCardDelivery(ctx context.Context, manager, key string, a assistantwire.CardAttempt) error {
	_, err := d.pool.Exec(ctx, `INSERT INTO card_delivery_attempts
		(manager,occurrence,attempted_at,channel,status,error_code) VALUES ($1,$2,$3,$4,$5,$6)`,
		manager, key, a.At, a.Channel, a.Status, a.ErrorCode)
	return err
}
