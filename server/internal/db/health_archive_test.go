package db

import (
	"context"
	"io/fs"
	"slices"
	"testing"
)

// The archive migration must stay manager-only and rerunnable over a populated database. The old batch writer is
// gone; seed one legacy row with the same direct SQL shape old binaries wrote, then rerun the migration and read
// the retained change feed through the shared scan helper.
func TestHealthArchiveMigrationIsManagerOnlyAndRerunnable(t *testing.T) {
	files, err := fs.Glob(migrations, "migrations/manager/*_health_archive.sql")
	if err != nil || len(files) != 1 {
		t.Fatalf("migration: %v %v", files, err)
	}
	for _, table := range []string{"health_archive_samples", "health_archive_streams", "health_archive_batches", "health_archive_progress"} {
		if !slices.Contains(ManagerTables(), table) || slices.Contains(HubTables(), table) {
			t.Fatalf("%s belongs only to the manager's migration set", table)
		}
	}
	sql, err := migrations.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	d, ctx := open(t), context.Background()
	const uuid = "3C1E0000-0000-4000-8000-000000000001"
	if _, err := d.pool.Exec(ctx, `INSERT INTO health_archive_streams(id) VALUES ('s1') ON CONFLICT (id) DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `INSERT INTO health_archive_samples (uuid, seq, type, stream_id)
		VALUES ($1, nextval('health_archive_seq'), 'heart_rate', 's1')`, uuid); err != nil {
		t.Fatal(err)
	}
	// Applied again over a migrated database with rows: nothing changes and nothing fails.
	if _, err := d.pool.Exec(ctx, string(sql)); err != nil {
		t.Fatalf("rerun: %v", err)
	}
	var high int64
	if err := d.pool.QueryRow(ctx, `SELECT COALESCE(max(seq), 0) FROM health_archive_samples`).Scan(&high); err != nil {
		t.Fatal(err)
	}
	page, err := healthArchiveChanges(ctx, d.pool, high, 0, 2000, nil)
	if err != nil || page.HasMore || len(page.Changes) != 1 || page.Changes[0].UUID != uuid {
		t.Fatalf("rerun changed the rows: %+v %v", page, err)
	}
	// A drill on a fresh schema: applied inside a transaction that rolls back leaves no trace.
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `CREATE SCHEMA health_archive_drill; SET LOCAL search_path TO health_archive_drill`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, string(sql)); err != nil {
		t.Fatalf("drill: %v", err)
	}
	if _, err := tx.Exec(ctx, string(sql)); err != nil {
		t.Fatalf("drill rerun: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM pg_namespace WHERE nspname = 'health_archive_drill'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rollback left the drill schema: %d %v", n, err)
	}
}
