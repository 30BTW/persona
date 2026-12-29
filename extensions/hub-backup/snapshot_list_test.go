package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func mustMkdirAll(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
}

func mustWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestScanSnapshotsLayoutOrderingAndMarkers(t *testing.T) {
	root := t.TempDir()
	backupDir := filepath.Join(root, "backups", "hub-data")
	outside := filepath.Join(root, "outside")
	mustMkdirAll(t, outside)
	mustWriteFile(t, filepath.Join(outside, "secret.txt"), "outside")

	dbDaily := filepath.Join(backupDir, "db", "daily")
	dbWeekly := filepath.Join(backupDir, "db", "weekly")
	filesDaily := filepath.Join(backupDir, "files", "daily")
	for _, d := range []string{dbDaily, dbWeekly, filesDaily} {
		mustMkdirAll(t, d)
	}

	older := "2026-12-27T033000+0000"
	newer := "2026-12-28T033000+0000"
	rootSnap := "2026-12-26T033000+0000"
	week := "2026-W53"
	for _, name := range []string{older, newer} {
		mustMkdirAll(t, filepath.Join(dbDaily, name))
		mustMkdirAll(t, filepath.Join(filesDaily, name))
	}
	mustMkdirAll(t, filepath.Join(dbWeekly, week))
	mustMkdirAll(t, filepath.Join(backupDir, rootSnap))
	mustMkdirAll(t, filepath.Join(backupDir, "notes"))
	mustWriteFile(t, filepath.Join(backupDir, "2026-12-25T033000+0000"), "not a directory")

	// Verification markers: only the newest DB snapshot has both SHA256SUMS and a dump;
	// only the newest files snapshot has hub.json; weekly and root have their markers.
	mustWriteFile(t, filepath.Join(dbDaily, newer, "SHA256SUMS"), "sum\n")
	mustWriteFile(t, filepath.Join(dbDaily, newer, "persona.dump"), "PGDMP-1234567890")
	mustWriteFile(t, filepath.Join(dbDaily, older, "SHA256SUMS"), "sum\n")
	mustWriteFile(t, filepath.Join(filesDaily, newer, "hub.json"), `{"database_url":"x"}`)
	mustWriteFile(t, filepath.Join(dbWeekly, week, "SHA256SUMS"), "sum\n")
	mustWriteFile(t, filepath.Join(dbWeekly, week, "persona.dump"), "PGDMP")
	mustWriteFile(t, filepath.Join(backupDir, rootSnap, "hub.json"), `{}`)

	// latest symlinks and a symlink snapshot escaping to outside must be skipped.
	if err := os.Symlink(filepath.Join("daily", newer), filepath.Join(backupDir, "db", "latest")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("daily", newer), filepath.Join(backupDir, "files", "latest")); err != nil {
		t.Fatal(err)
	}
	escapeName := "2026-12-29T033000+0000"
	if err := os.Symlink(outside, filepath.Join(dbDaily, escapeName)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(backupDir, escapeName)); err != nil {
		t.Fatal(err)
	}

	cfg := Config{Mode: ModeBuiltin, Builtin: BuiltinConfig{BackupDir: backupDir}}
	list := scanSnapshots(cfg, 10)
	if list.State != SnapshotStateOK {
		t.Fatalf("state = %s, want ok", list.State)
	}
	if list.Total != 6 || len(list.Entries) != 6 {
		t.Fatalf("got total=%d entries=%d, want 6", list.Total, len(list.Entries))
	}
	if list.ScanTruncated || list.Truncated {
		t.Fatalf("unexpected truncation: %+v", list)
	}
	wantOrder := []string{newer, newer, week, older, older, rootSnap}
	for i, e := range list.Entries {
		if e.ID != wantOrder[i] {
			t.Fatalf("entry %d id=%q kind=%s, want id=%q; entries=%+v", i, e.ID, e.Kind, wantOrder[i], list.Entries)
		}
		if strings.Contains(e.ID, "/") || strings.Contains(e.ID, string(filepath.Separator)) || strings.Contains(e.ID, root) {
			t.Fatalf("snapshot id leaked a path: %q", e.ID)
		}
	}
	if list.Entries[0].Kind != SnapshotKindDBDaily || list.Entries[1].Kind != SnapshotKindFilesDaily || list.Entries[2].Kind != SnapshotKindDBWeekly {
		t.Fatalf("unexpected kinds: %+v", list.Entries)
	}
	if !list.Entries[0].Latest || !list.Entries[0].Verified || list.Entries[0].SizeBytes != int64(len("sum\n")+len("PGDMP-1234567890")) {
		t.Fatalf("unexpected newest db daily entry: %+v", list.Entries[0])
	}
	if !list.Entries[1].Latest || !list.Entries[1].Verified || list.Entries[1].SizeBytes != int64(len(`{"database_url":"x"}`)) {
		t.Fatalf("unexpected newest files daily entry: %+v", list.Entries[1])
	}
	if !list.Entries[2].Latest || !list.Entries[2].Verified || !list.Entries[2].CreatedAt.Equal(time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("unexpected weekly entry: %+v", list.Entries[2])
	}
	if list.Entries[3].Latest || list.Entries[3].Verified {
		t.Fatalf("older db daily entry should not be latest/verified: %+v", list.Entries[3])
	}
	if list.Entries[4].Latest || list.Entries[4].Verified {
		t.Fatalf("older files daily entry should not be latest/verified: %+v", list.Entries[4])
	}
	if !list.Entries[5].Latest || !list.Entries[5].Verified {
		t.Fatalf("root snapshot markers wrong: %+v", list.Entries[5])
	}
	for _, e := range list.Entries {
		if e.ID == escapeName {
			t.Fatalf("symlink snapshot escaped into results: %+v", e)
		}
	}
}

