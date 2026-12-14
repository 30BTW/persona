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

// BuiltinPriorManagerKey records whether manager settings predate the first
// built-in migration. The live switch also contains old-producer fences.
const BuiltinPriorManagerKey = "migrations.builtin_prior_manager"

const defaultOnMarker = "migrations.default_on_builtin."

// Freeze shared evidence before any built-in can retire a module or the host
// can seed its sandbox. The first committed claim wins across retries and
// concurrent loads. Only the outer INSERT counts towards RowsAffected.
// A build predating this snapshot may have committed some retirements already.
// Its default-on receipts identify disabled IDs that cannot prove prior use.
const claimBuiltinSQL = `WITH switches AS (
	SELECT value->'enabled' AS enabled,
		CASE WHEN jsonb_typeof(value->'disabled')='array' THEN value->'disabled' END AS disabled
	FROM settings WHERE key='modules'
), origin AS (
	INSERT INTO settings(key,value)
	SELECT $2, to_jsonb(
		EXISTS (SELECT FROM settings WHERE key='extension_sandbox' AND value->'seeded'='true')
		OR EXISTS (SELECT FROM switches WHERE enabled->0 IS NOT NULL)
		OR EXISTS (
			SELECT FROM switches, jsonb_array_elements_text(disabled) AS choice(id)
			WHERE NOT EXISTS (SELECT FROM settings WHERE key=$3 || choice.id)
		)
	)
	WHERE NOT EXISTS (SELECT FROM settings WHERE key=$2)
	ON CONFLICT DO NOTHING
)
INSERT INTO settings(key,value) VALUES($1,'true') ON CONFLICT DO NOTHING`

// ModuleSwitch is the persisted JSON shape of the module choices.
type ModuleSwitch struct {
	Disabled []string `json:"disabled"`
	Enabled  []string `json:"enabled,omitempty"`
}

func BootstrapOptInBuiltin(ctx context.Context, store extension.Store, row extension.Record, checkEnable func() error) error {
	return bootstrapModule(ctx, store, row, checkEnable, false)
}

func BootstrapDefaultOnBuiltin(ctx context.Context, store extension.Store, row extension.Record, checkEnable func() error) error {
	return bootstrapModule(ctx, store, row, checkEnable, true)
}

func bootstrapModule(ctx context.Context, store extension.Store, row extension.Record, checkEnable func() error, defaultOn bool) error {
	database, ok := store.(*DB)
	if !ok {
		return extension.ErrIdentity
	}
	choice := func(tx pgx.Tx) (bool, error) {
		var saved ModuleSwitch
		err := tx.QueryRow(ctx, `SELECT value FROM settings WHERE key=$1 FOR UPDATE`, ModulesSettingKey).Scan(&saved)
		if errors.Is(err, pgx.ErrNoRows) {
			return defaultOn, nil
		}
		return (defaultOn || slices.Contains(saved.Enabled, row.ID)) && !slices.Contains(saved.Disabled, row.ID), err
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
		if defaultOn {
			_, err := tx.Exec(ctx, `INSERT INTO settings(key,value) VALUES ($1,jsonb_build_object('disabled',jsonb_build_array($2::text)))
				ON CONFLICT (key) DO UPDATE SET value=(coalesce(nullif(settings.value,'null'),'{}') - 'enabled' - 'disabled') ||
				jsonb_build_object('disabled',(coalesce(nullif(settings.value->'disabled','null'),'[]')-$2) || jsonb_build_array($2::text),
				'enabled',coalesce(nullif(settings.value->'enabled','null'),'[]')-$2),updated_at=now()
				WHERE NOT coalesce(settings.value->'disabled' ? $2,false) OR coalesce(settings.value->'enabled' ? $2,false)`, ModulesSettingKey, row.ID)
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE settings SET value=jsonb_set(value,'{enabled}',(value->'enabled')-$2::text), updated_at=now()
			WHERE key=$1 AND value->'enabled' ? $2`, ModulesSettingKey, row.ID)
		return err
	}
	marker := "migrations.opt_in_builtin."
	if defaultOn {
		marker = defaultOnMarker
	}
	return database.bootstrapBuiltin(ctx, row, marker+row.ID, build, retire, adopt)
}
