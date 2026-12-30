package db

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
)

// An undo deletes records, so it needs every proof that they are this migration's own. Without one of them it is refused
// and deletes nothing.
func TestHealthMigrationUndoNeedsEveryProof(t *testing.T) {
	const migrationID, earlierID = "health-migration-undo-0002", "health-migration-undo-0001"
	batch := `INSERT INTO extension_record_batches(space_id,installed_at,request_id,runtime,updated_at,grant_digest,fingerprint,part_count,op_count,
		total_bytes,next_part,part_hashes,expires_at,state,result) VALUES($1,now(),'request','run',now(),decode(repeat('00',32),'hex'),decode(repeat('00',32),'hex'),1,1,1,`
	type attempt struct {
		id    string
		epoch int64
	}
	for name, spoil := range map[string]func(t *testing.T, f *healthMigrationFixture, exec func(string, ...any), undo *attempt){
		"a record of someone else": func(_ *testing.T, _ *healthMigrationFixture, exec func(string, ...any), _ *attempt) {
			exec(`INSERT INTO extension_records(space_id,collection,record_key,sort_key,seq,value_bytes) VALUES($1,'state','other','',99,'{}')`, testHealthMigrationSpace)
		},
		"a changed record": func(_ *testing.T, _ *healthMigrationFixture, exec func(string, ...any), _ *attempt) {
			exec(`UPDATE extension_records SET value_bytes='{}' WHERE space_id=$1`, testHealthMigrationSpace)
		},
		"a record that was not counted": func(_ *testing.T, _ *healthMigrationFixture, exec func(string, ...any), _ *attempt) {
			exec(`UPDATE health_migration_runs SET record_count=record_count+1 WHERE migration_id=$1`, migrationID)
		},
		"an ordinary write": func(_ *testing.T, _ *healthMigrationFixture, exec func(string, ...any), _ *attempt) {
			exec(batch+`1,decode(repeat('00',32),'hex'),now()+interval '1 hour','committed','{}')`, testHealthMigrationSpace)
		},
		"an ordinary write in progress": func(_ *testing.T, _ *healthMigrationFixture, exec func(string, ...any), _ *attempt) {
			exec(batch+`0,'',now()+interval '1 hour','staging',NULL)`, testHealthMigrationSpace)
		},
		"a reinstalled extension": func(t *testing.T, f *healthMigrationFixture, exec func(string, ...any), _ *attempt) {
			row := extension.Record{ID: "health", Version: "0.1.0", InstalledAt: f.target.InstalledAt, Source: extension.SourceInstalled}
			if err := f.db.DeleteExtensionRecordRetainingData(f.ctx, row, true); err != nil {
				t.Fatal(err)
			}
			at := f.target.InstalledAt.Add(time.Minute)
			exec(`INSERT INTO plugins(id,source,version,manifest,granted,enabled,public_id,package_digest,installed_at,updated_at)
				VALUES('health','installed','0.1.0','{}','{}',true,'health','sha256:test-package',$1,$1)`, at)
			exec(`INSERT INTO extension_storage_spaces(id,plugin,extension_key,installed_at,state) VALUES('health-reinstalled-space-0001','health','health',$1,'{}')`, at)
			exec(`INSERT INTO extension_record_heads(space_id,collection,high_seq,row_count,used_bytes) VALUES('health-reinstalled-space-0001','state',1,1,3)`)
			exec(`INSERT INTO extension_records(space_id,collection,record_key,sort_key,seq,value_bytes) VALUES('health-reinstalled-space-0001','state','k','',1,'{}')`)
		},
		"a space of another installation": func(_ *testing.T, _ *healthMigrationFixture, exec func(string, ...any), _ *attempt) {
			exec(`UPDATE extension_storage_spaces SET installed_at=installed_at+interval '1 second' WHERE id=$1`, testHealthMigrationSpace)
		},
		"a space of another extension": func(_ *testing.T, f *healthMigrationFixture, exec func(string, ...any), _ *attempt) {
			exec(`INSERT INTO plugins(id,source,version,manifest,granted,enabled,installed_at,updated_at) VALUES('other','installed','1','{}','{}',true,$1,$1)`, f.target.InstalledAt)
			exec(`UPDATE extension_storage_spaces SET plugin='other' WHERE id=$1`, testHealthMigrationSpace)
		},
		"a retained space": func(_ *testing.T, _ *healthMigrationFixture, exec func(string, ...any), _ *attempt) {
			exec(`UPDATE extension_storage_spaces SET retained=true WHERE id=$1`, testHealthMigrationSpace)
		},
		"another runtime": func(_ *testing.T, _ *healthMigrationFixture, exec func(string, ...any), _ *attempt) {
			exec(`UPDATE extension_storage_spaces SET runtime='other' WHERE id=$1`, testHealthMigrationSpace)
		},
		"another epoch": func(_ *testing.T, _ *healthMigrationFixture, _ func(string, ...any), undo *attempt) { undo.epoch++ },
		"an earlier id": func(_ *testing.T, _ *healthMigrationFixture, _ func(string, ...any), undo *attempt) {
			undo.id = earlierID
		},
		"an unknown id": func(_ *testing.T, _ *healthMigrationFixture, _ func(string, ...any), undo *attempt) {
			undo.id = "health-migration-undo-0003"
		},
		"an earlier id before the import": func(_ *testing.T, _ *healthMigrationFixture, exec func(string, ...any), undo *attempt) {
			exec(`DELETE FROM extension_record_heads WHERE space_id=$1`, testHealthMigrationSpace)
			exec(`UPDATE health_migration_runs SET record_count=0, target_digest=NULL WHERE migration_id=$1`, migrationID)
			undo.id = earlierID
		},
		"a later freeze": func(_ *testing.T, _ *healthMigrationFixture, exec func(string, ...any), _ *attempt) {
			exec(`UPDATE health_authority SET state='LEGACY', epoch=epoch+1 WHERE singleton=1`)
			exec(`UPDATE health_authority SET state='FROZEN', epoch=epoch+1 WHERE singleton=1`)
		},
		"a lost lease": func(t *testing.T, f *healthMigrationFixture, _ func(string, ...any), _ *attempt) {
			if _, err := f.db.TakeoverManagerWriterLease(f.ctx, "another-manager", time.Minute); err != nil {
				t.Fatal(err)
			}
		},
		"a claimed owner": func(_ *testing.T, _ *healthMigrationFixture, exec func(string, ...any), _ *attempt) {
			exec(`UPDATE health_authority SET state='CLAIMED', epoch=epoch+1 WHERE singleton=1`)
		},
		"a claimed run": func(_ *testing.T, _ *healthMigrationFixture, exec func(string, ...any), _ *attempt) {
			exec(`UPDATE health_migration_runs SET phase='CLAIMED' WHERE migration_id=$1`, migrationID)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newHealthMigrationFixture(t)
			f.freeze(t)
			f.begin(t, earlierID)
			if _, err := f.db.AbortHealthMigration(f.ctx, earlierID, f.epoch); err != nil {
				t.Fatal(err)
			}
			f.epoch++
			f.freeze(t)
			f.begin(t, migrationID)
			f.bindSourceAndConversion(t, migrationID)
			if _, err := f.db.SeedHealthMigrationBatch(f.ctx, HealthMigrationSeedBatch{MigrationID: migrationID, Epoch: f.epoch, Domain: "intake",
				SourceRows: 1, Ops: []HealthMigrationSeedOp{testStateOp()}}); err != nil {
				t.Fatal(err)
			}
			undo := attempt{migrationID, f.epoch}
			spoil(t, f, func(sql string, args ...any) {
				t.Helper()
				if _, err := f.db.pool.Exec(f.ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}, &undo)
			state := func() (out struct {
				records, heads, batches int
				authority               string
			}) {
				if err := f.db.pool.QueryRow(f.ctx, `SELECT (SELECT count(*) FROM extension_records), (SELECT count(*) FROM extension_record_heads),
					(SELECT count(*) FROM extension_record_batches), (SELECT state||epoch FROM health_authority)`).Scan(&out.records, &out.heads, &out.batches, &out.authority); err != nil {
					t.Fatal(err)
				}
				return out
			}
			before := state()
			if manifest, err := f.db.AbortHealthMigration(f.ctx, undo.id, undo.epoch); err == nil {
				t.Fatalf("undone: %+v", manifest)
			}
			if after := state(); after != before {
				t.Fatalf("a refused undo changed %+v to %+v", before, after)
			}
		})
	}
}
