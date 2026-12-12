package db

import (
	"context"

	"github.com/nwverse/persona/sdk/go/wire"
)

func (database *DB) AcceptNotifyOccurrence(ctx context.Context, manager, installation string, key wire.NotifyOccurrenceKey) (bool, error) {
	tag, err := database.pool.Exec(ctx, `INSERT INTO notify_occurrences (manager, installation, occurrence_key)
		VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, manager, installation, key)
	return tag.RowsAffected() == 1, err
}