func TestScanSnapshotsLimitAndClamping(t *testing.T) {
	backupDir := filepath.Join(t.TempDir(), "backups", "hub-data")
	daily := filepath.Join(backupDir, "db", "daily")
	base := time.Date(2026, 12, 1, 3, 30, 0, 0, time.UTC)
	for i := 0; i < 6; i++ {
		name := base.AddDate(0, 0, i).Format(snapshotTimeLayout)
		mustMkdirAll(t, filepath.Join(daily, name))
	}
	cfg := Config{Mode: ModeBuiltin, Builtin: BuiltinConfig{BackupDir: backupDir}}

	list := scanSnapshots(cfg, 2)
	if len(list.Entries) != 2 || list.Total != 6 || !list.Truncated {
		t.Fatalf("limit=2 result wrong: %+v", list)
	}
	if list.Entries[0].ID != base.AddDate(0, 0, 5).Format(snapshotTimeLayout) ||
		list.Entries[1].ID != base.AddDate(0, 0, 4).Format(snapshotTimeLayout) {
		t.Fatalf("limit=2 entries not newest first: %+v", list.Entries)
	}
	again := scanSnapshots(cfg, 2)
	if fmt.Sprintf("%+v", list) != fmt.Sprintf("%+v", again) {
		t.Fatalf("scan is not deterministic: %+v vs %+v", list, again)
	}
	if all := scanSnapshots(cfg, 0); len(all.Entries) != 6 || all.Truncated {
		t.Fatalf("limit=0 should default to 10 and return all 6: %+v", all)
	}
	if all := scanSnapshots(cfg, 500); len(all.Entries) != 6 || all.Truncated {
		t.Fatalf("large limit should clamp to 50 and return all 6: %+v", all)
	}
}

