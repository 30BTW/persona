package db

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// The Lark user sync's tables (migrations/manager/20261125053132_lark_sync.sql; internal/modules/lark/larksync): each
// binding's cursors, the dedup index across bindings and the outbox the knowledge base's larksync connector reads.
// A run is committed in one transaction (CommitLarkSyncRun), so content, cursors and index move together or not at all.

// LarkSyncOutbox is one row of the outbox: a chat batch (Kind "chat") or a document (Kind "doc"), its payload the
// JSON the connector hands the knowledge base as it is.
type LarkSyncOutbox = larksyncwire.OutboxRow

// Outbox kinds.
const (
	LarkSyncChat = larksyncwire.OutboxChat
	LarkSyncDoc  = larksyncwire.OutboxDoc
)

// larkSyncCapability is the sync's row in capability_owners (migrations/manager/*_capability_owners.sql).
const larkSyncCapability = "lark.sync"

// LarkSyncTenure is who has the sync now.
func (d *DB) LarkSyncTenure(ctx context.Context) (larksyncwire.Tenure, error) {
	var t larksyncwire.Tenure
	err := d.pool.QueryRow(ctx, `SELECT owner, generation, CASE WHEN owner = $2 THEN extension_id ELSE '' END
		FROM capability_owners WHERE capability = $1`, larkSyncCapability, string(larksyncwire.OwnerExtension)).
		Scan(&t.Owner, &t.Generation, &t.Extension)
	if errors.Is(err, pgx.ErrNoRows) {
		return larksyncwire.FirstTenure(), nil
	}
	return t, err
}

// asLarkSyncOwner runs write in a transaction in which the built-in has the sync under held, or refuses with
// larksyncwire.ErrNotOwner. The owner's row stays locked until the transaction ends, so a change of owner waits for the
// writes that began before it, and those that begin after it are refused. The row is locked before any other.
func (d *DB) asLarkSyncOwner(ctx context.Context, held larksyncwire.Tenure, write func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		// A row that is not there cannot be locked: a change of owner could then add it while this write goes on.
		first := larksyncwire.FirstTenure()
		if _, err := tx.Exec(ctx, `INSERT INTO capability_owners (capability, owner, generation) VALUES ($1, $2, $3)
			ON CONFLICT (capability) DO NOTHING`, larkSyncCapability, string(first.Owner), first.Generation); err != nil {
			return err
		}
		var now larksyncwire.Tenure
		if err := tx.QueryRow(ctx, `SELECT owner, generation FROM capability_owners WHERE capability = $1 FOR SHARE`,
			larkSyncCapability).Scan(&now.Owner, &now.Generation); err != nil {
			return err
		}
		if now != held || now.Owner != larksyncwire.OwnerBuiltin {
			return larksyncwire.ErrNotOwner
		}
		return write(tx)
	})
}

// LarkSyncCursors are a binding's cursors by resource.
func (d *DB) LarkSyncCursors(ctx context.Context, binding string) (map[string]string, error) {
	rows, err := d.pool.Query(ctx, `SELECT resource, cursor FROM lark_sync_cursors WHERE binding_key = $1`, binding)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var res, cur string
		if err := rows.Scan(&res, &cur); err != nil {
			return nil, err
		}
		out[res] = cur
	}
	return out, rows.Err()
}

