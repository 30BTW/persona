package backup

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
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

func TestControlledSnapshotBindsManagerSchema(t *testing.T) {
	it := newPostgresIntegration(t)
	it.exec(t, it.manager, "CREATE SCHEMA private")
	target := it.manager
	u, err := url.Parse(target.URL)
	if err != nil {
		fatal(t, err)
	}
	q := u.Query()
	q.Set("search_path", "private")
	u.RawQuery = q.Encode()
	target.URL = u.String()
	d, err := db.Attach(it.ctx, target.URL, db.ManagerSet)
	if err != nil {
		fatal(t, err)
	}
	id, err := d.Identity(it.ctx)
	d.Close()
	if err != nil {
		fatal(t, err)
	}
	dir := t.TempDir()
	archive, err := NewManagerControlledBackup(dir, "old", "new", filepath.Join(dir, "state.json"), "")
	if err != nil {
		fatal(t, err)
	}
	save := func(target Target) error {
		return archive.Save(it.ctx, filepath.Join(dir, "backups", "snapshot-bound"), nil,
			[]ControlledDatabase{NewControlledDatabase(target, id, 1, 3)}, nil)
	}
	if err := save(it.manager); err == nil || !strings.Contains(err.Error(), "different from the verified") {
		fatalf(t, "dumped a different schema: %v", err)
	}
	if err := save(target); err != nil {
		fatal(t, err)
	}
}

// TestControlledArchiveRestoresWithUnchangedPgRestore proves both the old
// default-compressed custom archive and the explicit zstd archive restore with
// the manifest's unchanged pg_restore --create command.
func TestControlledArchiveRestoresWithUnchangedPgRestore(t *testing.T) {
	if err := CheckControlledClients(); err != nil {
		skip(t, "controlled backup needs local pg_dump, pg_restore and psql")
	}
	it := newPostgresIntegration(t)
	random := make([]byte, 6)
	if _, err := rand.Read(random); err != nil {
		fatal(t, err)
	}
	name := "pb_ctrl_restore_" + hex.EncodeToString(random)
	scratchURL, err := withDatabase(it.hubURL, name)
	if err != nil {
		fatal(t, err)
	}
	scratch := Target{Part: "hub", URL: scratchURL, Database: name}
	t.Cleanup(func() { _ = it.backend.Drop(it.ctx, it.hub, name) })

	restoreArchive := func(label string, dumpArgs ...string) {
		t.Helper()
		if err := it.backend.Drop(it.ctx, it.hub, name); err != nil {
			fatalf(t, "%s: clean scratch database: %v", label, err)
		}
		if err := it.backend.Create(it.ctx, it.hub, name); err != nil {
			fatalf(t, "%s: create scratch database: %v", label, err)
		}
		it.exec(t, scratch, `CREATE TABLE restore_marker (id int PRIMARY KEY, note text)`)
		it.exec(t, scratch, `INSERT INTO restore_marker VALUES (1, 'controlled backup')`)

		dumpPath := filepath.Join(t.TempDir(), label+".dump")
		dumpFile, err := os.OpenFile(dumpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			fatal(t, err)
		}
		dumpArgs = append([]string{"--no-password", "--format=custom"}, dumpArgs...)
		err = it.backend.runClient(it.ctx, scratch, name, nil, dumpFile, "pg_dump", dumpArgs...)
		closeErr := dumpFile.Close()
		if err != nil {
			fatalf(t, "%s: pg_dump: %v", label, err)
		}
		if closeErr != nil {
			fatal(t, closeErr)
		}

		if err := it.backend.Drop(it.ctx, it.hub, name); err != nil {
			fatalf(t, "%s: drop source before --create restore: %v", label, err)
		}
		// Same argument shape as the manifest's restore_command: connect to
		// the maintenance database and let --create recreate the archive DB.
		err = it.backend.runClient(it.ctx, it.hub, "postgres", nil, io.Discard, "pg_restore",
			"--no-password", "--create", "--exit-on-error", "--dbname=postgres", dumpPath)
		if err != nil {
			fatalf(t, "%s: pg_restore --create: %v", label, err)
		}

		conn, err := it.backend.connect(it.ctx, scratch, name)
		if err != nil {
			fatalf(t, "%s: connect restored database: %v", label, err)
		}
		var note string
		err = conn.QueryRow(it.ctx, `SELECT note FROM restore_marker WHERE id = 1`).Scan(&note)
		closeConn(it.ctx, conn)
		if err != nil || note != "controlled backup" {
			fatalf(t, "%s: restored row mismatch: %q %v", label, note, err)
		}
	}

	restoreArchive("old-default-compressed")
	restoreArchive("explicit-zstd", "--compress=zstd:1")
}

