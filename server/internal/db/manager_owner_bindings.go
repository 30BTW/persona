package db

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Audit actions persisted in manager_owner_binding_audit.
const (
	ManagerBindingActionBound          = "bound"
	ManagerBindingActionRebound        = "rebound"
	ManagerBindingActionConfirmed      = "binding_confirmed"
	ManagerBindingActionUnbound        = "unbound"
	ManagerBindingActionManagerRemoved = "manager_removed"
)

// ManagerOwnerBinding binds a registered manager (assistant) to one trusted
// sharing owner subject under its enrolling hub authority.
type ManagerOwnerBinding struct {
	ManagerID string    `json:"manager_id"`
	Issuer    string    `json:"-"`
	Subject   string    `json:"owner_subject"`
	Revision  int64     `json:"binding_revision"`
	BoundBy   string    `json:"bound_by,omitempty"`
	BoundAt   time.Time `json:"bound_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ManagerOwnerBindingAudit is one append-only administrator or roster lifecycle
// audit event for a manager owner binding.
type ManagerOwnerBindingAudit struct {
	AuditID       string    `json:"audit_id"`
	Issuer        string    `json:"issuer"`
	ManagerID     string    `json:"manager_id"`
	Subject       string    `json:"owner_subject"`
	Revision      int64     `json:"revision"`
	Action        string    `json:"action"`
	Administrator string    `json:"administrator"`
	Reason        string    `json:"reason"`
	CreatedAt     time.Time `json:"created_at"`
}

// ManagerOwnerBindings returns every live manager-to-owner binding for issuer.
func (d *DB) ManagerOwnerBindings(ctx context.Context, issuer string) ([]ManagerOwnerBinding, error) {
	if issuer == "" {
		return []ManagerOwnerBinding{}, nil
	}
	rows, err := d.pool.Query(ctx,
		`SELECT m.manager_id, m.issuer, m.subject::text, m.revision, m.bound_by, m.bound_at, m.updated_at
		 FROM manager_owner_bindings m
		 JOIN bus_identities b ON b.id = m.manager_id AND b.role = 'manager'
		 WHERE m.issuer = $1
		 ORDER BY m.manager_id`, issuer)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (ManagerOwnerBinding, error) {
		var b ManagerOwnerBinding
		err := r.Scan(&b.ManagerID, &b.Issuer, &b.Subject, &b.Revision, &b.BoundBy, &b.BoundAt, &b.UpdatedAt)
		return b, err
	})
}

// ManagerOwnerBindingByID reads the live owner binding for one manager under issuer.
// Returns (nil, nil) when the manager has no active binding.
func (d *DB) ManagerOwnerBindingByID(ctx context.Context, issuer, managerID string) (*ManagerOwnerBinding, error) {
	if issuer == "" || managerID == "" {
		return nil, nil
	}
	var b ManagerOwnerBinding
	err := d.pool.QueryRow(ctx,
		`SELECT m.manager_id, m.issuer, m.subject::text, m.revision, m.bound_by, m.bound_at, m.updated_at
		 FROM manager_owner_bindings m
		 JOIN bus_identities b ON b.id = m.manager_id AND b.role = 'manager'
		 WHERE m.issuer = $1 AND m.manager_id = $2`, issuer, managerID).
		Scan(&b.ManagerID, &b.Issuer, &b.Subject, &b.Revision, &b.BoundBy, &b.BoundAt, &b.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &b, nil
}

// VerifyManagerOwnerBinding checks live that managerID is currently registered and
// bound to subject under issuer.
func (d *DB) VerifyManagerOwnerBinding(ctx context.Context, issuer, managerID, subject string) (int64, bool, error) {
	if issuer == "" || managerID == "" || subject == "" {
		return 0, false, nil
	}
	var revision int64
	err := d.pool.QueryRow(ctx,
		`SELECT m.revision
		 FROM manager_owner_bindings m
		 JOIN bus_identities b ON b.id = m.manager_id AND b.role = 'manager'
		 WHERE m.issuer = $1 AND m.manager_id = $2 AND m.subject::text = $3`, issuer, managerID, subject).
		Scan(&revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return revision, true, nil
}

// BindManagerOwner binds, confirms, or rebinds a registered manager to subject with
// optimistic revision checking and an append-only audit entry.
func (d *DB) BindManagerOwner(ctx context.Context, issuer, managerID, subject, administrator, reason string, expectedRevision int64) (ManagerOwnerBinding, error) {
	var out ManagerOwnerBinding
	reason = strings.TrimSpace(reason)
	if issuer == "" || managerID == "" || subject == "" || administrator == "" || reason == "" || len(reason) > 1000 || expectedRevision < 0 {
		return out, ErrEnrollmentConflict
	}
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		var locked string
		if err := tx.QueryRow(ctx, `SELECT id FROM bus_identities WHERE id = $1 AND role = 'manager' FOR SHARE`, managerID).Scan(&locked); err != nil {
			return err
		}
		var subjectExists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM owner_subjects WHERE issuer = $1 AND subject::text = $2)`, issuer, subject).Scan(&subjectExists); err != nil {
			return err
		}
		if !subjectExists {
			return ErrEnrollmentConflict
		}
		var current ManagerOwnerBinding
		err := tx.QueryRow(ctx,
			`SELECT manager_id, issuer, subject::text, revision, bound_by, bound_at, updated_at
			 FROM manager_owner_bindings WHERE manager_id = $1 FOR UPDATE`, managerID).
			Scan(&current.ManagerID, &current.Issuer, &current.Subject, &current.Revision, &current.BoundBy, &current.BoundAt, &current.UpdatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			if expectedRevision != 0 {
				return ErrEnrollmentConflict
			}
			if err := tx.QueryRow(ctx,
				`INSERT INTO manager_owner_bindings (manager_id, issuer, subject, bound_by)
				 VALUES ($1, $2, $3::uuid, $4)
				 RETURNING manager_id, issuer, subject::text, revision, bound_by, bound_at, updated_at`,
				managerID, issuer, subject, administrator).
				Scan(&out.ManagerID, &out.Issuer, &out.Subject, &out.Revision, &out.BoundBy, &out.BoundAt, &out.UpdatedAt); err != nil {
				return err
			}
			_, err := tx.Exec(ctx,
				`INSERT INTO manager_owner_binding_audit (issuer, manager_id, subject, revision, action, administrator, reason)
				 VALUES ($1, $2, $3::uuid, $4, $5, $6, $7)`,
				issuer, managerID, subject, out.Revision, ManagerBindingActionBound, administrator, reason)
			return err
		}
		if err != nil {
			return err
		}
		if current.Issuer != issuer || current.Revision != expectedRevision {
			return ErrEnrollmentConflict
		}
		if current.Subject == subject {
			out = current
			_, err := tx.Exec(ctx,
				`INSERT INTO manager_owner_binding_audit (issuer, manager_id, subject, revision, action, administrator, reason)
				 VALUES ($1, $2, $3::uuid, $4, $5, $6, $7)`,
				issuer, managerID, subject, out.Revision, ManagerBindingActionConfirmed, administrator, reason)
			return err
		}
		if err := tx.QueryRow(ctx,
			`UPDATE manager_owner_bindings
			 SET subject = $3::uuid, revision = revision + 1, bound_by = $4, updated_at = now()
			 WHERE manager_id = $1 AND issuer = $2
			 RETURNING manager_id, issuer, subject::text, revision, bound_by, bound_at, updated_at`,
			managerID, issuer, subject, administrator).
			Scan(&out.ManagerID, &out.Issuer, &out.Subject, &out.Revision, &out.BoundBy, &out.BoundAt, &out.UpdatedAt); err != nil {
			return err
		}
		_, err = tx.Exec(ctx,
			`INSERT INTO manager_owner_binding_audit (issuer, manager_id, subject, revision, action, administrator, reason)
			 VALUES ($1, $2, $3::uuid, $4, $5, $6, $7)`,
			issuer, managerID, subject, out.Revision, ManagerBindingActionRebound, administrator, reason)
		return err
	})
	return out, err
}

