package db

import (
	"context"
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// Each statement alone is a trace the owner's use leaves; the checks run on a read-only connection.
func TestModuleUsage(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	reader, err := AttachReadOnly(ctx, os.Getenv(dbtest.Env), AllSets)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reader.Close)
	assert := func(t *testing.T, check func(context.Context) (bool, error), want bool) {
		t.Helper()
		if got, err := check(ctx); err != nil || got != want {
			t.Fatalf("holds data = %v, %v, want %v", got, err, want)
		}
	}
	const id = "11111111-2222-4333-8444-555555555555"
	const exercise = `INSERT INTO health_strength_exercises (id, name) VALUES ('` + id + `', 'Fake press');`
	const stream = `INSERT INTO health_archive_streams (id) VALUES ('phone');`
	for _, tc := range []struct {
		name, insert string
		check        func(context.Context) (bool, error)
		want         bool
	}{
		{"nothing", ``, reader.HasHealthRecords, false},
		{"intake", `INSERT INTO health_intake (id, kind, amount, at) VALUES ('` + id + `', 'water', 250, now())`, reader.HasHealthRecords, true},
		{"undone intake", `INSERT INTO health_intake (id, kind, amount, at, deleted_at) VALUES ('` + id + `', 'water', 250, now(), now())`, reader.HasHealthRecords, false},
		{"strength set", exercise + `INSERT INTO health_strength_sets (id, exercise_id, weight, reps, at) VALUES ('` + id + `', '` + id + `', 20, 8, now())`, reader.HasHealthRecords, true},
		{"strength workout", `INSERT INTO health_strength_workouts (id, start_at, end_at, report) VALUES ('` + id + `', now(), now() + interval '1 hour', '{}')`, reader.HasHealthRecords, true},
		{"archived sample", stream + `INSERT INTO health_archive_samples (uuid, seq, type, stream_id) VALUES ('s', 1, 'heart_rate', 'phone')`, reader.HasHealthRecords, true},
		{"workout receipt", `INSERT INTO settings (key, value) VALUES ('health.workout.receipt.` + id + `', 'true')`, reader.HasHealthRecords, true},
		{"only a catalog, a stream and settings", exercise + stream + `INSERT INTO settings (key, value) VALUES ('health.archive', '{}')`, reader.HasHealthRecords, false},
		{"no track recording", ``, reader.HasSpaceRecordings, false},
		{"track recording", `INSERT INTO assistant_space_recordings (id, slug, file_name, revision, started_at) VALUES ('` + id + `', 'track', 'a.md', 1, now())`, reader.HasSpaceRecordings, true},
		{"deleted track recording", `INSERT INTO assistant_space_recordings (id, slug, file_name, revision, started_at, deleted_at) VALUES ('` + id + `', 'track', 'a.md', 1, now(), now())`, reader.HasSpaceRecordings, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := d.TruncateForTest(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := d.pool.Exec(ctx, tc.insert); err != nil {
				t.Fatal(err)
			}
			assert(t, tc.check, tc.want)
		})
	}

	t.Run("unreadable", func(t *testing.T) {
		closed, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := reader.HasHealthRecords(closed); err == nil {
			t.Error("HasHealthRecords hid a failed read")
		}
		if _, err := reader.HasSpaceRecordings(closed); err == nil {
			t.Error("HasSpaceRecordings hid a failed read")
		}
	})
}
