package db

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
)

// TestRetainedSlotExistsRealPostgres exercises the real SQL behind
// DB.RetainedSlotExists against the actual extension_retained_settings schema
// (columns storage_id / extension_key). The in-memory retention double used by
// the extension package cannot prove the column names or the OR predicate, so
// this test runs only with a real Postgres (it skips without
// PERSONA_TEST_DATABASE_URL, like the rest of the package).
func TestRetainedSlotExistsRealPostgres(t *testing.T) {
	d := open(t)
	ctx := t.Context()

	// Use deliberately distinct values: storage_id is the opaque slot while
	// extension_key is the logical extension identity, and the query must match
	// a retained row by either column.
	const storageID = "retained-slot-storage-probe"
	const extensionKey = "retained-slot-extension-probe"

	// 1. No retained slot yet: neither identity hits.
	if ok, err := d.RetainedSlotExists(ctx, storageID); err != nil || ok {
		t.Fatalf("empty table: RetainedSlotExists(storage=%q) = %v, %v; want false, nil", storageID, ok, err)
	}
	if ok, err := d.RetainedSlotExists(ctx, extensionKey); err != nil || ok {
		t.Fatalf("empty table: RetainedSlotExists(key=%q) = %v, %v; want false, nil", extensionKey, ok, err)
	}

	// 2. A retained generation exists (the same row shape the uninstall hook
	// inserts). It must be found by storage_id and by extension_key.
	installedAt := time.Now().UTC()
	if _, err := d.pool.Exec(ctx, `INSERT INTO extension_retained_settings
		(storage_id, extension_key, installed_at, provider, version, config)
		VALUES ($1, $2, $3, $4, $5, '{}'::jsonb)`,
		storageID, extensionKey, installedAt, "fixture-provider", "1.0.0"); err != nil {
		t.Fatalf("insert retained settings: %v", err)
	}
	if ok, err := d.RetainedSlotExists(ctx, storageID); err != nil || !ok {
		t.Fatalf("after retain: RetainedSlotExists(storage=%q) = %v, %v; want true, nil", storageID, ok, err)
	}
	if ok, err := d.RetainedSlotExists(ctx, extensionKey); err != nil || !ok {
		t.Fatalf("after retain: RetainedSlotExists(key=%q) = %v, %v; want true, nil", extensionKey, ok, err)
	}
	if ok, err := d.RetainedSlotExists(ctx, "unrelated-slot"); err != nil || ok {
		t.Fatalf("unrelated identity: RetainedSlotExists = %v, %v; want false, nil", ok, err)
	}

	// 3. Retained data is cleaned up: the slot is no longer reported.
	if _, err := d.pool.Exec(ctx, `DELETE FROM extension_retained_settings WHERE storage_id = $1 AND extension_key = $2`,
		storageID, extensionKey); err != nil {
		t.Fatalf("delete retained settings: %v", err)
	}
	if ok, err := d.RetainedSlotExists(ctx, storageID); err != nil || ok {
		t.Fatalf("after cleanup: RetainedSlotExists(storage=%q) = %v, %v; want false, nil", storageID, ok, err)
	}
	if ok, err := d.RetainedSlotExists(ctx, extensionKey); err != nil || ok {
		t.Fatalf("after cleanup: RetainedSlotExists(key=%q) = %v, %v; want false, nil", extensionKey, ok, err)
	}
}

