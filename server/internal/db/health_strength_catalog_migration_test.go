package db

import (
	"bytes"
	"fmt"
	"testing"
)

func strengthID(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

// The catalog_key migration must not rewrite existing exercises, sets or drafts. The old exercise/save entry points
// are retired, so the legacy rows are seeded with direct SQL in the shape older binaries wrote.
func TestHealthStrengthCatalogMigration(t *testing.T) {
	const version = 20261213064000
	for _, legacy := range []bool{false, true} {
		name := "fresh"
		if legacy {
			name = "existing"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			url := freshDatabase(t)
			var before []byte
			const snapshot = `SELECT jsonb_build_array(
 (SELECT to_jsonb(e) - 'catalog_key' FROM health_strength_exercises e WHERE id=$1),
 (SELECT to_jsonb(s) FROM health_strength_sets s WHERE exercise_id=$1),
 (SELECT to_jsonb(d) FROM health_strength_drafts d WHERE id='00000000-0000-4000-8000-000000000003'))`
			if legacy {
				d, err := Attach(ctx, url, ManagerSet)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(d.Close)
				if err := d.migrateFrom(ctx, buildOf(t, func(v int64) bool { return v < version }, nil)); err != nil {
					t.Fatal(err)
				}
				if _, err := d.pool.Exec(ctx, `
 INSERT INTO health_strength_exercises (id, name, equipment, weight_rule, setting)
 VALUES ('00000000-0000-4000-8000-000000000001', 'Incline machine A', 'machine', 'stack', 'Seat 4');
 INSERT INTO health_strength_sets (id, exercise_id, weight, reps, at)
 VALUES ('00000000-0000-4000-8000-000000000002', '00000000-0000-4000-8000-000000000001', 30, 8, now());
 INSERT INTO health_strength_drafts (id, kind, body, conversation, machine_id, card_id, card_version, created_at, updated_at)
 VALUES ('00000000-0000-4000-8000-000000000003', 'sets',
 '{"sets":[{"exercise":"00000000-0000-4000-8000-000000000001","weight":32.5,"reps":8}]}',
 'test-conversation', 'test-machine', 'test-card', 1, now(), now());`); err != nil {
					t.Fatal(err)
				}
				if err := d.pool.QueryRow(ctx, snapshot, strengthID(1)).Scan(&before); err != nil {
					t.Fatal(err)
				}
			}
			d, err := Open(ctx, url, ManagerSet)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(d.Close)
			if legacy {
				var after []byte
				if err := d.pool.QueryRow(ctx, snapshot, strengthID(1)).Scan(&after); err != nil || !bytes.Equal(before, after) {
					t.Fatalf("upgrade changed the existing exercise, set or draft: before %s, after %s, err %v", before, after, err)
				}
			}
		})
	}
}
