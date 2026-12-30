package claimtest

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
)

// Space is the durable space under test, independent of installation generation.
type Space struct {
	DB *db.DB
	ID string
}

// InstallOriginal fills the migration fixture with the original signed package's grants.
func (s Space) InstallOriginal(t *testing.T, p *extension.Extension, target db.HealthMigrationTarget, previousCollections []string) (extension.Record, db.HealthMigrationTarget) {
	t.Helper()
	old := p.Record
	old.Enabled = true
	if previousCollections != nil {
		previous := *p.Full
		previous.Permissions.Storage = &extension.StoragePermission{Records: previousCollections}
		old.Granted, old.GrantedDigest = previous.Permissions, extension.Digest(&previous)
		old.Manifest, _ = json.Marshal(&previous)
	}
	old.Version, old.PackageDigest = target.PackageVersion, target.PackageDigest
	old.InstalledAt, old.UpdatedAt = target.InstalledAt, target.UpdatedAt
	if err := s.DB.PutExtension(t.Context(), old); err != nil {
		t.Fatal(err)
	}
	initial, _ := json.Marshal(storage.NewState())
	if err := s.DB.Transaction(t.Context(), func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `UPDATE extension_storage_spaces SET extension_key=$1, state=$2 WHERE id=$3`, old.ID, []byte(initial), s.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	current, err := s.DB.ReadMigrationTarget(t.Context(), old.StorageKey(), old.StorageKey(), old.ID, target.InstallationID, old.InstalledAt)
	if err != nil {
		t.Fatal(err)
	}
	current.PackageVersion = old.Version
	old.UpdatedAt = current.UpdatedAt
	return old, current
}

// Reinstall compares every row and collection head across both operations.
func (s Space) Reinstall(t *testing.T, old extension.Record, row *extension.Record) {
	t.Helper()
	s.writeCollections(t, old)
	before := s.Snapshot(t)
	if err := s.DB.DeleteExtensionRecordRetainingData(t.Context(), old, true); err != nil {
		t.Fatal(err)
	}
	row.NewInstallation = true
	if err := s.DB.PrepareExtensionReinstall(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.PutExtension(t.Context(), *row); err != nil {
		t.Fatal(err)
	}
	if before != s.Snapshot(t) {
		t.Fatal("retention or reinstall changed records or the completed migration")
	}
}

func (s Space) writeCollections(t *testing.T, row extension.Record) {
	t.Helper()
	scope := extension.StorageScope{Plugin: row.StorageKey(), PublicID: row.ID, InstalledAt: row.InstalledAt, UpdatedAt: row.UpdatedAt, Granted: row.Granted.Storage, Start: true, Run: "initial"}
	initial, _ := json.Marshal(storage.NewState())
	if _, err := s.DB.ExtensionStorage(t.Context(), scope, initial, storage.BindRun(scope.Run)); err != nil {
		t.Fatal(err)
	}
	scope.Start = false
	var ops []extension.RecordOperation
	for _, name := range row.Granted.Storage.Records {
		ops = append(ops, extension.RecordOperation{Op: extension.RecordOpPut, Collection: extension.RecordCollection(name), Key: "first", SortKey: []byte(name), Data: []byte(`{"fixture":true}`)})
	}
	plan, err := storage.PlanRecordBatch(storage.NewRequestID(time.Now()), nil, ops)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < plan.PartCount; i++ {
		part, err := plan.Part(i)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.DB.ExtensionRecordsCommitPart(t.Context(), scope, part); err != nil {
			t.Fatal(err)
		}
	}
}

func (s Space) Snapshot(t *testing.T) string {
	t.Helper()
	var result string
	if err := s.DB.Transaction(t.Context(), func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `SELECT jsonb_build_array(
			(SELECT jsonb_agg(r ORDER BY collection,record_key) FROM extension_records r WHERE space_id=$1),
			(SELECT jsonb_agg(h ORDER BY collection) FROM extension_record_heads h WHERE space_id=$1),
			(SELECT to_jsonb(m) FROM health_migration_runs m WHERE target_space_id=$1))::text`, s.ID).Scan(&result)
	}); err != nil {
		t.Fatal(err)
	}
	return result
}

func CheckFreshStorage(t *testing.T, database *db.DB, row extension.Record) {
	t.Helper()
	initial, _ := json.Marshal(storage.NewState())
	var pristine, bound bool
	var records, secrets int
	if err := database.Transaction(t.Context(), func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `SELECT state=$2::jsonb, runtime<>'',
			(SELECT count(*) FROM extension_record_heads WHERE space_id=s.id),
			(SELECT count(*) FROM extension_secrets WHERE plugin=s.plugin)
			FROM extension_storage_spaces s WHERE plugin=$1 AND NOT retained`, row.StorageKey(), []byte(initial)).Scan(&pristine, &bound, &records, &secrets)
	}); err != nil {
		t.Fatal(err)
	}
	t.Logf("after startup: pristine=%v bound=%v record heads=%d secrets=%d", pristine, bound, records, secrets)
	if !pristine || !bound || records != 0 || secrets != 0 {
		t.Fatal("startup occupied the reinstall")
	}
}

func (s Space) CheckGuestWrite(t *testing.T, originalCollections int) {
	t.Helper()
	var preserved, advanced int
	if err := s.DB.Transaction(t.Context(), func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE record_key='first' AND seq=1),
			count(*) FILTER (WHERE collection='entries' AND seq>1) FROM extension_records WHERE space_id=$1`, s.ID).Scan(&preserved, &advanced)
	}); err != nil || preserved != originalCollections || advanced != 1 {
		t.Fatalf("records after guest write: kept=%d advanced=%d error=%v", preserved, advanced, err)
	}
	t.Logf("preserved all %d collection rows and the original sequences, guest write advanced entries", preserved)
}

func (s Space) ReconnectAudits(t *testing.T, row extension.Record) int {
	t.Helper()
	var audits int
	if err := s.DB.Transaction(t.Context(), func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `SELECT count(*) FROM plugin_audit WHERE action='claim_reconnected' AND detail->>'to_generation'=$1`,
			strconv.FormatInt(row.InstalledAt.UnixMicro(), 10)).Scan(&audits)
	}); err != nil {
		t.Fatal(err)
	}
	return audits
}

// Hide simulates a missing source without deleting the fixture.
func (s Space) Hide(t *testing.T) {
	t.Helper()
	if err := s.DB.Transaction(t.Context(), func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `UPDATE extension_storage_spaces SET extension_key='unrelated' WHERE id=$1`, s.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// Attach simulates a manager that restored storage before claims were updated.
func (s Space) Attach(t *testing.T, row extension.Record) {
	t.Helper()
	if err := s.DB.Transaction(t.Context(), func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `UPDATE extension_storage_spaces SET extension_key=$1, plugin=$2, installed_at=$3, retained=false,
			retired_at=NULL,retained_installed_at=NULL,restore_request='earlier',restore_fingerprint='earlier' WHERE id=$4`, row.ID, row.StorageKey(), row.InstalledAt, s.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
