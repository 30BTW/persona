package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// CheckpointForkRow persistence: the manager's durable candidate records for checkpoint worktree forks
// (docs/assistant/collaboration-roles.md "Checkpoint worktree forks"). Record is the manager's document; the key
// columns mirror its lookups so sibling cleanup and idempotent retries survive Manager restarts.

var ErrCheckpointForkNotFound = errors.New("checkpoint fork not found")
var ErrCheckpointForkConflict = errors.New("checkpoint fork changed")

type rowScanner interface {
	Scan(dest ...any) error
}

func scanCheckpointFork(row rowScanner) (*assistantwire.CheckpointFork, error) {
	var raw []byte
	var revision int64
	var state string
	var updatedAt time.Time
	if err := row.Scan(&raw, &revision, &state, &updatedAt); err != nil {
		return nil, err
	}
	var rec assistantwire.CheckpointFork
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, err
	}
	rec.State = assistantwire.CheckpointForkState(state)
	rec.Revision = revision
	rec.UpdatedAt = updatedAt
	return &rec, nil
}

// CheckpointFork reads one fork record by id.
func (d *DB) CheckpointFork(ctx context.Context, id string) (*assistantwire.CheckpointFork, error) {
	rec, err := scanCheckpointFork(d.pool.QueryRow(ctx,
		`SELECT record, revision, state, updated_at FROM checkpoint_forks WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrCheckpointForkNotFound
	}
	return rec, err
}

// CheckpointForkByIdempotencyKey reads the candidate created under an idempotency key on one machine.
func (d *DB) CheckpointForkByIdempotencyKey(ctx context.Context, machineID, key string) (*assistantwire.CheckpointFork, error) {
	if key == "" {
		return nil, ErrCheckpointForkNotFound
	}
	rec, err := scanCheckpointFork(d.pool.QueryRow(ctx,
		`SELECT record, revision, state, updated_at FROM checkpoint_forks
		 WHERE machine_id = $1 AND idempotency_key = $2 AND idempotency_key <> ''`, machineID, key))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrCheckpointForkNotFound
	}
	return rec, err
}

// CheckpointForkByCandidate reads the fork record whose candidate session is candidateSessionID on machineID.
func (d *DB) CheckpointForkByCandidate(ctx context.Context, machineID, candidateSessionID string) (*assistantwire.CheckpointFork, error) {
	rec, err := scanCheckpointFork(d.pool.QueryRow(ctx,
		`SELECT record, revision, state, updated_at FROM checkpoint_forks
		 WHERE machine_id = $1 AND candidate_session_id = $2`, machineID, candidateSessionID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrCheckpointForkNotFound
	}
	return rec, err
}

// CheckpointForksBySource lists the candidates forked from one source session and checkpoint turn.
func (d *DB) CheckpointForksBySource(ctx context.Context, machineID, sourceSessionID string, turn int64) ([]assistantwire.CheckpointFork, error) {
	rows, err := d.pool.Query(ctx,
		`SELECT record, revision, state, updated_at FROM checkpoint_forks
		 WHERE machine_id = $1 AND source_session_id = $2 AND source_turn = $3
		 ORDER BY updated_at ASC, id ASC`, machineID, sourceSessionID, turn)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []assistantwire.CheckpointFork
	for rows.Next() {
		rec, err := scanCheckpointFork(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *rec)
	}
	return out, rows.Err()
}

// PutCheckpointFork inserts or replaces a fork record. expectedRevision 0 inserts a new row; a positive revision
// updates only when the stored row is still at that revision. Conflicts return ErrCheckpointForkConflict so callers
// can re-read and decide again.
func (d *DB) PutCheckpointFork(ctx context.Context, rec assistantwire.CheckpointFork, expectedRevision int64) (*assistantwire.CheckpointFork, error) {
	raw, err := json.Marshal(rec)
	if err != nil {
		return nil, err
	}
	if expectedRevision == 0 {
		var revision int64
		var updatedAt time.Time
		err := d.pool.QueryRow(ctx,
			`INSERT INTO checkpoint_forks (id, machine_id, source_session_id, source_turn, candidate_session_id, state, parent_todo_id, idempotency_key, record, revision, updated_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 1, $10)
			 ON CONFLICT DO NOTHING
			 RETURNING revision, updated_at`,
			string(rec.ID), string(rec.MachineID), string(rec.SourceSessionID), rec.SourceTurn, string(rec.CandidateSessionID),
			string(rec.State), string(rec.ParentTodoID), rec.IdempotencyKey, raw, rec.UpdatedAt).Scan(&revision, &updatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrCheckpointForkConflict
		}
		if err != nil {
			return nil, err
		}
		rec.Revision = revision
		rec.UpdatedAt = updatedAt
		return &rec, nil
	}
	var revision int64
	var updatedAt time.Time
	err = d.pool.QueryRow(ctx,
		`UPDATE checkpoint_forks SET state = $2, parent_todo_id = $3, idempotency_key = $4, record = $5,
		        revision = revision + 1, updated_at = $6
		 WHERE id = $1 AND revision = $7
		 RETURNING revision, updated_at`,
		string(rec.ID), string(rec.State), string(rec.ParentTodoID), rec.IdempotencyKey, raw, rec.UpdatedAt, expectedRevision).
		Scan(&revision, &updatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrCheckpointForkConflict
	}
	if err != nil {
		return nil, err
	}
	rec.Revision = revision
	rec.UpdatedAt = updatedAt
	return &rec, nil
}
