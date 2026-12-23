package upgrade

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
)

func TestHealthClaimedCandidateStartupIsTerminal(t *testing.T) {
	track := db.ManagerMigrationTrack()
	policy := db.CurrentCompatibility(track)
	r := HubMigrationRegistry()
	for _, receipts := range [][]candidateReceipt{
		{{Generation: 3, Unit: "health-authority-claimed"}},
		{{Generation: 2, Unit: "manager-cutover"}, {Generation: 3, Unit: "health-authority-claimed"}},
	} {
		ledger := &candidateLedger{
			MigrationCompatibilitySnapshot: db.MigrationCompatibilitySnapshot{Generation: 3, LatestMigration: 20261223072719},
			Receipts:                       receipts,
		}
		if err := r.checkCandidateStartup(policy, 0, 3, ledger); err != nil {
			t.Fatalf("known Health claim %+v rejected: %v", receipts, err)
		}
	}
	for _, receipts := range [][]candidateReceipt{
		{{Generation: 3, Unit: "forged"}},
		{{Generation: 2, Unit: "unknown"}, {Generation: 3, Unit: "health-authority-claimed"}},
	} {
		ledger := &candidateLedger{
			MigrationCompatibilitySnapshot: db.MigrationCompatibilitySnapshot{Generation: 3, LatestMigration: 20261223072719},
			Receipts:                       receipts,
		}
		if err := r.checkCandidateStartup(policy, 0, 3, ledger); err == nil {
			t.Fatalf("unknown receipt set %+v accepted", receipts)
		}
	}
}

func TestHealthClaimedCandidateStartupContinuesBeyondTerminalGeneration(t *testing.T) {
	track := db.ManagerMigrationTrack()
	wideWindow := db.GenerationRange{Min: db.BaselineGeneration, Max: 5}
	wide := db.CompatibilityPolicy{Track: track, Read: wideWindow, Write: wideWindow}
	emptyCatalog := func(db.MigrationTrack) []db.ControlledMigration { return nil }
	ledger := &candidateLedger{
		MigrationCompatibilitySnapshot: db.MigrationCompatibilitySnapshot{Generation: 3, LatestMigration: 20261223072719},
		Receipts:                       []candidateReceipt{{Generation: 3, Unit: db.HealthAuthorityRollbackReceipt}},
	}
	receipts := []db.MigrationReceipt{{Track: track, Generation: 3, UnitID: db.HealthAuthorityRollbackReceipt}}

	t.Run("target four keeps the ordinary write window", func(t *testing.T) {
		policy := wide
		policy.Read.Max, policy.Write.Max = 3, 3
		registry := Registry{catalog: emptyCatalog}
		err := registry.checkCandidateStartup(policy, 3, 4, ledger)
		if !errors.Is(err, db.ErrUnsupportedGeneration) {
			t.Fatalf("target 4 with a generation-3 write window: got %v, want ErrUnsupportedGeneration", err)
		}
	})

	t.Run("one hop target four resolves the historical prefix", func(t *testing.T) {
		registry := Registry{units: []MigrationUnit{pipelineUnit(3, "generation-four")}, catalog: emptyCatalog}
		if err := registry.checkCandidateStartup(wide, 3, 4, ledger); err != nil {
			t.Fatalf("target 4 with its generation-3 unit rejected: %v", err)
		}
		steps, err := registry.resolveMigrationRange(wide, 3, 3, false, receipts, ledger.ClassifyAt)
		if err != nil || len(steps) != 1 {
			t.Fatalf("target 4 plan: %d steps, %v; want one step and nil", len(steps), err)
		}
	})

	t.Run("manager cutover predecessor remains valid", func(t *testing.T) {
		withCutover := &candidateLedger{
			MigrationCompatibilitySnapshot: db.MigrationCompatibilitySnapshot{Generation: 3, LatestMigration: 20261223072719},
			Receipts: []candidateReceipt{
				{Generation: 2, Unit: "manager-cutover"},
				{Generation: 3, Unit: db.HealthAuthorityRollbackReceipt},
			},
		}
		registry := Registry{units: []MigrationUnit{pipelineUnit(3, "generation-four")}, catalog: emptyCatalog}
		if err := registry.checkCandidateStartup(wide, 3, 4, withCutover); err != nil {
			t.Fatalf("Health prefix after manager cutover rejected: %v", err)
		}
	})

	t.Run("from four target five requires both later units", func(t *testing.T) {
		registry := Registry{units: []MigrationUnit{pipelineUnit(3, "generation-four")}, catalog: emptyCatalog}
		err := registry.checkCandidateStartup(wide, 4, 5, ledger)
		if !errors.Is(err, db.ErrMigrationPrerequisite) {
			t.Fatalf("missing generation-4 unit: got %v, want ErrMigrationPrerequisite", err)
		}

		registry.units = append(registry.units, pipelineUnit(4, "generation-five"))
		if err := registry.checkCandidateStartup(wide, 4, 5, ledger); err != nil {
			t.Fatalf("complete generation-3 and generation-4 chain rejected: %v", err)
		}
		steps, err := registry.resolveMigrationRange(wide, 4, 3, false, receipts, ledger.ClassifyAt)
		if err != nil || len(steps) != 2 {
			t.Fatalf("target 5 plan: %d steps, %v; want two steps and nil", len(steps), err)
		}
		if steps[0].ID() != "generation-four" || steps[1].ID() != "generation-five" {
			t.Fatalf("unexpected plan order: %q, %q", steps[0].ID(), steps[1].ID())
		}
	})
}
