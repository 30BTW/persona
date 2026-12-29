package store

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestStoreRejectsOversizedVaultFiles(t *testing.T) {
	dir := t.TempDir()
	keyHex := randomKey()
	vaultPath := filepath.Join(dir, "vault.pv")
	file, err := os.OpenFile(vaultPath, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(maxVaultFileBytes + 1); err != nil {
		file.Close()
		t.Skipf("sparse truncate unavailable: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	if info, err := Probe(dir); !errors.Is(err, ErrCorruptedVault) || info != (ProbeInfo{}) {
		t.Fatalf("Probe oversized vault = (%+v, %v), want ErrCorruptedVault", info, err)
	}
	if opened, err := Open(dir, keyHex); !errors.Is(err, ErrCorruptedVault) || opened != nil {
		t.Fatalf("Open oversized vault = (%v, %v), want ErrCorruptedVault", opened, err)
	}
	if info, err := VerifyBackupFile(vaultPath, keyHex); !errors.Is(err, ErrCorruptedVault) || info != (BackupInfo{}) {
		t.Fatalf("VerifyBackupFile oversized = (%+v, %v), want ErrCorruptedVault", info, err)
	}
	if info, err := RestoreToNewDir(filepath.Join(t.TempDir(), "restored"), vaultPath, keyHex); !errors.Is(err, ErrCorruptedVault) || info != (BackupInfo{}) {
		t.Fatalf("RestoreToNewDir oversized = (%+v, %v), want ErrCorruptedVault", info, err)
	}

	// Ensure a live handle refuses to read or overwrite a vault file replaced by an oversized file.
	liveDir := t.TempDir()
	st := openStore(t, liveDir, keyHex)
	save(t, st, 0, testPayload)
	livePath := filepath.Join(liveDir, "vault.pv")
	if err := os.Truncate(livePath, maxVaultFileBytes+1); err != nil {
		t.Skipf("sparse truncate unavailable: %v", err)
	}
	if payload, version, exists, err := st.Load(); !errors.Is(err, ErrCorruptedVault) || payload != nil || version != 0 || exists {
		t.Fatalf("Load oversized vault = (%v, %d, %v, %v), want ErrCorruptedVault", payload, version, exists, err)
	}
	if _, err := st.Save(1, []byte("new")); !errors.Is(err, ErrCorruptedVault) {
		t.Fatalf("Save oversized vault = %v, want ErrCorruptedVault", err)
	}
}

func TestExportBackupFileRejectsSymlinkAndDirectory(t *testing.T) {
	dir := t.TempDir()
	keyHex := randomKey()
	st := openStore(t, dir, keyHex)
	save(t, st, 0, testPayload)

	outDir := filepath.Join(t.TempDir(), "existing-dir")
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if info, err := st.ExportBackupFile(outDir); !errors.Is(err, ErrCorruptedVault) || info != (BackupInfo{}) {
		t.Fatalf("ExportBackupFile to directory = (%+v, %v), want ErrCorruptedVault", info, err)
	}

	target := filepath.Join(t.TempDir(), "target.txt")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(t.TempDir(), "backup-link.pv")
	if err := os.Symlink(target, linkPath); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if info, err := st.ExportBackupFile(linkPath); !errors.Is(err, ErrCorruptedVault) || info != (BackupInfo{}) {
		t.Fatalf("ExportBackupFile to symlink = (%+v, %v), want ErrCorruptedVault", info, err)
	}
	if gotTarget, err := os.Readlink(linkPath); err != nil || gotTarget != target {
		t.Fatalf("symlink was modified: target=%q err=%v", gotTarget, err)
	}
	if content, err := os.ReadFile(target); err != nil || !bytes.Equal(content, []byte("keep")) {
		t.Fatalf("symlink target was modified: %q (%v)", content, err)
	}
}

func TestOpenWithNilDirSyncDefaultsSafely(t *testing.T) {
	fastKDF(t)
	dir := t.TempDir()
	keyHex := randomKey()
	st, err := OpenWithDirSync(dir, keyHex, nil)
	if err != nil {
		t.Fatalf("OpenWithDirSync(nil): %v", err)
	}
	if version, err := st.Save(0, []byte(testPayload)); err != nil || version != 1 {
		t.Fatalf("Save with nil dirSync = (%d, %v), want (1, nil)", version, err)
	}
	if version, err := st.EnablePassphrase(testPassphrase); err != nil || version != 2 {
		t.Fatalf("EnablePassphrase with nil dirSync = (%d, %v), want (2, nil)", version, err)
	}
}
