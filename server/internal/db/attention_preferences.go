package db

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"
)

// SettingsWithAttentionDigest reads the profile and its optional digest override in one snapshot.
func (d *DB) SettingsWithAttentionDigest(ctx context.Context, key string, out any) (*int, error) {
	var profile []byte
	var minutes *int
	err := d.pool.QueryRow(ctx, `SELECT (SELECT value FROM settings WHERE key = $1),
		(SELECT digest_window_minutes FROM tw_attention_prefs WHERE singleton)`, key).Scan(&profile, &minutes)
	if err == nil && profile != nil {
		err = json.Unmarshal(profile, out)
	}
	return minutes, err
}

// PutAttentionDigest is the single write of a standalone digest preference.
func (d *DB) PutAttentionDigest(ctx context.Context, minutes int) error {
	return putAttentionDigest(ctx, d.pool, minutes)
}

// PutSettingsWithAttentionDigest keeps a compatibility request that edits several settings atomic.
func (d *DB) PutSettingsWithAttentionDigest(ctx context.Context, profile map[string]any, minutes int) error {
	keys, values, err := encodeSettings(profile)
	if err != nil {
		return err
	}
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := putSettings(ctx, tx, "settings", keys, values); err != nil {
			return err
		}
		return putAttentionDigest(ctx, tx, minutes)
	})
}

func putAttentionDigest(ctx context.Context, q execer, minutes int) error {
	_, err := q.Exec(ctx, `INSERT INTO tw_attention_prefs (singleton, digest_window_minutes) VALUES (true, $1)
		ON CONFLICT (singleton) DO UPDATE SET digest_window_minutes = EXCLUDED.digest_window_minutes`, minutes)
	return err
}
