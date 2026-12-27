package backup

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func readPurgeLedger(ctx context.Context, conn *pgx.Conn) (assistantwire.PurgeLedger, error) {
	var out assistantwire.PurgeLedger
	var raw []byte
	err := conn.QueryRow(ctx, `SELECT value FROM settings WHERE key=$1`, assistantwire.PurgeLedgerSetting).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	err = json.Unmarshal(raw, &out)
	return out, err
}

// MergeMemoryPurge runs only while both databases are quiescent. The live
// database stays untouched until the normal verified database swap.
func (b *postgresBackend) MergeMemoryPurge(ctx context.Context, target Target, staging string) error {
	var live assistantwire.PurgeLedger
	exists, err := b.Exists(ctx, target, target.Database)
	if err != nil {
		return err
	}
	if exists {
		conn, err := b.connect(ctx, target, target.Database)
		if err != nil {
			return err
		}
		defer closeConn(ctx, conn)
		live, err = readPurgeLedger(ctx, conn)
		if err != nil {
			return targetError(target, "read current memory tombstones", err)
		}
	}
	stage, err := b.connect(ctx, target, staging)
	if err != nil {
		return err
	}
	defer closeConn(ctx, stage)
	saved, err := readPurgeLedger(ctx, stage)
	if err != nil {
		return targetError(target, "read backup memory tombstones", err)
	}
	merged, err := assistantwire.MergePurgeRestore(saved, live)
	if err != nil {
		return err
	}
	if merged.Epoch == 0 && len(merged.Installations) == 0 {
		return nil
	}
	raw, err := json.Marshal(merged)
	if err != nil {
		return err
	}
	_, err = stage.Exec(ctx, `INSERT INTO settings(key,value) VALUES($1,$2)
		ON CONFLICT(key) DO UPDATE SET value=EXCLUDED.value, updated_at=now()`, assistantwire.PurgeLedgerSetting, raw)
	if err != nil {
		return targetError(target, "merge memory tombstones", err)
	}
	// Re-read the staged row before the operator is permitted to swap it.
	readback, err := readPurgeLedger(ctx, stage)
	if err != nil {
		return targetError(target, "verify staged memory tombstones", err)
	}
	if !reflect.DeepEqual(merged, readback) {
		return assistantwire.ErrPurgeReadback
	}
	return nil
}
