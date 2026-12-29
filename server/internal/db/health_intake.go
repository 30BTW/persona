package db

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// HealthIntakeRow is an immutable measurement, with a new sequence number when undone (assistantwire.HealthIntakeRow:
// the retained history source reads preserved intake rows through internal/healthhost/history).
type HealthIntakeRow = assistantwire.HealthIntakeRow

const healthIntakeColumns = `id::text, kind, amount::double precision, at, note, seq, created_at, deleted_at`

func scanHealthIntake(row pgx.Row) (v HealthIntakeRow, err error) {
	err = row.Scan(&v.ID, &v.Kind, &v.Amount, &v.At, &v.Note, &v.Seq, &v.CreatedAt, &v.DeletedAt)
	return
}

func healthIntakeChanges(ctx context.Context, q rowQuerier, after int64, limit int) ([]HealthIntakeRow, error) {
	return healthIntakeRows(ctx, q, `SELECT `+healthIntakeColumns+` FROM health_intake WHERE seq > $1 ORDER BY seq LIMIT $2`, after, limit)
}

func healthIntakeRows(ctx context.Context, q rowQuerier, query string, args ...any) ([]HealthIntakeRow, error) {
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []HealthIntakeRow{}
	for rows.Next() {
		v, err := scanHealthIntake(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
