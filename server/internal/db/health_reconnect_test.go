package db

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/extension"
)

func TestClaimedSpaceDeletionRefused(t *testing.T) {
	for _, action := range []string{"uninstall", "purge one", "purge all"} {
		t.Run(action, func(t *testing.T) {
			f := newHealthMigrationFixture(t)
			d, ctx := f.db, f.ctx
			f.freeze(t)
			if _, err := d.ClaimHealthAuthority(ctx, HealthAuthorityClaim{
				ExpectedEpoch: f.epoch,
				Target:        HealthAuthorityTarget{Extension: "health", StorageKey: "health", SpaceID: f.target.SpaceID, InstallationGeneration: f.target.InstallationGeneration},
				Evidence:      HealthAuthorityEvidence{Source: "owner-confirmed-migration"},
			}); err != nil {
				t.Fatal(err)
			}
			row := extension.Record{ID: "health", Version: f.target.PackageVersion, Source: extension.SourceInstalled, InstalledAt: f.target.InstalledAt}
			if _, err := d.pool.Exec(ctx, `INSERT INTO extension_record_heads VALUES ($1,'entries',7,1,1)`, f.target.SpaceID); err != nil {
				t.Fatal(err)
			}
			if _, err := d.pool.Exec(ctx, `INSERT INTO extension_records VALUES ($1,'entries','item','','7','x')`, f.target.SpaceID); err != nil {
				t.Fatal(err)
			}
			if action != "uninstall" {
				if err := d.DeleteExtensionRecordRetainingData(ctx, row, true); err != nil {
					t.Fatal(err)
				}
			}
			snapshot := func() string {
				var state string
				if err := d.pool.QueryRow(ctx, `SELECT jsonb_build_array(
					(SELECT to_jsonb(a) FROM health_authority a),
					(SELECT to_jsonb(p) FROM plugins p WHERE id='health'),
					(SELECT to_jsonb(s) FROM extension_storage_spaces s WHERE id=$1),
					(SELECT to_jsonb(r) FROM extension_retained_settings r WHERE storage_id='health'),
					(SELECT to_jsonb(h) FROM extension_record_heads h WHERE space_id=$1),
					(SELECT to_jsonb(r) FROM extension_records r WHERE space_id=$1))::text`, f.target.SpaceID).Scan(&state); err != nil {
					t.Fatal(err)
				}
				return state
			}
			before := snapshot()
			moved := false
			move := func(string) error { moved = true; return nil }
			var err error
			switch action {
			case "uninstall":
				err = d.DeleteExtensionRecordRetainingData(ctx, row, false)
			case "purge one":
				_, err = d.PurgeRetainedSpace(ctx, extension.StorageScope{Owner: true, PublicID: row.ID, InstalledAt: row.InstalledAt}, f.target.SpaceID, move)
			case "purge all":
				_, err = d.PurgeExtensionRetention(ctx, row.ID, nil, move)
			}
			if !errors.Is(err, extension.ErrClaimedStorage) || moved || before != snapshot() {
				t.Fatalf("claimed storage was not protected: error=%v, moved=%v", err, moved)
			}
		})
	}
}

type restoreFixture struct {
	*healthMigrationFixture
	owner extension.StorageScope
	empty string
}