// TestRetainedSlotExistsFindsUninstalledRetentionRealPostgres proves the
// production uninstall-with-retention hook (not a hand-written INSERT) leaves a
// row that RetainedSlotExists can see, and that removing the retained row
// clears the verdict.
func TestRetainedSlotExistsFindsUninstalledRetentionRealPostgres(t *testing.T) {
	d := open(t)
	ctx := t.Context()

	const id = "retained-slot-uninstall-probe"
	row, _ := storageFixture(t, d, id)
	cleanupStorageFixture(t, d, id)

	if ok, err := d.RetainedSlotExists(ctx, row.StorageKey()); err != nil || ok {
		t.Fatalf("before uninstall: RetainedSlotExists(%q) = %v, %v; want false, nil", row.StorageKey(), ok, err)
	}

	if err := d.DeleteExtensionRecordRetainingData(ctx, row, true); err != nil {
		t.Fatalf("uninstall retaining data: %v", err)
	}
	if ok, err := d.RetainedSlotExists(ctx, row.StorageKey()); err != nil || !ok {
		t.Fatalf("after uninstall-retain: RetainedSlotExists(storage key %q) = %v, %v; want true, nil",
			row.StorageKey(), ok, err)
	}
	if ok, err := d.RetainedSlotExists(ctx, row.ID); err != nil || !ok {
		t.Fatalf("after uninstall-retain: RetainedSlotExists(id %q) = %v, %v; want true, nil", row.ID, ok, err)
	}

	// The owner purge path removes the retained settings row; mirror its DELETE
	// and confirm the collision verdict clears.
	if _, err := d.pool.Exec(ctx, `DELETE FROM extension_retained_settings WHERE extension_key = $1`, row.ID); err != nil {
		t.Fatalf("purge retained settings: %v", err)
	}
	if ok, err := d.RetainedSlotExists(ctx, row.StorageKey()); err != nil || ok {
		t.Fatalf("after purge: RetainedSlotExists(%q) = %v, %v; want false, nil", row.StorageKey(), ok, err)
	}
}

// ExtensionNodeSlots over an installation's whole life: what its data on computers continues from changes only when
// the data does.
func TestExtensionNodeSlotsRealPostgres(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	const id = "node-slots-probe"
	stay := func(string) error { return nil }
	want := func(when string, installed, retained *ExtensionNodeData) {
		t.Helper()
		slots, err := d.ExtensionNodeSlots(ctx)
		if err != nil {
			t.Fatal(err)
		}
		same := func(got, want *ExtensionNodeData) bool {
			return (got == nil) == (want == nil) && (got == nil || got.InstalledAt.Equal(want.InstalledAt) && got.Since.Equal(want.Since))
		}
		if got := slots[id]; !same(got.Installed, installed) || !same(got.Retained, retained) {
			t.Fatalf("%s: installed %+v, retained %+v; want %+v, %+v", when, got.Installed, got.Retained, installed, retained)
		}
	}
	cleanupStorageFixture(t, d, id)
	at := time.Now().UTC().Truncate(time.Microsecond)
	install := func() extension.Record {
		t.Helper()
		at = at.Add(time.Minute)
		row, _ := StorageFixtureAt(t, d, id, at)
		return row
	}
	uninstall := func(row extension.Record, keep bool) {
		t.Helper()
		if err := d.DeleteExtensionRecordRetainingData(ctx, row, keep); err != nil {
			t.Fatal(err)
		}
	}
	first := install()
	start := first.InstalledAt
	want("installed", &ExtensionNodeData{start, start}, nil)
	row := first
	for range 3 { // however often it comes back
		uninstall(row, true)
		want("kept", nil, &ExtensionNodeData{row.InstalledAt, start})
		row = install()
		want("taken back", &ExtensionNodeData{row.InstalledAt, start}, nil)
	}
	changed := row
	changed.NewInstallation, changed.ExpectedRetention = false, time.Time{}
	changed.Enabled, changed.Version, changed.UpdatedAt = false, "1.1.0", at.Add(time.Second)
	if err := d.PutExtension(ctx, changed); err != nil {
		t.Fatal(err)
	}
	want("upgraded and switched off", &ExtensionNodeData{row.InstalledAt, start}, nil)

	uninstall(changed, false)
	want("removed with the uninstall", nil, nil)
	row = install()
	want("installed after a removal", &ExtensionNodeData{at, at}, nil)

	uninstall(row, true)
	discarding := row
	at = at.Add(time.Minute)
	discarding.InstalledAt, discarding.UpdatedAt, discarding.NewInstallation = at, at, true
	if _, err := d.PurgeExtensionRetention(ctx, id, []extension.Record{discarding}, stay); err != nil {
		t.Fatal(err)
	}
	want("installed over discarded data", &ExtensionNodeData{at, at}, nil)

	// An older manager's statements leave the column out, on both sides of an uninstall.
	if _, err := d.pool.Exec(ctx, `UPDATE plugins SET node_data_since=NULL WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	older := at
	want("installed by an older manager", &ExtensionNodeData{InstalledAt: older}, nil)
	uninstall(discarding, true)
	want("kept, from an older manager", nil, &ExtensionNodeData{InstalledAt: older})
	install()
	want("taken back from an older manager", &ExtensionNodeData{at, older}, nil)
}
