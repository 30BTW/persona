package db

import "context"

// HasHealthRecords reports whether the owner's Health records hold anything: an intake entry, a strength set or
// workout, an archived sample or an uploaded workout's receipt. It stops at the first row and reads no values.
func (d *DB) HasHealthRecords(ctx context.Context) (bool, error) {
	var has bool
	err := d.pool.QueryRow(ctx, `SELECT
		EXISTS (SELECT 1 FROM health_intake WHERE deleted_at IS NULL)
		OR EXISTS (SELECT 1 FROM health_strength_sets WHERE deleted_at IS NULL)
		OR EXISTS (SELECT 1 FROM health_strength_workouts)
		OR EXISTS (SELECT 1 FROM health_archive_samples WHERE deleted_at IS NULL)
		OR EXISTS (SELECT 1 FROM settings WHERE starts_with(key, 'health.workout.receipt.'))`).Scan(&has)
	return has, err
}

// HasSpaceRecordings reports whether any recording is saved into a track. It stops at the first row.
func (d *DB) HasSpaceRecordings(ctx context.Context) (bool, error) {
	var has bool
	err := d.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM assistant_space_recordings WHERE deleted_at IS NULL)`).Scan(&has)
	return has, err
}
