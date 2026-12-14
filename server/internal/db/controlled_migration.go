package db

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// MigrationSQL is the SQL connection inside a controlled migration transaction. Callbacks use it for local SQL
// and leave transaction boundaries and the migration ledger to the runner.
type MigrationSQL struct {
	tx      pgx.Tx
	layout  migrationLayout
	records schemaRecords
}

func (s MigrationSQL) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	return s.tx.Exec(ctx, query, args...)
}

func (s MigrationSQL) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	return s.tx.Query(ctx, query, args...)
}

func (s MigrationSQL) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	return s.tx.QueryRow(ctx, query, args...)
}

// ControlledMigration declares one step to the next data generation. Unit IDs are stable within a track.
// RequiredMigrations are additive milestones. Transform and Assert use the same PostgreSQL transaction.
type ControlledMigration struct {
	Track              MigrationTrack
	ID                 string
	FromGeneration     int64
	CutoffVersion      int64 // Last ordinary SQL version in this catalog step's prerequisite prefix.
	RequiredMigrations []string
	Transform          func(context.Context, MigrationSQL) error
	Assert             func(context.Context, MigrationSQL) error
}

func (m ControlledMigration) Validate() error {
	if m.Track.part == "" || m.ID == "" || m.FromGeneration < BaselineGeneration || m.FromGeneration == math.MaxInt64 ||
		m.Transform == nil || m.Assert == nil {
		return errors.New("controlled migration requires a track, ID, predecessor generation, transform and assertion")
	}
	if m.ID == freshInstallReceiptID {
		return fmt.Errorf("controlled migration ID %q is reserved for fresh installations", m.ID)
	}
	return nil
}

// Matches determines whether the snapshot has the part-aware ledger, generation and milestones a unit requires.
func (m ControlledMigration) Matches(l MigrationLedger) bool {
	if !l.hasPart || l.Generation(m.Track) != m.FromGeneration || l.latestMigration(m.Track) == 0 {
		return false
	}
	for _, name := range m.RequiredMigrations {
		if !l.HasMigration(m.Track, name) {
			return false
		}
	}
	return true
}

// ErrMigrationPrerequisite means the locked database state does not match the declared transition.
var ErrMigrationPrerequisite = errors.New("controlled migration prerequisites are unsatisfied")

// ApplyControlledMigration is the database half of opt-in migration execution. The caller supplies installation
// permission and any required writer stop and backup before invoking it. The lock, recheck, transform, assertion and
// receipt all belong to one transaction. A repeat with the same unit ID and generation returns the durable receipt.
func ApplyControlledMigration(ctx context.Context, d *DB, m ControlledMigration) (MigrationReceipt, error) {
	if err := m.Validate(); err != nil {
		return MigrationReceipt{}, err
	}
	receipt := MigrationReceipt{m.Track, m.ID, m.FromGeneration + 1}
	// Use a fresh statement snapshot after waiting for a concurrent migration to commit.
	err := d.pool.txFunc(WithAcquireWait(ctx, 0), pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(ctx context.Context, tx pgx.Tx) error {
		if err := lockMigrationTx(ctx, tx); err != nil {
			return err
		}
		layout, err := readMigrationLayout(ctx, tx)
		if err != nil {
			return err
		}
		if !layout.split {
			return ErrMigrationPrerequisite
		}
		l, err := layout.read(ctx, tx)
		if err != nil {
			return err
		}
		if recorded, ok := l.Receipt(m.Track, m.ID); ok {
			if recorded != receipt {
				return fmt.Errorf("%w: unit ID already recorded at generation %d", ErrMigrationPrerequisite, recorded.Generation)
			}
			return nil
		}
		l.normalizeRenumbered()
		if !m.Matches(l) {
			return ErrMigrationPrerequisite
		}
		return applyMigration(ctx, tx, layout.relation(), upgradePrefix+m.Track.part, migrationFile{upgradePrefix + m.ID, -receipt.Generation}, func() error {
			sql := MigrationSQL{tx: tx, layout: layout, records: l.records}
			if err := m.Transform(ctx, sql); err != nil {
				return fmt.Errorf("transform: %w", err)
			}
			if err := m.Assert(ctx, sql); err != nil {
				return fmt.Errorf("assert: %w", err)
			}
			return nil
		})
	})
	if err != nil {
		return MigrationReceipt{}, fmt.Errorf("controlled migration %s/%s: %w", m.Track, m.ID, err)
	}
	return receipt, nil
}

func lockMigrationTx(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, schemaMigrationLock)
	return err
}
