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
	track := policy.Track
	live := ledger.Generation(track)
	steps, err := r.resolveMigrationRange(policy, fromGeneration, live, ledger.Fresh(), ledger.Receipts(track), ledger.ClassifyAt)
	if err == nil && len(steps) != 0 && !steps[0].migration.Matches(ledger) {
		return nil, fmt.Errorf("%w: %s/%s cannot start at generation %d", db.ErrMigrationPrerequisite, track, steps[0].ID(), live)
	}
	return steps, err
}

// The candidate and the stopped installer use the same planner. Both ledger
// views classify ordinary milestones at the final generation, never at an
// intermediate generation the candidate need not support for normal service.
func (r Registry) resolveMigrationRange(policy db.CompatibilityPolicy, from, live int64, fresh bool, receipts []db.MigrationReceipt,
	classify func(db.CompatibilityPolicy, int64) (db.Compatibility, error)) ([]MigrationUnit, error) {
	if err := validatePredecessor(policy.Track, from); err != nil {
		return nil, err
	}
	target := max(live, from+1)
	result, err := classify(policy, target)
	if err != nil || fresh {
		return nil, err
	}
	if !result.Writable {
		return nil, fmt.Errorf("%w: %s generation %d, missing milestones %v", db.ErrUnsupportedGeneration, policy.Track, target, result.MissingMigrations)
	}
	steps, err := r.resolveSteps(policy.Track, receipts, target)
	if err != nil {
		return nil, err
	}
	if int64(len(steps)) != target-live {
		return nil, fmt.Errorf("%w: %s receipts disagree with generation %d", db.ErrMigrationPrerequisite, policy.Track, live)
	}
	for _, unit := range steps {
		if len(unit.migration.RequiredMigrations) == 0 {
			continue
		}
		policy.RequiredMigrations = unit.migration.RequiredMigrations
		if check, err := classify(policy, target); err != nil || !check.Writable {
			return nil, fmt.Errorf("%w: %s/%s requires %v", db.ErrMigrationPrerequisite, policy.Track, unit.ID(), check.MissingMigrations)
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