// DeleteLarkSyncCursors drops a binding's cursors (the binding was removed: what it read stays in the knowledge base).
func (d *DB) DeleteLarkSyncCursors(ctx context.Context, held larksyncwire.Tenure, binding string) error {
	return d.asLarkSyncOwner(ctx, held, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM lark_sync_cursors WHERE binding_key = $1`, binding)
		return err
	})
}

// LarkSyncIndex looks up the index's records of keys; a key without one is absent from the map.
func (d *DB) LarkSyncIndex(ctx context.Context, keys []string) (map[string]larksyncwire.IndexRecord, error) {
	out := map[string]larksyncwire.IndexRecord{}
	if len(keys) == 0 {
		return out, nil
	}
	rows, err := d.pool.Query(ctx, `SELECT canonical_key, kind, revision, body_hash, sources, updated_at
		FROM lark_sync_index WHERE canonical_key = ANY($1)`, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		r, err := scanLarkSyncIndex(rows)
		if err != nil {
			return nil, err
		}
		out[r.Key] = r
	}
	return out, rows.Err()
}

func scanLarkSyncIndex(r pgx.Row) (larksyncwire.IndexRecord, error) {
	var rec larksyncwire.IndexRecord
	var sources []byte
	if err := r.Scan(&rec.Key, &rec.Kind, &rec.Revision, &rec.BodyHash, &sources, &rec.Updated); err != nil {
		return rec, err
	}
	if len(sources) > 0 {
		if err := json.Unmarshal(sources, &rec.Sources); err != nil {
			return rec, err
		}
	}
	return rec, nil
}

// CommitLarkSyncRun commits one binding's run at once: its cursors (upserted; resources not named keep theirs), the
// index records it staged (merged) and its outbox rows. held is the tenure the
// run began under. A failure leaves everything as it was.
func (d *DB) CommitLarkSyncRun(ctx context.Context, held larksyncwire.Tenure, binding string, cursors map[string]string, recs []larksyncwire.IndexRecord, outbox []LarkSyncOutbox) error {
	return d.asLarkSyncOwner(ctx, held, func(tx pgx.Tx) error {
		resources := make([]string, 0, len(cursors))
		for res := range cursors {
			resources = append(resources, res)
		}
		sort.Strings(resources) // one lock order whoever commits
		for _, res := range resources {
			if _, err := tx.Exec(ctx, `INSERT INTO lark_sync_cursors (binding_key, resource, cursor, updated_at) VALUES ($1, $2, $3, now())
				ON CONFLICT (binding_key, resource) DO UPDATE SET cursor = EXCLUDED.cursor, updated_at = now()`,
				binding, res, cursors[res]); err != nil {
				return err
			}
		}
		if err := mergeLarkSyncIndex(ctx, tx, recs); err != nil {
			return err
		}
		for _, row := range outbox {
			if row.Kind != LarkSyncChat && row.Kind != LarkSyncDoc {
				return errors.New("lark sync outbox: unknown kind " + string(row.Kind))
			}
			// Lark content can carry U+0000 (a message's text, a document's body), which jsonb refuses (SQLSTATE 22P05).
			// One such row would fail the whole run: its cursors would stay where they were, and every retry would read
			// the same content and fail again. The payload's strings are stored without it.
			payload, err := sanitizeSettingJSONB("lark_sync_outbox "+row.CanonicalKey, []byte(row.Payload))
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO lark_sync_outbox (kind, canonical_key, payload) VALUES ($1, $2, $3)`,
				string(row.Kind), row.CanonicalKey, payload); err != nil {
				return err
			}
		}
		return nil
	})
}