func newClaimedRestore(t *testing.T) restoreFixture {
	t.Helper()
	f := newHealthMigrationFixture(t)
	ctx, d := f.ctx, f.db
	f.freeze(t)
	claimed, err := d.ClaimHealthAuthority(ctx, HealthAuthorityClaim{
		ExpectedEpoch: f.epoch,
		Target:        HealthAuthorityTarget{Extension: "health", StorageKey: "health", SpaceID: f.target.SpaceID, InstallationGeneration: f.target.InstallationGeneration},
		Evidence:      HealthAuthorityEvidence{Source: "owner-confirmed-migration", PackageVersion: f.target.PackageVersion, PackageDigest: f.target.PackageDigest, AuthorizationDigest: hex.EncodeToString(f.target.GrantDigest[:])},
	})
	if err != nil {
		t.Fatal(err)
	}
	row := extension.Record{ID: "health", Version: f.target.PackageVersion, Source: extension.SourceInstalled, InstalledAt: f.target.InstalledAt,
		Origin: "market:official/health", MarketKey: "fixture", Manifest: json.RawMessage(`{"id":"health"}`), Granted: extension.Permissions{Storage: f.grants}, Enabled: true}
	if _, err := d.pool.Exec(ctx, `UPDATE extension_storage_spaces SET state=$2 WHERE id=$1`, f.target.SpaceID, []byte(fixtureInitial())); err != nil {
		t.Fatal(err)
	}
	putHealthHistoryRecord(t, d, f.target.SpaceID, healthRecordEntries, "kept", 7, map[string]any{"id": "kept", "kind": "water", "amount_tenths": 10})
	if err := d.DeleteExtensionRecordRetainingData(ctx, row, true); err != nil {
		t.Fatal(err)
	}
	row.Version, row.PackageDigest, row.GrantedDigest = "0.1.1", "fixture-new", "fixture-grants"
	row.NewInstallation = true
	row.InstalledAt = f.target.InstalledAt.Add(time.Second)
	row.UpdatedAt = row.InstalledAt
	if err := d.PrepareExtensionReinstall(ctx, &row); err != nil {
		t.Fatal(err)
	}
	if err := d.PutExtension(ctx, row); err != nil {
		t.Fatal(err)
	}
	scope := extension.StorageScope{PublicID: row.ID, Plugin: row.ID, Granted: f.grants, InstalledAt: row.InstalledAt, UpdatedAt: row.UpdatedAt, Run: "reinstalled", Start: true}
	if _, err := d.ExtensionStorage(ctx, scope, fixtureInitial(), fixtureStorageUpdate("read")); err != nil {
		t.Fatal(err)
	}
	empty, ok, err := d.ExtensionStorageSpaceID(ctx, row.ID, row.InstalledAt)
	if err != nil || !ok {
		t.Fatal("missing startup space", err)
	}
	scope.Start, scope.Owner = false, true
	scope.AuthorizeRestore(claimed.Epoch, f.target.InstallationGeneration, row, "owner")
	return restoreFixture{f, scope, empty}
}

func (f restoreFixture) restore() error {
	return f.db.RestoreExtensionStorage(f.ctx, f.owner, f.target.SpaceID, "restore", "fingerprint", fixtureInitial(), fixtureStorageUpdate("read"))
}