// UnbindManagerOwner removes the active owner binding for managerID with optimistic
// revision checking and writes an append-only audit entry.
func (d *DB) UnbindManagerOwner(ctx context.Context, issuer, managerID, administrator, reason string, expectedRevision int64) (ManagerOwnerBinding, error) {
	var prior ManagerOwnerBinding
	reason = strings.TrimSpace(reason)
	if issuer == "" || managerID == "" || administrator == "" || reason == "" || len(reason) > 1000 || expectedRevision < 1 {
		return prior, ErrEnrollmentConflict
	}
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx,
			`SELECT manager_id, issuer, subject::text, revision, bound_by, bound_at, updated_at
			 FROM manager_owner_bindings WHERE manager_id = $1 AND issuer = $2 FOR UPDATE`,
			managerID, issuer).
			Scan(&prior.ManagerID, &prior.Issuer, &prior.Subject, &prior.Revision, &prior.BoundBy, &prior.BoundAt, &prior.UpdatedAt); err != nil {
			return err
		}
		if prior.Revision != expectedRevision {
			return ErrEnrollmentConflict
		}
		if _, err := tx.Exec(ctx, `DELETE FROM manager_owner_bindings WHERE manager_id = $1 AND issuer = $2`, managerID, issuer); err != nil {
			return err
		}
		_, err := tx.Exec(ctx,
			`INSERT INTO manager_owner_binding_audit (issuer, manager_id, subject, revision, action, administrator, reason)
			 VALUES ($1, $2, $3::uuid, $4, $5, $6, $7)`,
			issuer, managerID, prior.Subject, prior.Revision+1, ManagerBindingActionUnbound, administrator, reason)
		return err
	})
	return prior, err
}

// ManagerOwnerBindingAudits returns audit entries for one manager ordered newest first.
func (d *DB) ManagerOwnerBindingAudits(ctx context.Context, issuer, managerID string) ([]ManagerOwnerBindingAudit, error) {
	rows, err := d.pool.Query(ctx,
		`SELECT audit_id::text, issuer, manager_id, subject::text, revision, action, administrator, reason, created_at
		 FROM manager_owner_binding_audit
		 WHERE issuer = $1 AND manager_id = $2
		 ORDER BY created_at DESC, revision DESC, audit_id DESC
		 LIMIT 200`, issuer, managerID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (ManagerOwnerBindingAudit, error) {
		var a ManagerOwnerBindingAudit
		err := r.Scan(&a.AuditID, &a.Issuer, &a.ManagerID, &a.Subject, &a.Revision, &a.Action, &a.Administrator, &a.Reason, &a.CreatedAt)
		return a, err
	})
}

// OwnerSubjectActiveCredentials returns live credential IDs currently enrolled
// under (issuer, subject) so security notifications target only the owner's devices.
func (d *DB) OwnerSubjectActiveCredentials(ctx context.Context, issuer, subject string) ([]string, error) {
	if issuer == "" || subject == "" {
		return []string{}, nil
	}
	rows, err := d.pool.Query(ctx,
		`SELECT b.credential_id
		 FROM owner_bindings b
		 JOIN device_tokens t ON t.id = b.credential_id
		 WHERE b.issuer = $1 AND b.subject::text = $2
		   AND b.retired_at IS NULL AND t.revoked_at IS NULL
		 ORDER BY b.credential_id`, issuer, subject)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
