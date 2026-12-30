package db

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
)

type reconnectReader interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// ExtensionReconnect is a projection for the manager. The generic owner
// inventory also lists settings, legacy data and purge-only generations.
func (d *DB) ExtensionReconnect(ctx context.Context, row extension.Record, initial json.RawMessage) (*extwire.StorageOffer, error) {
	ctx = WithRole(ctx, PoolExtension)
	offer, err := d.reconnectOffer(ctx, d.pool, row, initial)
	if err != nil || offer == nil || row.InstalledAt.IsZero() {
		return offer, err
	}
	_, pristine, err := d.restoreTarget(ctx, d.pool, row.StorageKey(), initial, offer.Items[0].Source)
	offer.Occupied = !pristine
	return offer, err
}

func (d *DB) reconnectOffer(ctx context.Context, q reconnectReader, row extension.Record, initial json.RawMessage) (*extwire.StorageOffer, error) {
	rows, err := q.Query(ctx, `SELECT s.id, s.retained_installed_at, s.retired_at, s.retained_version,
		s.state_bytes + COALESCE(h.bytes,0), COALESCE(h.records,0),
		EXISTS (SELECT FROM extension_retained_secrets WHERE space_id=s.id)
		FROM extension_storage_spaces s
		LEFT JOIN LATERAL (SELECT sum(used_bytes) AS bytes, sum(row_count) AS records
			FROM extension_record_heads WHERE space_id=s.id) h ON true
		WHERE s.retained AND s.plugin IS NULL AND s.extension_key=$1 AND s.retained_provider=$2
			AND s.retained_installed_at IS NOT NULL AND s.retired_at IS NOT NULL
			AND NOT EXISTS (SELECT FROM health_authority WHERE singleton=1 AND state <> 'LEGACY'
				AND (target_space_id=s.id OR target_storage_key=$3))
			AND NOT EXISTS (SELECT FROM extension_retained_secrets WHERE space_id=s.id AND plugin<>$3)
			AND (s.state <> $4::jsonb OR h.records > 0 OR EXISTS (SELECT FROM extension_retained_secrets WHERE space_id=s.id))
		ORDER BY s.retired_at DESC,s.id`, row.ID, row.DataProvider(), row.StorageKey(), []byte(initial))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var offer extwire.StorageOffer
	for rows.Next() {
		var item extwire.KeptSpace
		var version string
		if err := rows.Scan(&item.Source, &item.Generation, &item.RetiredAt, &version, &item.Bytes, &item.Records, &item.ManagedKeys); err != nil {
			return nil, err
		}
		if row.AcceptsData(row.DataProvider(), version) {
			item.Generation, item.RetiredAt = item.Generation.UTC(), item.RetiredAt.UTC()
			offer.Items = append(offer.Items, item)
		}
	}
	if err := rows.Err(); err != nil || len(offer.Items) == 0 {
		return nil, err
	}
	return &offer, nil
}

// All installation rows have been written in slot order. No guest can see
// them yet. Recheck the choices while serialized with retention and purge.
func (d *DB) reconnectPlan(ctx context.Context, tx pgx.Tx, ordered []extension.Record) error {
	for _, row := range ordered {
		decision := row.Reconnect
		if decision == nil {
			continue
		}
		if err := storageBudget(ctx, tx); err != nil {
			return err
		}
		offer, err := d.reconnectOffer(ctx, tx, row, decision.Initial())
		if err != nil {
			return err
		}
		source, request, err := decision.Select(row, offer)
		if err != nil {
			return err
		}
		if source == "" {
			continue
		}
		scope := extension.StorageScope{Plugin: row.StorageKey(), PublicID: row.ID, InstalledAt: row.InstalledAt, UpdatedAt: row.UpdatedAt, Owner: true,
			Granted: row.Granted.Storage, Secrets: row.Granted.Secrets}
		in := extwire.StorageRestoreRequest{Source: source, RequestID: request}
		if err := d.restoreSpaceTx(ctx, tx, scope, source, string(request), in.Fingerprint(), decision.Initial(), decision.Restore); err != nil {
			return err
		}
	}
	return nil
}
