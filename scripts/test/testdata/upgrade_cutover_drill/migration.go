package upgrade

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/db"
)

//go:embed cutover_drill_target.sql
var drillTargetSQL string

// Model the split-table reference tests with the real personad entry points.
// Only a drill candidate built through the temporary overlay registers these units.
func drillRegistry() Registry {
	var registry Registry
	for _, track := range []db.MigrationTrack{db.HubMigrationTrack(), db.ManagerMigrationTrack()} {
		unit := db.ControlledMigration{
			Track: track, ID: "split-drill-entries", FromGeneration: db.BaselineGeneration,
			Transform: drillSplit,
			Assert:    drillAssert,
		}
		// The Hub fixture wraps the real retirement below. Keep its catalog
		// identity and SQL prefix when the candidate resolves the live range.
		if track == db.HubMigrationTrack() {
			retirement := db.RetireWebBundleReviews()
			unit.ID, unit.CutoffVersion = retirement.ID, retirement.CutoffVersion
		}
		if err := registry.RegisterMigration(NewMigrationUnit(unit, true)); err != nil {
			panic(err)
		}
	}
	return registry
}

func drillSplit(ctx context.Context, sql db.MigrationSQL) error {
	var database string
	if err := sql.QueryRow(ctx, `SELECT current_database()`).Scan(&database); err != nil {
		return err
	}
	state := filepath.Join(os.Getenv("PERSONA_HOME"), "controlled-upgrade")
	raw, err := os.ReadFile(filepath.Join(state, "attempt.json"))
	if err != nil {
		return err
	}
	var attempt struct {
		Phase  string `json:"phase"`
		Backup string `json:"backup"`
	}
	if err := json.Unmarshal(raw, &attempt); err != nil {
		return err
	}
	if attempt.Phase != "may_commit" || attempt.Backup == "" {
		return errors.New("drill SQL ran before may_commit")
	}
	if _, err := os.Stat(filepath.Join(attempt.Backup, "manifest.json")); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "drill observed may_commit for %s\n", database)
	if database == "hub" {
		if err := db.RetireWebBundleReviews().Transform(ctx, sql); err != nil {
			return err
		}
	}
	if _, err := sql.Exec(ctx, drillTargetSQL); err != nil {
		return err
	}
	_, err = sql.Exec(ctx, `
		INSERT INTO upgrade_drill_headers SELECT id FROM upgrade_drill_entries;
		INSERT INTO upgrade_drill_bodies SELECT id, body FROM upgrade_drill_entries;
		DROP TABLE upgrade_drill_entries`)
	return err
}

func drillAssert(ctx context.Context, sql db.MigrationSQL) error {
	var database string
	var count int
	if err := sql.QueryRow(ctx, `
		SELECT current_database(), count(*)
		FROM upgrade_drill_headers JOIN upgrade_drill_bodies USING (id)`).Scan(&database, &count); err != nil {
		return err
	}
	if count != 2 || os.Getenv("CUTOVER_DRILL_FAIL_DATABASE") == database {
		return errors.New("drill split-table assertion failed after may_commit")
	}
	if database == "hub" {
		return db.RetireWebBundleReviews().Assert(ctx, sql)
	}
	return nil
}
