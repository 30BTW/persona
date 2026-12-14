package db

import (
	"fmt"
	"slices"
)

// MigrationSteps returns fresh definitions in generation order. Adding a step here
// does not activate it or change the release's supported generation range.
func MigrationSteps(track MigrationTrack) []ControlledMigration {
	switch track {
	case HubMigrationTrack():
		return []ControlledMigration{
			RetireWebBundleReviews(),
		}
	default:
		return nil
	}
}

// Check the catalog against the same embedded ordinary SQL files as Open.
// Ad hoc migrations (including drill units) need no catalog cutoff.
func validateMigrationSteps(track MigrationTrack, steps []ControlledMigration) error {
	if track != HubMigrationTrack() && track != ManagerMigrationTrack() {
		return fmt.Errorf("unknown migration track %q", track)
	}
	plan, err := planMigrations(migrations, []string{track.part})
	if err != nil {
		return err
	}
	seen := make(map[string]bool)
	var cutoff int64
	for i, step := range steps {
		if err := step.Validate(); err != nil {
			return fmt.Errorf("%s step %d: %w", track, i, err)
		}
		if step.Track != track {
			return fmt.Errorf("%s belongs to track %s, want %s", step.ID, step.Track, track)
		}
		if seen[step.ID] {
			return fmt.Errorf("duplicate %s step %q", track, step.ID)
		}
		seen[step.ID] = true
		if want := BaselineGeneration + int64(i); step.FromGeneration != want {
			return fmt.Errorf("%s starts at generation %d, want %d", step.ID, step.FromGeneration, want)
		}
		if step.CutoffVersion < cutoff {
			return fmt.Errorf("%s cutoff decreased from %d to %d", step.ID, cutoff, step.CutoffVersion)
		}
		cutoff = step.CutoffVersion
		if cutoff <= 0 || !slices.ContainsFunc(plan[track.part], func(f migrationFile) bool { return f.version == cutoff }) {
			return fmt.Errorf("%s cutoff %d is not an ordinary %s migration", step.ID, cutoff, track)
		}
	}
	return nil
}
