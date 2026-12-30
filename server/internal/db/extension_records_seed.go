package db

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"sort"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// HealthMigrationBatchMaxOps bounds one internal seed batch by source-derived operations.
	HealthMigrationBatchMaxOps = 256
	// HealthMigrationBatchMaxSourceRows is the recommended frozen-source page size.
	HealthMigrationBatchMaxSourceRows = 256
	// HealthMigrationBatchMaxWireBytes bounds the JSON/base64 encoding of one internal batch.
	HealthMigrationBatchMaxWireBytes = 4 << 20
)

// HealthMigrationSeedOp is one normalized converter operation. SourceSeq is nonzero only for entries, strength_sets
// and archive_samples; the host then inserts that exact seq including gaps. Other collections receive ordinary
// monotonically allocated seqs from their collection head.
type HealthMigrationSeedOp struct {
	Collection string
	Key        string
	SortKey    []byte
	Value      []byte
	SourceSeq  int64
}

// HealthMigrationSeedBatch is one deterministic, globally sorted slice of the converter output. Index starts at zero
// and advances by exactly one. SourceRows is the number of frozen source facts represented by the batch; the first
// implementation uses the number of emitted records and never exceeds 256.
type HealthMigrationSeedBatch struct {
	MigrationID string
	Epoch       int64
	Index       int
	Domain      string
	SourceRows  int
	Ops         []HealthMigrationSeedOp
}

// HealthMigrationSeedResult describes a committed or already-committed batch.
type HealthMigrationSeedResult struct {
	BatchID      string
	Digest       [32]byte
	Committed    bool
	Replayed     bool
	LastIndex    int
	RecordCount  int64
	TargetDigest [32]byte
}

func healthOrderedSeqCollection(collection string) bool {
	switch collection {
	case "entries", "strength_sets", "archive_samples":
		return true
	default:
		return false
	}
}

func validateHealthSeedOp(op HealthMigrationSeedOp, approved map[string]bool, watermarks map[string]int64) error {
	recordOp := proto.RecordOperation{
		Op: proto.RecordOpPut, Collection: proto.RecordCollection(op.Collection),
		Key: proto.RecordLogicalKey(op.Key), Expected: 0, SortKey: op.SortKey, Data: op.Value,
	}
	if err := proto.ValidateOperation(recordOp); err != nil {
		return err
	}
	if !approved[op.Collection] {
		return fmt.Errorf("%w: collection %s is not approved for this migration", ErrHealthMigrationConflict, op.Collection)
	}
	if healthOrderedSeqCollection(op.Collection) {
		if op.SourceSeq <= 0 || op.SourceSeq > watermarks[op.Collection] {
			return fmt.Errorf("%w: %s source seq %d outside frozen watermark", ErrHealthMigrationConflict, op.Collection, op.SourceSeq)
		}
	} else if op.SourceSeq != 0 {
		return fmt.Errorf("%w: %s does not preserve source seq", ErrHealthMigrationConflict, op.Collection)
	}
	return nil
}

func healthSeedWireBytes(ops []HealthMigrationSeedOp) int64 {
	var total int64
	for _, op := range ops {
		total += int64(len(op.Collection) + len(op.Key))
		total += int64(base64.StdEncoding.EncodedLen(len(op.SortKey)))
		total += int64(base64.StdEncoding.EncodedLen(len(op.Value)))
	}
	return total
}

// HealthMigrationEncodedBatchBytes exposes the conservative JSON/base64 size used by batch planning.
func HealthMigrationEncodedBatchBytes(ops []HealthMigrationSeedOp) int64 {
	return healthSeedWireBytes(ops)
}

// HealthMigrationRecordBytes is what one imported record takes of its space's budget (checkRecordCommittedBudget).
func HealthMigrationRecordBytes(op HealthMigrationSeedOp) int64 {
	return recordStoredBytes(op.Key, op.SortKey, op.Value)
}

func writeHealthHashedBytes(h hash.Hash, field []byte) {
	var length [8]byte
	binary.BigEndian.PutUint64(length[:], uint64(len(field)))
	_, _ = h.Write(length[:])
	_, _ = h.Write(field)
}