// mergeLarkSyncIndex writes recs over the index rows of their keys, locked for the transaction: the sources are
// merged (larksyncwire.MergeSources) and the revision and body hash only ever move forward (larksyncwire.Decide), so
// two bindings committing the same content in either order end with the newest revision and both sources. A key without
// a row has nothing to lock, so its row is inserted first: of two transactions adding one key, the second waits there for
// the first to end and then merges into what it wrote. New keys, then stored ones, each in key order, so commits that
// overlap never wait for each other in a circle.
func mergeLarkSyncIndex(ctx context.Context, tx pgx.Tx, recs []larksyncwire.IndexRecord) error {
	if len(recs) == 0 {
		return nil
	}
	byKey := map[string]larksyncwire.IndexRecord{}
	for _, r := range recs {
		if r.Key == "" {
			continue
		}
		if have, ok := byKey[r.Key]; ok {
			r = mergeLarkSyncRecord(have, true, r)
		}
		byKey[r.Key] = r
	}
	keys := make([]string, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	added, err := tx.Query(ctx, `INSERT INTO lark_sync_index (canonical_key) SELECT k FROM unnest($1::text[]) AS k ORDER BY k
		ON CONFLICT (canonical_key) DO NOTHING RETURNING canonical_key`, keys)
	if err != nil {
		return err
	}
	fresh, err := pgx.CollectRows(added, pgx.RowTo[string])
	if err != nil {
		return err
	}
	isNew := make(map[string]bool, len(fresh))
	for _, k := range fresh {
		isNew[k] = true
	}
	rows, err := tx.Query(ctx, `SELECT canonical_key, kind, revision, body_hash, sources, updated_at
		FROM lark_sync_index WHERE canonical_key = ANY($1) ORDER BY canonical_key FOR UPDATE`, keys)
	if err != nil {
		return err
	}
	old := map[string]larksyncwire.IndexRecord{}
	for rows.Next() {
		r, err := scanLarkSyncIndex(rows)
		if err != nil {
			rows.Close()
			return err
		}
		old[r.Key] = r
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, k := range keys {
		r := mergeLarkSyncRecord(old[k], !isNew[k], byKey[k])
		sources, err := marshalSettingJSONB("lark_sync_index "+k, r.Sources) // jsonb too: no U+0000 (CommitLarkSyncRun)
		if err != nil {
			return err
		}
		if r.Sources == nil {
			sources = []byte(`[]`)
		}
		if _, err := tx.Exec(ctx, `UPDATE lark_sync_index SET kind = $2, revision = $3, body_hash = $4, sources = $5,
			updated_at = now() WHERE canonical_key = $1`,
			r.Key, r.Kind, r.Revision, r.BodyHash, sources); err != nil {
			return err
		}
	}
	return nil
}

// mergeLarkSyncRecord is the record to keep when add arrives for a key whose stored record is have (ok false: none).
func mergeLarkSyncRecord(have larksyncwire.IndexRecord, ok bool, add larksyncwire.IndexRecord) larksyncwire.IndexRecord {
	if !ok {
		return add
	}
	out := have
	switch larksyncwire.Decide(have, true, add.Revision, add.BodyHash) {
	case larksyncwire.DecideNewer:
		out.Revision, out.BodyHash = add.Revision, add.BodyHash
	case larksyncwire.DecideSame:
		if out.BodyHash == "" {
			out.BodyHash = add.BodyHash
		}
	}
	if out.Kind == "" {
		out.Kind = add.Kind
	}
	out.Sources = larksyncwire.MergeSources(have.Sources, add.Sources)
	return out
}

// LarkSyncOutboxAfter are the outbox rows of kind after the sequence after, oldest first, at most limit.
func (d *DB) LarkSyncOutboxAfter(ctx context.Context, kind larksyncwire.OutboxKind, after int64, limit int) ([]LarkSyncOutbox, error) {
	if limit < 1 {
		limit = 100
	}
	rows, err := d.pool.Query(ctx, `SELECT seq, kind, canonical_key, payload, created_at FROM lark_sync_outbox
		WHERE kind = $1 AND seq > $2 ORDER BY seq LIMIT $3`, string(kind), after, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanLarkSyncOutbox)
}

// LarkSyncDocsSince are the newest 'doc' row of each canonical key written since since.
func (d *DB) LarkSyncDocsSince(ctx context.Context, since time.Time) ([]LarkSyncOutbox, error) {
	rows, err := d.pool.Query(ctx, `SELECT DISTINCT ON (canonical_key) seq, kind, canonical_key, payload, created_at
		FROM lark_sync_outbox WHERE kind = 'doc' AND created_at >= $1 ORDER BY canonical_key, seq DESC`, since)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, scanLarkSyncOutbox)
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out, nil
}

func scanLarkSyncOutbox(r pgx.CollectableRow) (LarkSyncOutbox, error) {
	var o LarkSyncOutbox
	var payload []byte
	err := r.Scan(&o.Seq, &o.Kind, &o.CanonicalKey, &payload, &o.CreatedAt)
	o.Payload = payload
	return o, err
}

// PruneLarkSyncOutbox deletes the outbox rows written before before and says how many there were.
func (d *DB) PruneLarkSyncOutbox(ctx context.Context, held larksyncwire.Tenure, before time.Time) (n int64, err error) {
	err = d.asLarkSyncOwner(ctx, held, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM lark_sync_outbox WHERE created_at < $1`, before)
		n = tag.RowsAffected()
		return err
	})
	return n, err
}