func (f restoreFixture) snapshot(t *testing.T) string {
	t.Helper()
	var result string
	if err := f.db.pool.QueryRow(f.ctx, `SELECT jsonb_build_array(
		(SELECT to_jsonb(a) FROM health_authority a),
		(SELECT jsonb_agg(s ORDER BY id) FROM extension_storage_spaces s WHERE extension_key='health'),
		(SELECT jsonb_agg(r ORDER BY space_id) FROM extension_records r),
		(SELECT jsonb_agg(h ORDER BY space_id) FROM extension_record_heads h),
		(SELECT jsonb_agg(b) FROM extension_record_batches b),
		(SELECT jsonb_agg(i) FROM extension_import_sources i),
		(SELECT jsonb_agg(s) FROM extension_retained_secrets s),
		(SELECT jsonb_agg(s) FROM extension_secrets s),
		(SELECT jsonb_agg(a) FROM plugin_audit a))::text`).Scan(&result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestStorageRestoreClaimRollsBackEveryWrite(t *testing.T) {
	f := newClaimedRestore(t)
	if _, err := f.db.pool.Exec(f.ctx, `INSERT INTO extension_retained_secrets (space_id,plugin,key_name,sealed,updated_at)
		VALUES ($1,'health','fixture','opaque',now())`, f.target.SpaceID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.pool.Exec(f.ctx, `CREATE FUNCTION fail_restore() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'injected restore failure'; END $$`); err != nil {
		t.Fatal(err)
	}
	before := f.snapshot(t)
	for _, step := range []string{"DELETE ON extension_storage_spaces", "UPDATE ON extension_import_sources", "UPDATE ON extension_storage_spaces",
		"DELETE ON extension_record_batches", "DELETE ON extension_retained_secrets", "INSERT ON extension_secrets", "UPDATE ON health_authority", "INSERT ON plugin_audit"} {
		t.Run(step, func(t *testing.T) {
			if _, err := f.db.pool.Exec(f.ctx, `CREATE TRIGGER stop_restore AFTER `+step+` FOR EACH STATEMENT EXECUTE FUNCTION fail_restore()`); err != nil {
				t.Fatal(err)
			}
			defer func() {
				_, table, _ := strings.Cut(step, " ON ")
				if _, err := f.db.pool.Exec(f.ctx, "DROP TRIGGER stop_restore ON "+table); err != nil {
					t.Fatal(err)
				}
			}()
			if err := f.restore(); err == nil || !strings.Contains(err.Error(), "injected restore failure") {
				t.Fatalf("did not reach failure: %v", err)
			}
			if before != f.snapshot(t) {
				t.Fatal("failed restore changed durable state")
			}
		})
	}
	if err := f.restore(); err != nil {
		t.Fatal(err)
	}
	ledger, err := ReadMigrationLedger(f.ctx, f.db)
	if err != nil || !healthAuthorityClaimed(ledger) {
		t.Fatal("lost the claimed generation receipt", err)
	}
	old := CompatibilityPolicy{Track: ManagerMigrationTrack(), Read: GenerationRange{Min: 1, Max: 1}, Write: GenerationRange{Min: 1, Max: 1}}
	if err := ledger.RequireWritableAt(old, ledger.Generation(ManagerMigrationTrack())); !errors.Is(err, ErrUnsupportedGeneration) {
		t.Fatal("allowed a pre-claim writer", err)
	}
	history := openHealthHistory(t, f.db)
	if rows, err := history.HealthIntakeChanges(f.ctx, 0, 10); err != nil || len(rows) != 1 || rows[0].ID != "kept" || rows[0].Seq != 7 {
		t.Fatal("restored history missing", err)
	}
}

func TestStorageRestoreClaimRejectsMismatches(t *testing.T) {
	for _, tc := range []struct{ name, sql string }{
		{"missing", "DELETE FROM extension_record_heads; DELETE FROM extension_storage_spaces WHERE retained"},
		{"missing reconnect trigger", `ALTER TABLE health_authority DISABLE TRIGGER health_reconnect_installation`},
		{"state", `UPDATE extension_storage_spaces SET state='{"value":"mine"}' WHERE NOT retained AND plugin='health'`},
		{"records", `INSERT INTO extension_record_heads(space_id,collection,high_seq) SELECT id,'entries',1 FROM extension_storage_spaces WHERE plugin='health'`},
		{"secret", `INSERT INTO extension_secrets(plugin,key_name,space_id,sealed) SELECT plugin,'test',id,'fixture' FROM extension_storage_spaces WHERE plugin='health'`},
		{"changed installation grants", `UPDATE plugins SET granted='{}'`},
		{"provenance", `UPDATE plugins SET market_key='untrusted'`},
		{"package", `UPDATE plugins SET package_digest='different'`},
		{"remote", `UPDATE plugins SET remote='{}'`},
		{"stale epoch", ""}, {"stale target", ""}, {"lost lease", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newClaimedRestore(t)
			switch tc.name {
			case "stale epoch":
				f.owner.RestoreClaim.Epoch++
			case "stale target":
				f.owner.RestoreClaim.PreviousGeneration++
			case "lost lease":
				f.db.SetWriterLease(nil)
			default:
				if _, err := f.db.pool.Exec(f.ctx, tc.sql); err != nil {
					t.Fatal(err)
				}
			}
			before := f.snapshot(t)
			if err := f.restore(); err == nil || before != f.snapshot(t) {
				t.Fatal("unsafe restore accepted or changed data")
			}
		})
	}
}

func TestStorageRestoreClaimEarlierRestore(t *testing.T) {
	f := newClaimedRestore(t)
	// Reproduce the metadata left by a successful restore on an older manager.
	if _, err := f.db.pool.Exec(f.ctx, `DELETE FROM extension_storage_spaces WHERE id=$1`, f.empty); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.pool.Exec(f.ctx, `UPDATE extension_storage_spaces SET plugin='health',installed_at=$1,retained=false,
		retired_at=NULL,retained_installed_at=NULL,restore_request='earlier',restore_fingerprint='earlier'
		WHERE id=$2`, f.owner.InstalledAt, f.target.SpaceID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.pool.Exec(f.ctx, `UPDATE health_authority SET installation_generation=$1`, f.owner.InstalledAt.UnixMicro()); err == nil {
		t.Fatal("direct generation edit bypassed the guard")
	}
	if _, err := f.db.pool.Exec(f.ctx, `UPDATE health_authority SET target_space_id='another'`); err == nil {
		t.Fatal("claimed identity was replaceable")
	}
	storageSnapshot := func() string {
		var snapshot string
		if err := f.db.pool.QueryRow(f.ctx, `SELECT jsonb_build_array(
			(SELECT to_jsonb(s) FROM extension_storage_spaces s WHERE id=$1),
			(SELECT to_jsonb(r) FROM extension_records r WHERE space_id=$1),
			(SELECT to_jsonb(h) FROM extension_record_heads h WHERE space_id=$1))::text`, f.target.SpaceID).Scan(&snapshot); err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	before := storageSnapshot()
	if err := f.restore(); err != nil {
		t.Fatal(err)
	}
	a, err := f.db.HealthAuthoritySnapshot(f.ctx)
	if err != nil || a.Target.InstallationGeneration != f.owner.InstalledAt.UnixMicro() {
		t.Fatal("earlier restore was not reconnected", err)
	}
	if before != storageSnapshot() {
		t.Fatal("earlier restore changed storage or the previous receipt")
	}
}

func TestStorageRestoreClaimConcurrentPurge(t *testing.T) {
	f := newClaimedRestore(t)
	ready := make(chan struct{})
	restores := make(chan error, 2)
	purge := make(chan error, 1)
	for range 2 {
		go func() { <-ready; restores <- f.restore() }()
	}
	go func() {
		<-ready
		scope := extension.StorageScope{Owner: true, PublicID: f.owner.PublicID, InstalledAt: f.target.InstalledAt}
		_, err := f.db.PurgeRetainedSpace(f.ctx, scope, f.target.SpaceID, nil)
		purge <- err
	}()
	close(ready)
	first, second, deleted := <-restores, <-restores, <-purge
	if first != nil {
		first, second = second, first
	}
	if first != nil || !errors.Is(second, ErrHealthAuthorityConflict) || (!errors.Is(deleted, extension.ErrClaimedStorage) && !errors.Is(deleted, extension.ErrStorageScope)) {
		t.Fatalf("restore=%v, stale=%v, purge=%v", first, second, deleted)
	}
	var ok bool
	if err := f.db.pool.QueryRow(f.ctx, `SELECT (SELECT count(*) FROM plugin_audit WHERE action='claim_reconnected')=1 AND
		EXISTS(SELECT FROM extension_records r JOIN extension_storage_spaces s ON s.id=r.space_id
			WHERE s.id=$1 AND s.plugin='health' AND r.record_key='kept' AND r.seq=7)`, f.target.SpaceID).Scan(&ok); err != nil || !ok {
		t.Fatal("lost records or duplicate audit", err)
	}
}

// The model retains the original space independently of the currently installed package.
// Only the owner can move the pin to a later generation.
func TestHealthReconnectInterleavings(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		f := newClaimedRestore(t)
		d, ctx := f.db, f.ctx
		defer d.Close()
		original := f.target.SpaceID
		epoch := f.owner.RestoreClaim.Epoch
		row := f.owner.RestoreClaim.Package
		generation := f.target.InstallationGeneration
		active := f.empty
		var pending restoreFixture
		var audits []int64
		var occupied []string
		check := func(err error) {
			if err != nil {
				rt.Fatal(err)
			}
		}
		for step := 0; step < 16; step++ {
			ops := []string{"reinstall", "purge one", "purge all"}
			if active != "" {
				ops = []string{"keep", "upgrade", "reconnect"}
				if pending.owner.RestoreClaim != nil {
					ops = append(ops, "stale")
				}
				if active == original {
					ops = append(ops, "delete")
				} else {
					ops = append(ops, "purge one")
					if !slices.Contains(occupied, active) {
						ops = append(ops, "write")
					}
				}
			}
			op := rapid.SampledFrom(ops).Draw(rt, "action")
			switch op {
			case "keep":
				check(d.DeleteExtensionRecordRetainingData(ctx, row, true))
				active = ""
			case "delete":
				if err := d.DeleteExtensionRecordRetainingData(ctx, row, false); !errors.Is(err, extension.ErrClaimedStorage) {
					rt.Fatalf("delete: %v", err)
				}
			case "purge one", "purge all":
				var err error
				if op == "purge one" {
					_, err = d.PurgeRetainedSpace(ctx, extension.StorageScope{Owner: true, PublicID: row.ID, InstalledAt: time.UnixMicro(generation)}, original, nil)
				} else {
					_, err = d.PurgeExtensionRetention(ctx, row.ID, nil, nil)
				}
				if !errors.Is(err, extension.ErrClaimedStorage) {
					rt.Fatalf("%s: %v", op, err)
				}
			case "reinstall":
				row.NewInstallation = true
				row.InstalledAt = row.UpdatedAt.Add(time.Second)
				row.UpdatedAt = row.InstalledAt
				check(d.PrepareExtensionReinstall(ctx, &row))
				check(d.PutExtension(ctx, row))
				f.owner.InstalledAt, f.owner.UpdatedAt = row.InstalledAt, row.UpdatedAt
				scope := f.owner
				scope.Owner, scope.Start, scope.RestoreClaim = false, true, nil
				_, err := d.ExtensionStorage(ctx, scope, fixtureInitial(), fixtureStorageUpdate("read"))
				check(err)
				var found bool
				active, found, err = d.ExtensionStorageSpaceID(ctx, row.ID, row.InstalledAt)
				check(err)
				if !found || active == original {
					rt.Fatal("reinstallation reused the claimed space")
				}
			case "upgrade":
				row.NewInstallation = false
				row.ExpectedRetention = time.Time{}
				row.UpdatedAt = row.UpdatedAt.Add(time.Second)
				f.owner.UpdatedAt = row.UpdatedAt
				row.Version = fmt.Sprintf("0.1.%d", step+2)
				row.PackageDigest = "package-" + row.Version
				check(d.PutExtension(ctx, row))
				if active == original {
					check(d.RefreshHealthAuthorityPackageEvidence(ctx, epoch, HealthAuthorityTarget{Extension: row.ID, StorageKey: row.ID, SpaceID: original, InstallationGeneration: generation}, row.Version, row.PackageDigest, "owner"))
				}
			case "write":
				putHealthHistoryRecord(t, d, active, healthRecordEntries, "new", 3, "new")
				occupied = append(occupied, active)
			case "stale":
				// Another request authorized before the last successful transaction still has its old pin.
				if err := pending.restore(); err == nil {
					rt.Fatal("accepted a stale installation generation")
				}
			case "reconnect":
				f.owner.AuthorizeRestore(epoch, generation, row, "owner")
				err := f.restore()
				if slices.Contains(occupied, active) {
					if !errors.Is(err, extension.ErrStorageOccupied) {
						rt.Fatalf("occupied: %v", err)
					}
				} else {
					check(err)
					if active != original {
						pending = f
						generation = row.InstalledAt.UnixMicro()
						active = original
						audits = append(audits, generation)
					}
				}
			}
			a, err := d.HealthAuthoritySnapshot(ctx)
			check(err)
			if a.State != HealthAuthorityClaimed || a.Epoch != epoch || a.Target.SpaceID != original || a.Target.InstallationGeneration != generation {
				rt.Fatal("authority no longer pins the expected installation")
			}
			var intact bool
			var got []int64
			check(d.pool.QueryRow(ctx, `SELECT
				EXISTS (SELECT FROM extension_storage_spaces s
				JOIN extension_records r ON s.id=r.space_id JOIN extension_record_heads h USING(space_id,collection)
				WHERE s.id=$1 AND s.retained=$2 AND (s.retained OR (s.plugin='health' AND s.installed_at=$5))
				AND r.collection='entries' AND r.record_key='kept' AND r.seq=7 AND h.high_seq=7
				AND convert_from(r.value_bytes,'UTF8')::jsonb='{"id":"kept","kind":"water","amount_tenths":10}'::jsonb)
				AND (SELECT count(*) FROM extension_records WHERE space_id=ANY($3) AND record_key='new' AND seq=3
				AND convert_from(value_bytes,'UTF8')='"new"')=$4,
				ARRAY(SELECT (detail->>'to_generation')::bigint FROM plugin_audit WHERE action='claim_reconnected' ORDER BY 1)`,
				original, active != original, occupied, len(occupied), row.InstalledAt).Scan(&intact, &got))
			if !intact || !slices.Equal(got, audits) {
				rt.Fatalf("%s: records intact=%v, audited %v, want %v", op, intact, got, audits)
			}
		}
	})
}