// TestControlledZstdDumpFitsDatabaseSize runs the production controlled backup
// path on a database with TOAST-compressed text and random bytea, and checks
// the zstd archive does not exceed pg_database_size.
func TestControlledZstdDumpFitsDatabaseSize(t *testing.T) {
	if err := CheckControlledClients(); err != nil {
		skip(t, "controlled backup needs local pg_dump, pg_restore and psql")
	}
	it := newPostgresIntegration(t)
	it.exec(t, it.hub, `CREATE TABLE controlled_zstd_text (id int, body text)`)
	it.exec(t, it.hub, `INSERT INTO controlled_zstd_text
		SELECT g, repeat('controlled upgrade zstd size text ', 200) FROM generate_series(1, 10000) g`)
	it.exec(t, it.hub, `CREATE TABLE controlled_zstd_bytes (id int, payload bytea)`)
	it.exec(t, it.hub, `INSERT INTO controlled_zstd_bytes
		SELECT g, decode(md5(g::text), 'hex') FROM generate_series(1, 20000) g`)

	d, err := db.Attach(it.ctx, it.hub.URL, db.HubSet)
	if err != nil {
		fatal(t, err)
	}
	identity, err := d.Identity(it.ctx)
	d.Close()
	if err != nil {
		fatal(t, err)
	}

	root := filepath.Join(t.TempDir(), "backups")
	destination := filepath.Join(root, "snapshot-zstd")
	archive := NewControlledBackup(filepath.Dir(root), "previous", "candidate", nil, "")
	if err := archive.Save(it.ctx, destination, nil,
		[]ControlledDatabase{NewControlledDatabase(it.hub, identity, 1, 2)}, nil); err != nil {
		fatal(t, err)
	}
	dumpInfo, err := os.Stat(filepath.Join(destination, "db-1.dump"))
	if err != nil {
		fatal(t, err)
	}
	var databaseSize int64
	conn, err := it.backend.connect(it.ctx, it.hub, it.hub.Database)
	if err != nil {
		fatal(t, err)
	}
	if err := conn.QueryRow(it.ctx, `SELECT pg_database_size($1)`, it.hub.Database).Scan(&databaseSize); err != nil {
		closeConn(it.ctx, conn)
		fatal(t, err)
	}
	closeConn(it.ctx, conn)
	logf(t, "zstd dump=%d pg_database_size=%d", dumpInfo.Size(), databaseSize)
	if dumpInfo.Size() > databaseSize {
		fatalf(t, "zstd dump %d exceeds pg_database_size %d", dumpInfo.Size(), databaseSize)
	}
}

// TestCheckControlledDumpProbesRealClientAndRejectsUnsupportedCompression
// covers the pre-stop client capability probe: a real client succeeds against
// a disposable database, while a pg_dump without zstd fails the probe.
func TestCheckControlledDumpProbesRealClientAndRejectsUnsupportedCompression(t *testing.T) {
	it := newPostgresIntegration(t)
	if err := CheckControlledDump(it.ctx, it.hub); err != nil {
		fatalf(t, "real pg_dump must pass the controlled dump probe: %v", err)
	}

	tools := t.TempDir()
	marker := filepath.Join(tools, "invoked")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$@" > %q
for arg in "$@"; do
  case "$arg" in
    --compress=zstd*) echo "compression algorithm zstd is unsupported" >&2; exit 1 ;;
  esac
done
exit 0
`, marker)
	if err := os.WriteFile(filepath.Join(tools, "pg_dump"), []byte(script), 0o700); err != nil {
		fatal(t, err)
	}
	t.Setenv("PATH", tools)
	err := CheckControlledDump(it.ctx, it.hub)
	if err == nil || !strings.Contains(err.Error(), "unsupported") {
		fatalf(t, "zstd-less pg_dump was admitted: %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		fatalf(t, "probe did not invoke pg_dump: %v", err)
	}
}
