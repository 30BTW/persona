package backup

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/managerconf"
)

func TestControlledBackupSaveBlocksEnabledSubscription(t *testing.T) {
	if err := CheckControlledClients(); err != nil {
		skip(t, "controlled backup needs local pg_dump, pg_restore and psql")
	}
	it := newPostgresIntegration(t)
	it.exec(t, it.hub, `CREATE SUBSCRIPTION backup_fixture CONNECTION 'host=127.0.0.1 port=1 connect_timeout=1'
		PUBLICATION backup_fixture WITH (connect = false, slot_name = 'backup_fixture')`)
	t.Cleanup(func() {
		it.exec(t, it.hub, `ALTER SUBSCRIPTION backup_fixture DISABLE`)
		it.exec(t, it.hub, `ALTER SUBSCRIPTION backup_fixture SET (slot_name = NONE)`)
		it.exec(t, it.hub, `DROP SUBSCRIPTION backup_fixture`)
	})
	it.exec(t, it.hub, `ALTER SUBSCRIPTION backup_fixture ENABLE`)
	root := filepath.Join(t.TempDir(), "backups")
	stale := filepath.Join(root, ".partial-abandoned")
	writeFixtureFile(t, filepath.Join(stale, "db-1.dump"), []byte("incomplete dump"))
	unlock, err := managerconf.LockDir(root)
	if err != nil {
		fatal(t, err)
	}
	defer unlock()
	destination := filepath.Join(root, "snapshot-fixture")
	archive := NewControlledBackup(filepath.Dir(root), "previous", "candidate", nil, "")
	err = archive.Save(it.ctx, destination, nil, []ControlledDatabase{NewControlledDatabase(it.hub, "", 1, 2)}, nil)
	if err == nil || !strings.Contains(err.Error(), "Pause the subscriptions") {
		fatalf(t, "controlled backup must explain why the subscription blocks backup: %v", err)
	}
	for _, path := range []string{stale, destination} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			fatalf(t, "unexpected backup path %s after refusal: %v", filepath.Base(path), err)
		}
	}
}

func TestControlledBackupRotationKeepsThreeCompleteSnapshots(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for _, name := range []string{"snapshot-01", "snapshot-02", "snapshot-03", "snapshot-04", ".partial-owned", "unrelated"} {
		path := filepath.Join(root, name)
		if err := os.Mkdir(path, 0o700); err != nil {
			fatal(t, err)
		}
		if name != ".partial-owned" {
			if err := os.WriteFile(filepath.Join(path, manifestPath), []byte("{}"), 0o600); err != nil {
				fatal(t, err)
			}
		}
	}
	if err := RotateControlledBackups(root, ""); err != nil {
		fatal(t, err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		fatal(t, err)
	}
	var got []string
	for _, entry := range entries {
		got = append(got, entry.Name())
	}
	want := []string{".partial-owned", "snapshot-02", "snapshot-03", "snapshot-04", "unrelated"}
	if !reflect.DeepEqual(got, want) {
		fatalf(t, "remaining backups: %v, want %v", got, want)
	}
}

func TestControlledBackupRotationProtectsActiveSnapshotAfterClockRollback(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	active := filepath.Join(root, "snapshot-01")
	writeFixtureFile(t, filepath.Join(active, manifestPath), []byte("{}"))
	for _, name := range []string{"snapshot-04", "snapshot-06", "snapshot-03", "snapshot-05", "snapshot-02"} {
		writeFixtureFile(t, filepath.Join(root, name, manifestPath), []byte("{}"))
		if err := RotateControlledBackups(root, active); err != nil {
			fatal(t, err)
		}
		if _, err := os.Stat(filepath.Join(active, manifestPath)); err != nil {
			fatalf(t, "active recovery set lost while rotating %s: %v", name, err)
		}
	}
	if err := RotateControlledBackups(root, ""); err != nil {
		fatal(t, err)
	}
	if _, err := os.Stat(active); !errors.Is(err, os.ErrNotExist) {
		fatalf(t, "retired snapshot was not rotated: %v", err)
	}
}
