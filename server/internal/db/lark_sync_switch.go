package db

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// The sync's tables when it changes hands (docs/extensions/lark-migration.md "Switching writers"): read whole for the
// extension that takes over, and replaced whole when the built-in has the sync again. The owner's row is locked first, as
// in asLarkSyncOwner, and exclusively: a change waits for the writes under way and is the only one.

// ReadLarkSync gives to all the tables hold, as of one moment.
func (d *DB) ReadLarkSync(ctx context.Context, to larksyncwire.Saved) error {
	return pgx.BeginTxFunc(ctx, d.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		return readLarkSync(ctx, tx, to)
	})
}

func readLarkSync(ctx context.Context, tx pgx.Tx, to larksyncwire.Saved) error {
	each := func(sql string, take func(pgx.Rows) error) error {
		rows, err := tx.Query(ctx, sql)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if err := take(rows); err != nil {
				return err
			}
		}
		return rows.Err()
	}
	if err := each(`SELECT binding_key, resource, cursor, updated_at FROM lark_sync_cursors`, func(r pgx.Rows) error {
		var binding, resource, cursor string
		var at time.Time
		if err := r.Scan(&binding, &resource, &cursor, &at); err != nil {
			return err
		}
		return to.Cursor(binding, resource, cursor, at.UTC())
	}); err != nil {
		return err
	}
	if err := each(`SELECT canonical_key, kind, revision, body_hash, sources, updated_at FROM lark_sync_index`, func(r pgx.Rows) error {
		rec, err := scanLarkSyncIndex(r)
		if err != nil {
			return err
		}
		rec.Updated = rec.Updated.UTC()
		return to.Index(rec)
	}); err != nil {
		return err
	}
	if err := each(`SELECT seq, kind, canonical_key, payload, created_at FROM lark_sync_outbox ORDER BY seq`, func(r pgx.Rows) error {
		row, err := scanLarkSyncOutbox(r)
		if err != nil {
			return err
		}
		row.CreatedAt = row.CreatedAt.UTC()
		return to.Row(row)
	}); err != nil {
		return err
	}
	var last int64
	if err := tx.QueryRow(ctx, `SELECT CASE WHEN is_called THEN last_value ELSE 0 END FROM lark_sync_outbox_seq_seq`).Scan(&last); err != nil {
		return err
	}
	return to.Seq(last)
}

// changeLarkSyncOwner makes to the owner after held, once write has done what has to come with it. extension is the public
// id of the extension when that is the owner, and "" clears the last one's.
func (d *DB) changeLarkSyncOwner(ctx context.Context, held larksyncwire.Tenure, to larksyncwire.Owner, extension larksyncwire.SuccessorExtensionID, write func(pgx.Tx) error) (larksyncwire.Tenure, error) {
	next := larksyncwire.Tenure{Owner: to, Generation: held.Generation + 1, Extension: extension}
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		first := larksyncwire.FirstTenure()
		if _, err := tx.Exec(ctx, `INSERT INTO capability_owners (capability, owner, generation) VALUES ($1, $2, $3)
			ON CONFLICT (capability) DO NOTHING`, larkSyncCapability, string(first.Owner), first.Generation); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE capability_owners SET owner = $2, generation = $3, extension_id = $5, updated_at = now()
			WHERE capability = $1 AND owner <> $2 AND generation = $4`,
			larkSyncCapability, string(next.Owner), next.Generation, held.Generation, string(next.Extension))
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return larksyncwire.ErrNotOwner
		}
		return write(tx)
	})
	if err != nil {
		return larksyncwire.Tenure{}, err
	}
	return next, nil
}

// HandOverLarkSync gives the sync to the extension to. check is given the tables as they are once nothing can write them any
// more, so a run that was committed after they were copied is noticed, and refuses with its error.
func (d *DB) HandOverLarkSync(ctx context.Context, held larksyncwire.Tenure, to larksyncwire.SuccessorExtensionID, check larksyncwire.Saved) (larksyncwire.Tenure, error) {
	if to == "" {
		return larksyncwire.Tenure{}, larksyncwire.ErrNoSuccessor
	}
	return d.changeLarkSyncOwner(ctx, held, larksyncwire.OwnerExtension, to, func(tx pgx.Tx) error { return readLarkSync(ctx, tx, check) })
}

// TakeBackLarkSync replaces the tables with what fill gives and makes the built-in the owner, at once or not at all.
// check is given the new tables before that and refuses with its error. The sequence only ever moves forward, also when
// the rest is undone.
func (d *DB) TakeBackLarkSync(ctx context.Context, held larksyncwire.Tenure, fill func(larksyncwire.Saved) error, check larksyncwire.Saved) (larksyncwire.Tenure, error) {
	return d.changeLarkSyncOwner(ctx, held, larksyncwire.OwnerBuiltin, "", func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM lark_sync_cursors; DELETE FROM lark_sync_index; DELETE FROM lark_sync_outbox`); err != nil {
			return err
		}
		if err := fill(&larkSyncTables{ctx: ctx, tx: tx, rows: map[string][][]any{}}); err != nil {
			return err
		}
		return readLarkSync(ctx, tx, check)
	})
}

// larkSyncTables fills the empty tables within a transaction.
type larkSyncTables struct {
	ctx  context.Context
	tx   pgx.Tx
	rows map[string][][]any
	size int
}

var larkSyncColumns = map[string][]string{
	"lark_sync_cursors": {"binding_key", "resource", "cursor", "updated_at"},
	"lark_sync_index":   {"canonical_key", "kind", "revision", "body_hash", "sources", "updated_at"},
	"lark_sync_outbox":  {"seq", "kind", "canonical_key", "payload", "created_at"},
}

func (t *larkSyncTables) add(table string, size int, row ...any) error {
	t.rows[table] = append(t.rows[table], row)
	if t.size += size + 200; t.size > 32<<20 {
		return t.flush()
	}
	return nil
}

func (t *larkSyncTables) flush() error {
	for table, rows := range t.rows {
		if _, err := t.tx.CopyFrom(t.ctx, pgx.Identifier{table}, larkSyncColumns[table], pgx.CopyFromRows(rows)); err != nil {
			return err
		}
	}
	clear(t.rows)
	t.size = 0
	return nil
}

func (t *larkSyncTables) Cursor(binding, resource, value string, at time.Time) error {
	return t.add("lark_sync_cursors", len(value), binding, resource, value, at)
}

func (t *larkSyncTables) Index(r larksyncwire.IndexRecord) error {
	if r.Sources == nil {
		r.Sources = []larksyncwire.SourceRef{}
	}
	sources, err := json.Marshal(r.Sources)
	if err != nil {
		return err
	}
	return t.add("lark_sync_index", len(sources), r.Key, r.Kind, r.Revision, r.BodyHash, json.RawMessage(sources), r.Updated)
}

func (t *larkSyncTables) Row(r larksyncwire.OutboxRow) error {
	return t.add("lark_sync_outbox", len(r.Payload), r.Seq, string(r.Kind), r.CanonicalKey, r.Payload, r.CreatedAt)
}

func (t *larkSyncTables) Seq(last int64) error {
	if err := t.flush(); err != nil {
		return err
	}
	// A sequence that never gave one out stands at 1 as well, not called.
	_, err := t.tx.Exec(t.ctx, `SELECT setval('lark_sync_outbox_seq_seq', $1) FROM lark_sync_outbox_seq_seq
		WHERE last_value < $1 OR last_value = $1 AND NOT is_called`, last)
	return err
}