func TestScanSnapshotsStates(t *testing.T) {
	t.Run("external_mode", func(t *testing.T) {
		list := scanSnapshots(Config{Mode: ModeExternal}, 10)
		if list.State != SnapshotStateExternal || len(list.Entries) != 0 {
			t.Fatalf("unexpected external scan: %+v", list)
		}
	})
	t.Run("empty_backup_dir", func(t *testing.T) {
		list := scanSnapshots(Config{Mode: ModeBuiltin}, 10)
		if list.State != SnapshotStateNotConfigured {
			t.Fatalf("state = %s, want not_configured", list.State)
		}
	})
	t.Run("missing_backup_dir_is_empty", func(t *testing.T) {
		cfg := Config{Mode: ModeBuiltin, Builtin: BuiltinConfig{BackupDir: filepath.Join(t.TempDir(), "missing")}}
		list := scanSnapshots(cfg, 10)
		if list.State != SnapshotStateOK || len(list.Entries) != 0 || list.Total != 0 {
			t.Fatalf("unexpected missing-dir scan: %+v", list)
		}
	})
	t.Run("regular_file_root_is_unreadable", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "not-a-dir")
		mustWriteFile(t, root, "x")
		list := scanSnapshots(Config{Mode: ModeBuiltin, Builtin: BuiltinConfig{BackupDir: root}}, 10)
		if list.State != SnapshotStateUnreadable {
			t.Fatalf("state = %s, want unreadable", list.State)
		}
	})
	t.Run("symlink_root_is_rejected", func(t *testing.T) {
		root := t.TempDir()
		realDir := filepath.Join(root, "real")
		mustMkdirAll(t, realDir)
		link := filepath.Join(root, "link")
		if err := os.Symlink(realDir, link); err != nil {
			t.Fatal(err)
		}
		list := scanSnapshots(Config{Mode: ModeBuiltin, Builtin: BuiltinConfig{BackupDir: link}}, 10)
		if list.State != SnapshotStateUnreadable {
			t.Fatalf("state = %s, want unreadable for symlink root", list.State)
		}
	})
	t.Run("symlinked_layout_dir_is_skipped", func(t *testing.T) {
		root := t.TempDir()
		backupDir := filepath.Join(root, "backups")
		outside := filepath.Join(root, "outside", "daily")
		mustMkdirAll(t, filepath.Join(outside, "2026-12-28T033000+0000"))
		mustMkdirAll(t, backupDir)
		if err := os.Symlink(filepath.Join(root, "outside"), filepath.Join(backupDir, "db")); err != nil {
			t.Fatal(err)
		}
		list := scanSnapshots(Config{Mode: ModeBuiltin, Builtin: BuiltinConfig{BackupDir: backupDir}}, 10)
		if list.State != SnapshotStateOK || len(list.Entries) != 0 {
			t.Fatalf("symlinked layout dir should be skipped: %+v", list)
		}
	})
	t.Run("permission_denied_is_sandbox_blocked", func(t *testing.T) {
		if os.Getuid() == 0 {
			t.Skip("permission checks are bypassed as root")
		}
		backupDir := filepath.Join(t.TempDir(), "backups")
		mustMkdirAll(t, backupDir)
		if err := os.Chmod(backupDir, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(backupDir, 0o700) })
		list := scanSnapshots(Config{Mode: ModeBuiltin, Builtin: BuiltinConfig{BackupDir: backupDir}}, 10)
		if list.State != SnapshotStateSandboxBlocked {
			t.Fatalf("state = %s, want sandbox_blocked", list.State)
		}
	})
}

func TestScanSnapshotsRejectsSymlinkPayloadsInsideSnapshots(t *testing.T) {
	root := t.TempDir()
	backupDir := filepath.Join(root, "backups")
	outside := filepath.Join(root, "outside")
	mustMkdirAll(t, outside)
	mustWriteFile(t, filepath.Join(outside, "big.bin"), strings.Repeat("x", 4096))
	mustWriteFile(t, filepath.Join(outside, "SHA256SUMS"), "outside sum")

	snap := filepath.Join(backupDir, "db", "daily", "2026-12-28T033000+0000")
	mustMkdirAll(t, snap)
	mustWriteFile(t, filepath.Join(snap, "persona.dump"), "dump")
	if err := os.Symlink(filepath.Join(outside, "big.bin"), filepath.Join(snap, "big-link.bin")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "SHA256SUMS"), filepath.Join(snap, "SHA256SUMS")); err != nil {
		t.Fatal(err)
	}

	ins := inspectSnapshotDir(snap)
	if ins.sizeBytes != int64(len("dump")) {
		t.Fatalf("symlinked payload counted in size: %+v", ins)
	}
	if ins.hasSHA256SUMS {
		t.Fatalf("symlinked SHA256SUMS must not count as verification marker: %+v", ins)
	}
	if !ins.hasDump {
		t.Fatalf("regular dump marker not detected: %+v", ins)
	}
	list := scanSnapshots(Config{Mode: ModeBuiltin, Builtin: BuiltinConfig{BackupDir: backupDir}}, 10)
	if len(list.Entries) != 1 || list.Entries[0].Verified {
		t.Fatalf("symlinked marker should keep snapshot unverified: %+v", list.Entries)
	}
}

