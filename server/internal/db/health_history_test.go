package db

import (
	"context"
	"testing"
	"time"
)

// seedLegacyIntake inserts one row in the shape the retired Health module wrote. The history read path must
// keep serving it without the module or any plugin installation.
func seedLegacyIntake(t *testing.T, d *DB, id string, at time.Time) {
	t.Helper()
	if _, err := d.pool.Exec(t.Context(),
		`INSERT INTO health_intake(id,kind,amount,at) VALUES ($1,'water',250,$2)`, id, at); err != nil {
		t.Fatal(err)
	}
}

func TestHealthStrengthHistoryIncludesUndoAndWorkoutContext(t *testing.T) {
	d, ctx := open(t), context.Background()
	at := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	exerciseID := "00000000-0000-4000-8000-000000000101"
	workoutID := "00000000-0000-4000-8000-000000000301"
	setIDs := []string{
		"00000000-0000-4000-8000-000000000201",
		"00000000-0000-4000-8000-000000000202",
		"00000000-0000-4000-8000-000000000203",
		"00000000-0000-4000-8000-000000000204",
	}
	if _, err := d.pool.Exec(ctx,
		`INSERT INTO health_strength_exercises(id,name) VALUES ($1,'Synthetic press')`, exerciseID); err != nil {
		t.Fatal(err)
	}
	for i, id := range setIDs {
		weight := 40 - float64(i*5)
		if _, err := d.pool.Exec(ctx,
			`INSERT INTO health_strength_sets(id,exercise_id,weight,reps,at) VALUES ($1,$2,$3,$4,$5)`,
			id, exerciseID, weight, 10+i*2, at.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.pool.Exec(ctx,
		`INSERT INTO health_strength_workouts(id,start_at,end_at,report) VALUES ($1,$2,$3,$4::jsonb)`,
		workoutID, at, at.Add(time.Hour), `{}`); err != nil {
		t.Fatal(err)
	}
	// The old workout writer linked sets inside its window; replicate that window join for the first three.
	if _, err := d.pool.Exec(ctx,
		`UPDATE health_strength_sets SET workout_id=$1 WHERE id = ANY($2::uuid[])`,
		workoutID, setIDs[:3]); err != nil {
		t.Fatal(err)
	}
	// Undo the second set with a fresh sequence, exactly as the retired writer's tombstone did.
	if _, err := d.pool.Exec(ctx,
		`UPDATE health_strength_sets SET deleted_at=now(), seq=nextval('health_strength_set_seq') WHERE id=$1`,
		setIDs[1]); err != nil {
		t.Fatal(err)
	}

	var seenWorkout, seenUndo, seenUnlinked bool
	var after int64
	pages := 0
	for {
		page, err := d.HealthStrengthHistory(ctx, after, 2)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		pages++
		if pages > 20 {
			t.Fatal("pagination did not reach the end")
		}
		for _, row := range page {
			if row.Seq <= after {
				t.Fatalf("cursor did not advance: after=%d row=%d", after, row.Seq)
			}
			if row.ExerciseName != "Synthetic press" {
				t.Fatalf("exercise name = %q, want %q", row.ExerciseName, "Synthetic press")
			}
			if row.WorkoutID != nil && *row.WorkoutID == workoutID {
				seenWorkout = true
				if row.WorkoutStart.IsZero() || !row.WorkoutStart.Equal(at) || row.WorkoutEnd.IsZero() {
					t.Fatalf("workout window missing: %+v", row)
				}
			}
			if row.WorkoutID == nil {
				if !row.WorkoutStart.IsZero() || !row.WorkoutEnd.IsZero() {
					t.Fatalf("unlinked set has a workout window: %+v", row)
				}
				if row.ID == setIDs[3] {
					seenUnlinked = true
				}
			}
			if row.ID == setIDs[1] && row.DeletedAt != nil {
				seenUndo = true
			}
		}
		after = page[len(page)-1].Seq
	}
	if pages < 2 || !seenWorkout || !seenUndo || !seenUnlinked {
		t.Fatalf("pages=%d workout=%v undo=%v unlinked=%v", pages, seenWorkout, seenUndo, seenUnlinked)
	}
	var installations int
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM plugins`).Scan(&installations); err != nil {
		t.Fatal(err)
	}
	if installations != 0 {
		t.Fatalf("test unexpectedly installed %d plugins", installations)
	}
}

// The legacy rows have no installation column, but this exercises the lifecycle states named by #38977 with a real
// plugin row: present, disabled and uninstalled with retained storage. The read result must be identical in each.
func TestHealthHistoryReadsThroughDisableAndRetainedUninstall(t *testing.T) {
	d, ctx := open(t), context.Background()
	resetHealthAuthorityFixture(t, d)
	row, scope := storageFixture(t, d, "health-history-lifecycle")
	cleanupStorageFixture(t, d, row.ID)
	if _, err := d.ExtensionStorage(ctx, scope, fixtureInitial(), fixtureStorageUpdate("kept")); err != nil {
		t.Fatal(err)
	}
	seedID := "00000000-0000-4000-8000-000000000072"
	seedLegacyIntake(t, d, seedID, time.Now())
	read := func(stage string) {
		t.Helper()
		source := openHealthHistory(t, d)
		defer func() { _ = source.Close() }()
		rows, err := source.HealthIntakeChanges(ctx, 0, 10)
		if err != nil || len(rows) != 1 || rows[0].ID != seedID {
			t.Fatalf("%s: rows=%+v err=%v", stage, rows, err)
		}
	}
	read("installed")
	if _, err := d.pool.Exec(ctx, `UPDATE plugins SET enabled=false WHERE id=$1`, row.ID); err != nil {
		t.Fatal(err)
	}
	read("disabled")
	if err := d.DeleteExtensionRecordRetainingData(ctx, row, true); err != nil {
		t.Fatal(err)
	}
	read("uninstalled with retained data")
	var retained int
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM extension_storage_spaces WHERE retained AND extension_key=$1`, row.ID).Scan(&retained); err != nil {
		t.Fatal(err)
	}
	if retained != 1 {
		t.Fatalf("retained spaces = %d, want 1", retained)
	}
}

func TestHealthHistoryQueriesDoNotWrite(t *testing.T) {
	d, ctx := open(t), context.Background()
	resetHealthAuthorityFixture(t, d)
	seedID := "00000000-0000-4000-8000-000000000071"
	seedLegacyIntake(t, d, seedID, time.Now())
	source := openHealthHistory(t, d)
	defer func() { _ = source.Close() }()
	var before int64
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM health_intake`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if _, err := d.HealthStrengthHistory(ctx, 0, 10); err != nil {
			t.Fatal(err)
		}
		if _, err := source.HealthIntakeChanges(ctx, 0, 10); err != nil {
			t.Fatal(err)
		}
		if _, err := source.HealthArchiveChanges(ctx, 0, 10, nil); err != nil {
			t.Fatal(err)
		}
	}
	var after int64
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM health_intake`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if before != after || before != 1 {
		t.Fatalf("read queries changed rows: before=%d after=%d", before, after)
	}
}