func hashHealthRecord(h hash.Hash, collection, key string, seq int64, sortKey, value []byte) {
	writeHealthHashedBytes(h, []byte("record-v1"))
	writeHealthHashedBytes(h, []byte(collection))
	writeHealthHashedBytes(h, []byte(key))
	var seqBytes [8]byte
	binary.BigEndian.PutUint64(seqBytes[:], uint64(seq))
	_, _ = h.Write(seqBytes[:])
	writeHealthHashedBytes(h, sortKey)
	writeHealthHashedBytes(h, value)
}

func healthRecordDigest(collection, key string, seq int64, sortKey, value []byte) [32]byte {
	h := sha256.New()
	hashHealthRecord(h, collection, key, seq, sortKey, value)
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

// advanceHealthTargetDigest chains one per-record digest into the previous checkpoint. Unlike feeding record bytes
// directly into a rolling hash, the previous [32]byte digest is enough to continue in a new database transaction and
// the final value can be independently recomputed from the sorted committed rows.
func advanceHealthTargetDigest(previous [32]byte, record [32]byte) [32]byte {
	h := sha256.New()
	_, _ = h.Write(previous[:])
	_, _ = h.Write(record[:])
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

func healthBatchDigest(index int, domain string, ops []HealthMigrationSeedOp) [32]byte {
	h := sha256.New()
	writeHealthHashedBytes(h, []byte("health-migration-batch-v1"))
	var indexBytes [8]byte
	binary.BigEndian.PutUint64(indexBytes[:], uint64(index))
	_, _ = h.Write(indexBytes[:])
	writeHealthHashedBytes(h, []byte(domain))
	for _, op := range ops {
		hashHealthRecord(h, op.Collection, op.Key, op.SourceSeq, op.SortKey, op.Value)
	}
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

func healthBatchID(digest [32]byte) string {
	return "hm4_" + hex.EncodeToString(digest[:24])
}

// SeedHealthMigrationBatch atomically writes records, head accounting, the immutable batch proof and the migration
// checkpoint. A repeated index with the same normalized ops returns the committed result; a different payload at that
// index is a conflict. beforeCheckpoint is used by crash-injection tests inside the same transaction.
func (d *DB) SeedHealthMigrationBatch(ctx context.Context, batch HealthMigrationSeedBatch) (HealthMigrationSeedResult, error) {
	return d.seedHealthMigrationBatch(ctx, batch, nil)
}

func (d *DB) seedHealthMigrationBatch(ctx context.Context, batch HealthMigrationSeedBatch,
	beforeCheckpoint func(pgx.Tx) error) (result HealthMigrationSeedResult, err error) {
	if err := validateMigrationID(batch.MigrationID); err != nil {
		return result, err
	}
	if batch.Index < 0 || batch.Index > 1_000_000 || batch.Domain == "" ||
		batch.SourceRows < 1 || batch.SourceRows > HealthMigrationBatchMaxSourceRows ||
		len(batch.Ops) < 1 || len(batch.Ops) > HealthMigrationBatchMaxOps {
		return result, fmt.Errorf("%w: invalid batch bounds", ErrHealthMigrationConflict)
	}
	if batch.Domain != "intake" && batch.Domain != "strength" && batch.Domain != "archive" && batch.Domain != "devices" {
		return result, fmt.Errorf("%w: invalid migration domain", ErrHealthMigrationConflict)
	}
	if healthSeedWireBytes(batch.Ops) > HealthMigrationBatchMaxWireBytes {
		return result, fmt.Errorf("%w: encoded batch exceeds 4 MiB", ErrHealthMigrationConflict)
	}
	digest := healthBatchDigest(batch.Index, batch.Domain, batch.Ops)
	batchID := healthBatchID(digest)
	result.BatchID, result.Digest = batchID, digest

	err = pgx.BeginTxFunc(ctx, d.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		run, heads, err := lockHealthMigrationRunTx(ctx, d, tx, batch.MigrationID, batch.Epoch, true, false, false)
		if err != nil {
			return err
		}
		if !run.hasSnapshot || !run.hasConversion {
			return fmt.Errorf("%w: source snapshot and conversion must be bound before import", ErrHealthMigrationConflict)
		}
		switch run.Phase {
		case HealthMigrationClaimed, HealthMigrationAborted, HealthMigrationMismatch:
			return fmt.Errorf("%w: migration phase %s does not accept batches", ErrHealthMigrationConflict, run.Phase)
		}
		var existingID string
		var existingDigest []byte
		var existingOps int
		err = tx.QueryRow(ctx, `SELECT batch_id, digest, op_count FROM health_migration_batches
			WHERE migration_id=$1 AND batch_index=$2`, batch.MigrationID, batch.Index).
			Scan(&existingID, &existingDigest, &existingOps)
		if err == nil {
			if existingID != batchID || len(existingDigest) != sha256.Size ||
				string(existingDigest) != string(digest[:]) || existingOps != len(batch.Ops) {
				return fmt.Errorf("%w: batch index %d already has different content", ErrHealthMigrationConflict, batch.Index)
			}
			if batch.Index > run.LastBatchIndex {
				return fmt.Errorf("%w: committed batch is ahead of checkpoint", ErrHealthMigrationConflict)
			}
			result.Committed = true
			result.Replayed = true
			result.LastIndex = run.LastBatchIndex
			result.RecordCount = run.RecordCount
			result.TargetDigest = run.TargetDigest
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if batch.Index != run.LastBatchIndex+1 {
			return fmt.Errorf("%w: expected batch %d, got %d", ErrHealthMigrationConflict, run.LastBatchIndex+1, batch.Index)
		}

		approved := make(map[string]bool, len(run.ApprovedCollections))
		for _, collection := range run.ApprovedCollections {
			approved[collection] = true
		}
		seen := make(map[recordKeyRef]bool, len(batch.Ops))
		lastRef := recordKeyRef{}
		for i, op := range batch.Ops {
			if err := validateHealthSeedOp(op, approved, run.SourceWatermarks); err != nil {
				return err
			}
			ref := recordKeyRef{collection: op.Collection, key: op.Key}
			if seen[ref] {
				return fmt.Errorf("%w: duplicate target %s/%s", ErrHealthMigrationConflict, op.Collection, op.Key)
			}
			seen[ref] = true
			if i > 0 && (lastRef.collection > ref.collection ||
				lastRef.collection == ref.collection && lastRef.key >= ref.key) {
				return fmt.Errorf("%w: batch ops are not in canonical order", ErrHealthMigrationConflict)
			}
			lastRef = ref
		}
		// Batches are globally sorted by (collection,key). No existing record may lie at or after this batch's first
		// position; this makes the cumulative target digest identical to an independent sorted readback.
		// Reading the last record of the space takes one step of the primary key, however much is already imported.
		first := batch.Ops[0]
		var disordered bool
		err = tx.QueryRow(ctx, `SELECT (collection, record_key) >= ($2, $3) FROM extension_records WHERE space_id=$1
			ORDER BY collection DESC, record_key DESC LIMIT 1`, run.Target.SpaceID, first.Collection, first.Key).Scan(&disordered)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if disordered {
			return fmt.Errorf("%w: batch violates global record order", ErrHealthMigrationConflict)
		}

		recordOps := make([]extension.RecordOperation, len(batch.Ops))
		for i, op := range batch.Ops {
			recordOps[i] = extension.RecordOperation{
				Op: extension.RecordOpPut, Collection: extension.RecordCollection(op.Collection),
				Key: extension.RecordLogicalKey(op.Key), Expected: 0, SortKey: op.SortKey, Data: op.Value,
			}
		}
		existing, err := loadCurrentRecords(ctx, tx, run.Target.SpaceID, recordOps)
		if err != nil {
			return err
		}
		writes := make(map[string][]recordWrite)
		assignedSeq := make([]int64, len(batch.Ops))
		targetDigest := run.TargetDigest
		if !run.hasTargetDigest {
			targetDigest = [32]byte{}
		}
		for i, op := range batch.Ops {
			ref := recordKeyRef{collection: op.Collection, key: op.Key}
			if _, ok := existing[ref]; ok {
				return fmt.Errorf("%w: target key already exists", ErrHealthMigrationConflict)
			}
			head, ok := heads[op.Collection]
			if !ok {
				head = HealthMigrationHead{Collection: op.Collection}
			}
			seq := op.SourceSeq
			if healthOrderedSeqCollection(op.Collection) {
				if head.HighSeq == 0 {
					head.HighSeq = run.SourceWatermarks[op.Collection]
				}
				if seq > head.HighSeq {
					return fmt.Errorf("%w: source seq exceeds frozen high water", ErrHealthMigrationConflict)
				}
			} else {
				head.HighSeq++
				seq = head.HighSeq
			}
			head.RowCount++
			head.UsedBytes += recordStoredBytes(op.Key, op.SortKey, op.Value)
			heads[op.Collection] = head
			writes[op.Collection] = append(writes[op.Collection], recordWrite{
				key: op.Key, expected: 0, seq: seq, sortKey: op.SortKey, data: op.Value,
			})
			assignedSeq[i] = seq
			recordDigest := healthRecordDigest(op.Collection, op.Key, seq, op.SortKey, op.Value)
			targetDigest = advanceHealthTargetDigest(targetDigest, recordDigest)
		}
		collections := make([]string, 0, len(writes))
		for collection := range writes {
			collections = append(collections, collection)
		}
		sort.Strings(collections)
		for _, collection := range collections {
			head := heads[collection]
			if _, err := tx.Exec(ctx, `INSERT INTO extension_record_heads(space_id,collection,high_seq,row_count,used_bytes)
				VALUES($1,$2,$3,$4,$5)
				ON CONFLICT(space_id,collection) DO UPDATE SET high_seq=EXCLUDED.high_seq,
					row_count=EXCLUDED.row_count, used_bytes=EXCLUDED.used_bytes`,
				run.Target.SpaceID, collection, head.HighSeq, head.RowCount, head.UsedBytes); err != nil {
				return err
			}
			if err := applyRecordWrites(ctx, tx, run.Target.SpaceID, collection, writes[collection]); err != nil {
				return err
			}
		}
		if err := checkRecordCommittedBudget(ctx, tx, run.Target.SpaceID); err != nil {
			return err
		}
		if beforeCheckpoint != nil {
			if err := beforeCheckpoint(tx); err != nil {
				return err
			}
		}
		wireBytes := healthSeedWireBytes(batch.Ops)
		if _, err := tx.Exec(ctx, `INSERT INTO health_migration_batches(
			migration_id,batch_index,batch_id,domain,source_rows,op_count,byte_count,digest)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, batch.MigrationID, batch.Index, batchID, batch.Domain,
			batch.SourceRows, len(batch.Ops), wireBytes, digest[:]); err != nil {
			return recordCommitError(err)
		}
		if _, err := tx.Exec(ctx, `UPDATE health_migration_runs SET last_batch_index=$2, last_batch_id=$3,
			record_count=record_count+$4, target_digest=$5, phase='IMPORTING', failure_stage='', error_class='',
			updated_at=now() WHERE migration_id=$1`, batch.MigrationID, batch.Index, batchID,
			len(batch.Ops), targetDigest[:]); err != nil {
			return err
		}
		watermark := int64(0)
		for _, value := range run.SourceWatermarks {
			if value > watermark {
				watermark = value
			}
		}
		checkpoint, _ := json.Marshal(HealthAuthorityMigration{
			MigrationID: batch.MigrationID, FormatVersion: 1, SourceWatermark: watermark,
			BatchCursor:    fmt.Sprintf("%d:%s", batch.Index, batchID),
			ChecksumDigest: hex.EncodeToString(targetDigest[:]),
		})
		if _, err := tx.Exec(ctx, `UPDATE health_authority SET migration_checkpoint=$2
			WHERE singleton=1 AND state='FROZEN' AND epoch=$1`, batch.Epoch, checkpoint); err != nil {
			return err
		}
		result.Committed = true
		result.LastIndex = batch.Index
		result.RecordCount = run.RecordCount + int64(len(batch.Ops))
		result.TargetDigest = targetDigest
		return nil
	})
	return result, err
}
