package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/db/settingmap"
)

// The capability_owners row is the one writer of a capability's state (migration
// manager/20261227074323_capability_owners.sql): lark.sync and lark.bot share the same
// transaction rules. A capability without a row belongs to the built-in. Its first writer
// inserts the row, so there is one row to lock. The owner's row is locked before any
// capability table, and a write begun under an old generation is refused in its own
// transaction.

// CapabilityTenure reads the saved owner and generation of capability. A missing row is the
// built-in's first tenure.
func (d *DB) CapabilityTenure(ctx context.Context, capability string) (capabilitywire.Tenure, error) {
	var held capabilitywire.Tenure
	err := d.pool.QueryRow(ctx, `SELECT owner, generation, CASE WHEN owner = $2 THEN extension_id ELSE '' END
		FROM capability_owners WHERE capability = $1`,
		capability, string(capabilitywire.OwnerExtension)).
		Scan(&held.Owner, &held.Generation, &held.Extension)
	if errors.Is(err, pgx.ErrNoRows) {
		return capabilitywire.FirstTenure(), nil
	}
	return held, err
}

// SettingWithTenure is Setting(key) and CapabilityTenure(capability) in one statement: both are read, or neither is.
func (d *DB) SettingWithTenure(ctx context.Context, key, capability string, out any) (capabilitywire.Tenure, error) {
	first := capabilitywire.FirstTenure()
	var held capabilitywire.Tenure
	var raw []byte
	err := d.pool.QueryRow(ctx, `SELECT (SELECT `+settingmap.Value(d.settingsTable(), key)+` FROM `+d.settingsTable()+` WHERE key = $1),
		COALESCE(o.owner, $3), COALESCE(o.generation, $4), CASE WHEN o.owner = $5 THEN o.extension_id ELSE '' END
		FROM (SELECT) one LEFT JOIN capability_owners o ON o.capability = $2`,
		key, capability, string(first.Owner), first.Generation, string(capabilitywire.OwnerExtension)).
		Scan(&raw, &held.Owner, &held.Generation, &held.Extension)
	if err != nil {
		return capabilitywire.Tenure{}, err
	}
	if d.sets != HubSet {
		if e, ok := d.probationOverlay.lookup(key); ok { // as Setting: what this process wrote on probation comes first
			raw = e.raw
			if e.deleted {
				raw = nil
			}
		}
	}
	if raw == nil {
		return held, nil
	}
	return held, json.Unmarshal(raw, out)
}

// AsCapabilityOwner runs write in a transaction in which held is the current owner of
// capability; it refuses with capabilitywire.ErrNotOwner otherwise. The owner row stays locked
// until the transaction ends, so an owner change waits for writes under way, and writes that
// begin after the change are refused. The row is locked before any other table.
func (d *DB) AsCapabilityOwner(ctx context.Context, capability string, held capabilitywire.Tenure, write func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := holdCapabilityTx(ctx, tx, &capabilitywire.Hold{Capability: capability, Tenure: held}); err != nil {
			return err
		}
		return write(tx)
	})
}

// holdCapabilityTx locks the owner's row until tx ends, and refuses unless hold is its tenure now. A nil hold asks nothing.
func holdCapabilityTx(ctx context.Context, tx pgx.Tx, hold *capabilitywire.Hold) error {
	if hold == nil {
		return nil
	}
	if _, err := tx.Exec(ctx, `INSERT INTO capability_owners (capability, owner, generation) VALUES ($1, $2, $3)
		ON CONFLICT (capability) DO NOTHING`, hold.Capability,
		string(capabilitywire.OwnerBuiltin), capabilitywire.FirstTenure().Generation); err != nil {
		return err
	}
	var now capabilitywire.Tenure
	if err := tx.QueryRow(ctx, `SELECT owner, generation, CASE WHEN owner = $2 THEN extension_id ELSE '' END
		FROM capability_owners WHERE capability = $1 FOR SHARE`,
		hold.Capability, string(capabilitywire.OwnerExtension)).
		Scan(&now.Owner, &now.Generation, &now.Extension); err != nil {
		return err
	}
	if now != hold.Tenure {
		return capabilitywire.ErrNotOwner
	}
	return nil
}

// PutSettingsAsOwner is PutSettings from hold's owner: anyone else is refused in the same transaction. Without values it only
// asks whether hold is the owner now. The row is free again when it returns.
func (d *DB) PutSettingsAsOwner(ctx context.Context, hold capabilitywire.Hold, values map[string]any) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return d.AsCapabilityOwner(ctx, hold.Capability, hold.Tenure, func(tx pgx.Tx) error {
		if len(values) == 0 {
			return nil
		}
		if kept, err := d.putOnProbation(values); kept || err != nil {
			return err
		}
		return d.PutSettingsTx(ctx, tx, values)
	})
}

// ChangeCapabilityOwner makes to the owner of capability after held, once write has done what
// has to come with it, in one transaction. extension is the public id of the extension that
// becomes the owner, and "" clears the saved id for the built-in. The update compares the held
// generation and refuses with capabilitywire.ErrNotOwner when it no longer matches; the generation
// grows by one at every change of owner.
func (d *DB) ChangeCapabilityOwner(ctx context.Context, capability string, held capabilitywire.Tenure, to capabilitywire.Owner, extension capabilitywire.SuccessorID, write func(pgx.Tx) error) (capabilitywire.Tenure, error) {
	next := capabilitywire.Tenure{Owner: to, Generation: held.Generation + 1, Extension: extension}
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO capability_owners (capability, owner, generation) VALUES ($1, $2, $3)
			ON CONFLICT (capability) DO NOTHING`, capability,
			string(capabilitywire.OwnerBuiltin), capabilitywire.FirstTenure().Generation); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE capability_owners SET owner = $2, generation = $3, extension_id = $5, updated_at = now()
			WHERE capability = $1 AND owner <> $2 AND generation = $4`,
			capability, string(next.Owner), next.Generation, held.Generation, string(next.Extension))
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return capabilitywire.ErrNotOwner
		}
		return write(tx)
	})
	if err != nil {
		return capabilitywire.Tenure{}, err
	}
	return next, nil
}

// ExtensionCapabilityOwners returns every capability currently owned by an extension, with the
// saved extension id. It does not depend on any build-time successor declaration: an older build
// or a removed declaration must not let a plugin that owns data be uninstalled.
func (d *DB) ExtensionCapabilityOwners(ctx context.Context) ([]capabilitywire.Tenure, error) {
	rows, err := d.pool.Query(ctx, `SELECT owner, generation, extension_id FROM capability_owners WHERE owner = $1 ORDER BY capability`, string(capabilitywire.OwnerExtension))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []capabilitywire.Tenure
	for rows.Next() {
		var t capabilitywire.Tenure
		if err := rows.Scan(&t.Owner, &t.Generation, &t.Extension); err != nil {
			return nil, err
		}
		t.Owner = capabilitywire.OwnerExtension
		out = append(out, t)
	}
	return out, rows.Err()
}
