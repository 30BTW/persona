package upgrade

import (
	"fmt"
	"math"

	"github.com/nwverse/persona/server/internal/db"
)

func validatePredecessor(track db.MigrationTrack, from int64) error {
	if from < 0 || from == math.MaxInt64 {
		return fmt.Errorf("%w: invalid %s predecessor %d", db.ErrMigrationPrerequisite, track, from)
	}
	return nil
}

// ResolveMigrationRange plans one track from a read snapshot. The release declares
// the last predecessor, or zero for direct startup. Selection grants no permission
// to execute a step. Each step still needs its own locked prerequisite check.
func (r Registry) ResolveMigrationRange(policy db.CompatibilityPolicy, fromGeneration int64, ledger db.MigrationLedger) ([]MigrationUnit, error) {
	if err := validatePredecessor(policy.Track, fromGeneration); err != nil {
		return nil, err
	}
	live := ledger.Generation(policy.Track)
	target := max(live, fromGeneration+1)
	// Only the final generation must support service. A truly empty database
	// starts through Open at Write.Min and has no controlled history to migrate.
	if err := ledger.RequireWritableAt(policy, target); err != nil || ledger.Fresh() {
		return nil, err
	}
	steps, err := r.resolveSteps(policy.Track, ledger.Receipts(policy.Track), target)
	if err != nil || len(steps) == 0 {
		return nil, err
	}
	// Matches checks the part-aware ledger, ordinary history and first step's milestones
	// at the real generation. Later steps also require their explicit milestones
	// on entry. Ordinary SQL covered by a cutoff belongs to the transaction.
	if !steps[0].migration.Matches(ledger) {
		return nil, fmt.Errorf("%w: %s/%s cannot start at generation %d", db.ErrMigrationPrerequisite, policy.Track, steps[0].ID(), live)
	}
	for _, unit := range steps[1:] {
		for _, name := range unit.migration.RequiredMigrations {
			if !ledger.HasMigration(policy.Track, name) {
				return nil, fmt.Errorf("%w: %s/%s requires %s", db.ErrMigrationPrerequisite, policy.Track, unit.ID(), name)
			}
		}
	}
	return steps, nil
}

// resolveSteps walks the ordered receipts before selecting any future steps.
func (r Registry) resolveSteps(track db.MigrationTrack, receipts []db.MigrationReceipt, target int64) ([]MigrationUnit, error) {
	byFrom := make(map[int64]MigrationUnit)
	byID := make(map[string]int64)
	for _, unit := range r.units {
		m := unit.migration
		if m.Track != track {
			continue
		}
		if _, exists := byFrom[m.FromGeneration]; exists || byID[m.ID] != 0 {
			return nil, fmt.Errorf("%w: conflicting %s unit %q at generation %d", db.ErrMigrationPrerequisite, track, m.ID, m.FromGeneration)
		}
		byFrom[m.FromGeneration] = unit
		byID[m.ID] = m.FromGeneration
	}
	// A catalog entry proves historical identity even when the installation
	// hasn't registered that step for execution.
	for _, m := range db.MigrationSteps(track) {
		unit, registered := byFrom[m.FromGeneration]
		from, known := byID[m.ID]
		if (registered && unit.ID() != m.ID) || (known && from != m.FromGeneration) {
			return nil, fmt.Errorf("%w: %s registry conflicts with catalog unit %q at generation %d", db.ErrMigrationPrerequisite, track, m.ID, m.FromGeneration)
		}
		byID[m.ID] = m.FromGeneration
	}

	live := int64(db.BaselineGeneration)
	for i, receipt := range receipts {
		// A legacy fresh installation replaces only the initial prefix.
		if i == 0 && receipt.IsFreshInstallReceipt() {
			live = receipt.Generation
			continue
		}
		if receipt.Generation != live+1 {
			return nil, fmt.Errorf("%w: expected %s receipt for generation %d, got %d", db.ErrMigrationPrerequisite, track, live+1, receipt.Generation)
		}
		if byID[receipt.UnitID] != live {
			return nil, fmt.Errorf("%w: invalid %s unit ID %q for generation %d", db.ErrMigrationPrerequisite, track, receipt.UnitID, receipt.Generation)
		}
		live = receipt.Generation
	}

	var steps []MigrationUnit
	for g := live; g < target; g++ {
		unit, ok := byFrom[g]
		if !ok {
			return nil, fmt.Errorf("%w: no %s step registered from generation %d", db.ErrMigrationPrerequisite, track, g)
		}
		if !unit.RequiresStoppedBackup() {
			return nil, fmt.Errorf("%w: %s/%s does not require a stopped backup", db.ErrMigrationPrerequisite, track, unit.ID())
		}
		steps = append(steps, unit)
	}
	return steps, nil
}