func TestInspectSnapshotDirBoundedDepthAndEntries(t *testing.T) {
	t.Run("entry_cap", func(t *testing.T) {
		dir := t.TempDir()
		for i := 0; i < 100; i++ {
			mustWriteFile(t, filepath.Join(dir, fmt.Sprintf("f%03d.txt", i)), "x")
		}
		ins := inspectSnapshotDir(dir)
		if !ins.partial {
			t.Fatal("expected partial=true when exceeding entry budget")
		}
		if ins.sizeBytes != maxSnapshotSizeEntries {
			t.Fatalf("size = %d, want bounded %d", ins.sizeBytes, maxSnapshotSizeEntries)
		}
	})
	t.Run("depth_cap", func(t *testing.T) {
		dir := t.TempDir()
		cur := dir
		for depth := 0; depth < 12; depth++ {
			mustWriteFile(t, filepath.Join(cur, fmt.Sprintf("f%d.txt", depth)), "ab")
			cur = filepath.Join(cur, fmt.Sprintf("d%d", depth))
			mustMkdirAll(t, cur)
		}
		ins := inspectSnapshotDir(dir)
		if !ins.partial {
			t.Fatal("expected partial=true when exceeding depth budget")
		}
		// Root and one nested level are counted: 2 files of 2 bytes each.
		if ins.sizeBytes != 4 {
			t.Fatalf("size = %d, want 4 (bounded depth)", ins.sizeBytes)
		}
	})
	t.Run("budget_exhausted_with_pending_dirs", func(t *testing.T) {
		dir := t.TempDir()
		for i := 0; i < maxSnapshotSizeEntries; i++ {
			sub := filepath.Join(dir, fmt.Sprintf("d%02d", i))
			mustMkdirAll(t, sub)
			mustWriteFile(t, filepath.Join(sub, "f.txt"), "x")
		}
		ins := inspectSnapshotDir(dir)
		if !ins.partial {
			t.Fatal("expected partial=true when budget is exhausted with pending subdirectories")
		}
		if ins.sizeBytes != 0 {
			t.Fatalf("size = %d, want 0 when budget is exhausted before descending", ins.sizeBytes)
		}
	})
	t.Run("symlink_dir_not_followed", func(t *testing.T) {
		root := t.TempDir()
		dir := filepath.Join(root, "snap")
		outside := filepath.Join(root, "outside")
		mustMkdirAll(t, dir)
		mustWriteFile(t, filepath.Join(outside, "big.bin"), strings.Repeat("y", 1024))
		if err := os.Symlink(outside, filepath.Join(dir, "linked")); err != nil {
			t.Fatal(err)
		}
		ins := inspectSnapshotDir(dir)
		if ins.sizeBytes != 0 || ins.partial {
			t.Fatalf("symlinked directory should be ignored cleanly: %+v", ins)
		}
	})
}

func TestParseISOWeekStartValidation(t *testing.T) {
	got, ok := parseISOWeekStart("2026-W53")
	if !ok || !got.Equal(time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("2026-W53 = %v ok=%v", got, ok)
	}
	got, ok = parseISOWeekStart("2026-W01")
	if !ok || !got.Equal(time.Date(2025, 12, 29, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("2026-W01 = %v ok=%v", got, ok)
	}
	for _, bad := range []string{"2025-W53", "2026-W54", "2026-W00", "2026-W1", "bad", "2026-53"} {
		if _, ok := parseISOWeekStart(bad); ok {
			t.Errorf("parseISOWeekStart(%q) accepted invalid week", bad)
		}
	}
}

func TestScanSnapshotsHugeDirectoryIsBounded(t *testing.T) {
	backupDir := filepath.Join(t.TempDir(), "backups")
	mustMkdirAll(t, backupDir)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < maxSnapshotScanEntries+150; i++ {
		name := base.Add(time.Duration(i) * time.Minute).Format(snapshotTimeLayout)
		mustMkdirAll(t, filepath.Join(backupDir, name))
	}
	cfg := Config{Mode: ModeBuiltin, Builtin: BuiltinConfig{BackupDir: backupDir}}
	start := time.Now()
	list := scanSnapshots(cfg, 10)
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("bounded scan took too long: %s", elapsed)
	}
	if list.State != SnapshotStateOK {
		t.Fatalf("state = %s", list.State)
	}
	if list.Inspected > maxSnapshotScanEntries {
		t.Fatalf("inspected %d entries, cap is %d", list.Inspected, maxSnapshotScanEntries)
	}
	if !list.ScanTruncated {
		t.Fatal("expected ScanTruncated for a directory over the scan cap")
	}
	if list.Total > maxSnapshotScanEntries {
		t.Fatalf("total %d exceeds scan cap", list.Total)
	}
	if len(list.Entries) != 10 {
		t.Fatalf("got %d entries, want limit 10", len(list.Entries))
	}
	for _, e := range list.Entries {
		if !snapDirPattern.MatchString(e.ID) {
			t.Fatalf("unexpected snapshot id %q", e.ID)
		}
	}
}
