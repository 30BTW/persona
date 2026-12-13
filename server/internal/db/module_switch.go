package db

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/extension"
)

// ModulesSettingKey is the settings row with the saved module choices for the next manager start.
const ModulesSettingKey = "modules"

// ModuleSwitch is the persisted JSON shape of the module choices.
type ModuleSwitch struct {
	Disabled []string `json:"disabled"`
	Enabled  []string `json:"enabled,omitempty"`
}

func BootstrapOptInBuiltin(ctx context.Context, store extension.Store, row extension.Record, checkEnable func() error) error {
	database, ok := store.(*DB)
	if !ok {
		return extension.ErrIdentity
	}
	choice := func(tx pgx.Tx) (bool, error) {
		var saved ModuleSwitch
		err := tx.QueryRow(ctx, `SELECT value FROM settings WHERE key=$1 FOR UPDATE`, ModulesSettingKey).Scan(&saved)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return slices.Contains(saved.Enabled, row.ID) && !slices.Contains(saved.Disabled, row.ID), err
	}
	build := func(tx pgx.Tx) (bool, json.RawMessage, error) {
		on, err := choice(tx)
		if err == nil && on {
			err = checkEnable()
		}
		return on, nil, err
	}
	adopt := func(tx pgx.Tx) error {
		on, err := choice(tx)
		if err != nil || on {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE plugins SET enabled=false, updated_at=GREATEST(now(),updated_at+interval '1 microsecond')
			WHERE id=$1 AND enabled AND NOT manifest ? 'runtime'`, row.ID)
		return err
	}
	retire := func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE settings SET value=jsonb_set(value,'{enabled}',(value->'enabled')-$2::text), updated_at=now()
			WHERE key=$1 AND value->'enabled' ? $2`, ModulesSettingKey, row.ID)
		return err
	}
	return database.bootstrapBuiltin(ctx, row, "migrations.opt_in_builtin."+row.ID, build, retire, adopt)
}
