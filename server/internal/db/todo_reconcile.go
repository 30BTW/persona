package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

var ErrTodoReconcileProposalNotFound = errors.New("todo reconcile proposal not found")

const (
	TodoReconcileProposalProposed  = "proposed"
	TodoReconcileProposalDismissed = "dismissed"
	TodoReconcileProposalConfirmed = "confirmed"
)

// TodoReconcileProposal is the persistence envelope. Payload belongs to assistant/reconcile; the database treats it as
// an opaque JSON object while using the separate fingerprint and state columns to enforce one decision per evidence.
type TodoReconcileProposal struct {
	ID                  string
	TodoID              string
	EvidenceFingerprint string
	Payload             json.RawMessage
	State               string
	CreatedAt           time.Time
	DecidedAt           *time.Time
}

const todoReconcileProposalColumns = `id, todo_id, evidence_fingerprint, payload, state, created_at, decided_at`

func scanTodoReconcileProposal(row pgx.Row) (*TodoReconcileProposal, error) {
	var p TodoReconcileProposal
	if err := row.Scan(&p.ID, &p.TodoID, &p.EvidenceFingerprint, &p.Payload, &p.State, &p.CreatedAt, &p.DecidedAt); err != nil {
		return nil, err
	}
	return &p, nil
}

// CreateTodoReconcileProposal inserts exactly one proposed row per todo and evidence fingerprint. False is a replay or
// a concurrent decision; callers must read the existing row and must not overwrite a dismissed or confirmed decision.
func (d *DB) CreateTodoReconcileProposal(ctx context.Context, p TodoReconcileProposal) (bool, error) {
	tag, err := d.pool.Exec(ctx, `INSERT INTO todo_reconcile_proposals
		(id, todo_id, evidence_fingerprint, payload, state, created_at, decided_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT DO NOTHING`,
		p.ID, p.TodoID, p.EvidenceFingerprint, p.Payload, p.State, p.CreatedAt.UTC(), p.DecidedAt)
	return tag.RowsAffected() == 1, err
}

func (d *DB) TodoReconcileProposalByFingerprint(ctx context.Context, todoID, fingerprint string) (*TodoReconcileProposal, error) {
	p, err := scanTodoReconcileProposal(d.pool.QueryRow(ctx, `SELECT `+todoReconcileProposalColumns+
		` FROM todo_reconcile_proposals WHERE todo_id = $1 AND evidence_fingerprint = $2`, todoID, fingerprint))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return p, err
}

func (d *DB) TodoReconcileProposalByID(ctx context.Context, todoID, id string) (*TodoReconcileProposal, error) {
	p, err := scanTodoReconcileProposal(d.pool.QueryRow(ctx, `SELECT `+todoReconcileProposalColumns+
		` FROM todo_reconcile_proposals WHERE todo_id = $1 AND id = $2`, todoID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrTodoReconcileProposalNotFound
	}
	return p, err
}

// ListTodoReconcileProposals returns one todo's rows in a state, oldest first. The read surface uses "proposed" only.
func (d *DB) ListTodoReconcileProposals(ctx context.Context, todoID, state string) ([]TodoReconcileProposal, error) {
	rows, err := d.pool.Query(ctx, `SELECT `+todoReconcileProposalColumns+` FROM todo_reconcile_proposals
		WHERE todo_id = $1 AND state = $2 ORDER BY created_at, id`, todoID, state)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TodoReconcileProposal{}
	for rows.Next() {
		p, err := scanTodoReconcileProposal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

// DecideTodoReconcileProposal performs the single proposed -> dismissed/confirmed transition. A repeated request for
// the same terminal state returns changed=false and the stored row; no path resurrects a dismissed proposal.
func (d *DB) DecideTodoReconcileProposal(ctx context.Context, todoID, id, from, to string, at time.Time) (*TodoReconcileProposal, bool, error) {
	p, err := scanTodoReconcileProposal(d.pool.QueryRow(ctx, `UPDATE todo_reconcile_proposals
		SET state = $4, decided_at = $5 WHERE todo_id = $1 AND id = $2 AND state = $3
		RETURNING `+todoReconcileProposalColumns, todoID, id, from, to, at.UTC()))
	if err == nil {
		return p, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, false, err
	}
	p, err = d.TodoReconcileProposalByID(ctx, todoID, id)
	return p, false, err
}

// MarkTodoRecipientInvalid records a permanent recipient failure without closing or touching the business update
// clock. Repeated events are no-ops. The lifecycle sweep's sticky-state rule preserves this observation on renewal.
func (d *DB) MarkTodoRecipientInvalid(ctx context.Context, id string, at time.Time) (bool, error) {
	tag, err := d.pool.Exec(ctx, `UPDATE todos SET lifecycle_state = $2, last_reviewed_at = $3
		WHERE id = $1 AND done_at IS NULL AND lifecycle_state <> $2`, id, ItemLifecycleRecipientInvalid, at.UTC())
	return tag.RowsAffected() == 1, err
}

// TodoPRMergeObservation is the cached forge state already persisted in todo_pr_followups. No forge call is implied.
type TodoPRMergeObservation struct {
	TodoID     string
	URL        string
	State      string
	ObservedAt *time.Time
}

func (d *DB) ListTodoPRMergeObservations(ctx context.Context, todoID string) ([]TodoPRMergeObservation, error) {
	rows, err := d.pool.Query(ctx, `SELECT todo_id, pr_url, state, last_observed_at
		FROM todo_pr_followups WHERE todo_id = $1 ORDER BY pr_url`, todoID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TodoPRMergeObservation{}
	for rows.Next() {
		var observation TodoPRMergeObservation
		if err := rows.Scan(&observation.TodoID, &observation.URL, &observation.State, &observation.ObservedAt); err != nil {
			return nil, err
		}
		out = append(out, observation)
	}
	return out, rows.Err()
}
