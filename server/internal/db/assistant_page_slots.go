package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

var ErrPageSlotDenied = errors.New("no_grant: refresh permission denied")

type pageSlotTxKey struct{}

func pageContentWriteTime(ctx context.Context, page *AssistantPageRow, at time.Time) time.Time {
	if ctx.Value(pageSlotTxKey{}) == nil {
		return at
	}
	now := time.Now().UTC().Add(time.Microsecond - time.Nanosecond).Truncate(time.Microsecond)
	for _, floor := range []time.Time{now, page.ContentAt, page.UpdatedAt} {
		if at.Before(floor) {
			at = floor
		}
	}
	return at
}

func (d *DB) WithAssistantPageReading(ctx context.Context, write func(context.Context) (*AssistantPageRow, error)) error {
	return d.pagesTx(ctx, false, func(tx pgx.Tx) error {
		locked := context.WithValue(ctx, pageSlotTxKey{}, tx)
		row, err := write(locked)
		if err != nil || row == nil || row.RefreshAskedAt == nil {
			return err
		}
		_, changed, err := d.ClearAssistantPageRefresh(locked, row.ID, row.ContentAt)
		if err == nil && changed {
			row.ClearedRefresh = row.RefreshMark()
			row.RefreshAskedAt, row.RefreshDevice, row.RefreshID = nil, "", ""
		}
		return err
	})
}

func (d *DB) WithAssistantPageSlots(ctx context.Context, pageID, routine string, use func(context.Context, *AssistantPageRow, json.RawMessage) error) error {
	if routine == "" || pageID == "" {
		return ErrPageSlotDenied
	}
	return d.pagesTx(ctx, false, func(tx pgx.Tx) error {
		page, err := scanAssistantPage(tx.QueryRow(ctx, `SELECT `+assistantPageColumns+`
			FROM assistant_pages WHERE id=$1 FOR UPDATE`, pageID), true)
		if errors.Is(err, ErrAssistantPageNotFound) {
			return ErrPageSlotDenied
		}
		if err != nil {
			return err
		}
		if page.Status != AssistantPageActive || page.Paused || page.RoutineID != routine {
			return ErrPageSlotDenied
		}
		slots, err := lockPageRoutineGrant(ctx, tx, page)
		if err != nil {
			return err
		}
		return use(context.WithValue(ctx, pageSlotTxKey{}, tx), page, slots)
	})
}

func lockPageRoutineGrant(ctx context.Context, tx pgx.Tx, page *AssistantPageRow) (json.RawMessage, error) {
	var slots json.RawMessage
	err := tx.QueryRow(ctx, `SELECT slots FROM assistant_page_grants
		WHERE page_id=$1 AND grantee_kind=$2 AND grantee_ref=$3 AND rights=$4 FOR UPDATE`,
		page.ID, AssistantPageGrantRoutine, page.RoutineID, AssistantPageRightData).Scan(&slots)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrPageSlotDenied
	}
	return slots, err
}
