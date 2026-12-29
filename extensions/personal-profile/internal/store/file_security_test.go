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
	if err := file.Truncate(maxLegacyVaultFileBytes + 1); err != nil {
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
	if err := os.Truncate(livePath, maxLegacyVaultFileBytes+1); err != nil {
		t.Skipf("sparse truncate unavailable: %v", err)
	}
	if payload, version, exists, err := st.Load(); !errors.Is(err, ErrCorruptedVault) || payload != nil || version != 0 || exists {
		t.Fatalf("Load oversized vault = (%v, %d, %v, %v), want ErrCorruptedVault", payload, version, exists, err)
	}
	if _, err := st.Save(1, []byte("new")); !errors.Is(err, ErrCorruptedVault) {
		t.Fatalf("Save oversized vault = %v, want ErrCorruptedVault", err)
	}
}

func writeLegacyVaultFile(t *testing.T, dir string, key wrappingKey, payload []byte) []byte {
	t.Helper()
	var id [16]byte
	id[0] = 0x42
	var dek [keySize]byte
	dek[0] = 0x24
	state := &snapshot{id: id, version: 1, dek: dek, payload: payload}
	raw, err := state.encode(key)
	if err != nil {
		t.Fatalf("encode legacy vault: %v", err)
	}
	if err := prepareDir(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "vault.pv"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestStoreEnforcesWriteLimitAcrossAllWritePaths(t *testing.T) {
	fastKDF(t)
	dir := t.TempDir()
	keyHex := randomKey()
	st := openStore(t, dir, keyHex)
	save(t, st, 0, testPayload)
	v := uint64(1)

	// Measure exact vault-key envelope overhead so we can test the exact 1-byte
	// boundary where payload < maxVaultFileBytes but encoded raw = maxVaultFileBytes + 1.
	vaultPath := filepath.Join(dir, "vault.pv")
	fi, err := os.Stat(vaultPath)
	if err != nil {
		t.Fatal(err)
	}
	vaultKeyOverhead := int(fi.Size()) - len(testPayload)

	// 1. Save exceeding maxVaultFileBytes by 1 byte after envelope overhead must fail
	//    with ErrVaultTooLarge and leave the existing vault untouched.
	overByOne := bytes.Repeat([]byte("a"), maxVaultFileBytes-vaultKeyOverhead+1)
	if _, err := st.Save(v, overByOne); !errors.Is(err, ErrVaultTooLarge) {
		t.Fatalf("Save over write limit by 1 byte = %v, want ErrVaultTooLarge", err)
	}
	// 2. Save with payload > maxVaultFileBytes is rejected up front.
	overPayload := make([]byte, maxVaultFileBytes+1)
	if _, err := st.Save(v, overPayload); !errors.Is(err, ErrVaultTooLarge) {
		t.Fatalf("Save payload > maxVaultFileBytes = %v, want ErrVaultTooLarge", err)
	}
	// Existing vault remains intact and readable at version 1.
	if got, gotVer, exists, err := st.Load(); err != nil || !exists || gotVer != v || string(got) != testPayload {
		t.Fatalf("vault modified after rejected Save: (%q, %d, %v, %v)", got, gotVer, exists, err)
	}

	// 3. Vault exactly at maxVaultFileBytes in vault-key mode succeeds on Save,
	//    but EnablePassphrase adds the KDF header (> maxVaultFileBytes) and must
	//    fail with ErrVaultTooLarge without corrupting the key mode or file.
	exactFit := bytes.Repeat([]byte("b"), maxVaultFileBytes-vaultKeyOverhead)
	v, err = st.Save(v, exactFit)
	if err != nil {
		t.Fatalf("Save exact maxVaultFileBytes failed: %v", err)
	}
	if _, err := st.EnablePassphrase(testPassphrase); !errors.Is(err, ErrVaultTooLarge) {
		t.Fatalf("EnablePassphrase pushing vault over limit = %v, want ErrVaultTooLarge", err)
	}
	if st.KeyMode() != KeyModeVaultKey {
		t.Fatalf("KeyMode changed after rejected EnablePassphrase: %v", st.KeyMode())
	}
	if got, gotVer, exists, err := st.Load(); err != nil || !exists || gotVer != v || len(got) != len(exactFit) {
		t.Fatalf("Load after rejected EnablePassphrase = (len=%d, v=%d, exists=%v, err=%v)", len(got), gotVer, exists, err)
	}

	// 4. RestoreBackup and RestoreToNewDir reject backups whose target file exceeds maxVaultFileBytes.
	key, err := parseKey(keyHex)
	if err != nil {
		t.Fatal(err)
	}
	defer key.wipe()
	legacyDir := t.TempDir()
	oversizedBackup := writeLegacyVaultFile(t, legacyDir, key, bytes.Repeat([]byte("c"), maxVaultFileBytes+1024))
	oversizedPath := filepath.Join(legacyDir, "vault.pv")

	restoreNewDir := filepath.Join(t.TempDir(), "fresh-restore")
	if info, err := RestoreToNewDir(restoreNewDir, oversizedPath, keyHex); !errors.Is(err, ErrVaultTooLarge) || info != (BackupInfo{}) {
		t.Fatalf("RestoreToNewDir oversized backup = (%+v, %v), want ErrVaultTooLarge", info, err)
	}
	if _, err := os.Stat(restoreNewDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rejected RestoreToNewDir created target dir: err=%v", err)
	}
	if info, err := RestoreBackup(dir, oversizedBackup, keyHex, keyHex); !errors.Is(err, ErrVaultTooLarge) || info != (BackupInfo{}) {
		t.Fatalf("RestoreBackup oversized backup = (%+v, %v), want ErrVaultTooLarge", info, err)
	}
	// RestoreVaultKeyBackupToPassphrase on an exact-32MiB vault-key backup also exceeds 32MiB due to KDF header.
	exactRaw, _, err := st.ExportBackup()
	if err != nil {
		t.Fatal(err)
	}
	if info, err := RestoreVaultKeyBackupToPassphrase(filepath.Join(t.TempDir(), "reenc"), exactRaw, keyHex, testPassphrase); !errors.Is(err, ErrVaultTooLarge) || info != (BackupInfo{}) {
		t.Fatalf("RestoreVaultKeyBackupToPassphrase over limit = (%+v, %v), want ErrVaultTooLarge", info, err)
	}
}

func TestStoreReadsExportsAndTrimsLegacyVaultBetween32And64MiB(t *testing.T) {
	fastKDF(t)
	legacyPayload := bytes.Repeat([]byte("L"), maxVaultFileBytes+4096)

	// Vault-key mode pre-existing legacy vault (> 32MiB, <= 64MiB).
	keyHex := randomKey()
	vk, err := parseKey(keyHex)
	if err != nil {
		t.Fatal(err)
	}
	defer vk.wipe()
	dir := t.TempDir()
	writeLegacyVaultFile(t, dir, vk, legacyPayload)

	probe, err := Probe(dir)
	if err != nil || !probe.Exists || probe.Version != 1 {
		t.Fatalf("Probe legacy >32MiB vault = (%+v, %v), want readable", probe, err)
	}
	st, err := Open(dir, keyHex)
	if err != nil {
		t.Fatalf("Open legacy >32MiB vault failed: %v", err)
	}
	loaded, ver, exists, err := st.Load()
	if err != nil || !exists || ver != 1 || len(loaded) != len(legacyPayload) {
		t.Fatalf("Load legacy >32MiB vault = (len=%d, v=%d, exists=%v, err=%v)", len(loaded), ver, exists, err)
	}
	backupOut := filepath.Join(t.TempDir(), "legacy-export.pv")
	if info, err := st.ExportBackupFile(backupOut); err != nil || info.Version != 1 {
		t.Fatalf("ExportBackupFile legacy >32MiB vault = (%+v, %v)", info, err)
	}
	if info, err := VerifyBackupFile(backupOut, keyHex); err != nil || info.Version != 1 {
		t.Fatalf("VerifyBackupFile legacy >32MiB backup = (%+v, %v)", info, err)
	}
	if _, err := st.EnablePassphrase(testPassphrase); !errors.Is(err, ErrVaultTooLarge) {
		t.Fatalf("EnablePassphrase on >32MiB legacy vault = %v, want ErrVaultTooLarge", err)
	}
	// Trimming the legacy vault back below maxVaultFileBytes succeeds and restores normal writes.
	trimmed := []byte(`{"trimmed":true}`)
	ver, err = st.Save(ver, trimmed)
	if err != nil || ver != 2 {
		t.Fatalf("Save trimmed payload on legacy vault = (%d, %v), want (2, nil)", ver, err)
	}
	if _, err := st.EnablePassphrase(testPassphrase); err != nil {
		t.Fatalf("EnablePassphrase after trimming legacy vault: %v", err)
	}

	// Passphrase mode pre-existing legacy vault (> 32MiB, <= 64MiB).
	passDir := t.TempDir()
	pk, err := newPassphraseKey(testPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	defer pk.wipe()
	writeLegacyVaultFile(t, passDir, pk, legacyPayload)

	pst, err := OpenWithPassphrase(passDir, testPassphrase)
	if err != nil {
		t.Fatalf("OpenWithPassphrase legacy >32MiB vault failed: %v", err)
	}
	if _, err := pst.ChangePassphrase(testPassphrase, "another-passphrase-123"); !errors.Is(err, ErrVaultTooLarge) {
		t.Fatalf("ChangePassphrase on >32MiB legacy vault = %v, want ErrVaultTooLarge", err)
	}
	if _, err := pst.DisablePassphrase(testPassphrase, keyHex); !errors.Is(err, ErrVaultTooLarge) {
		t.Fatalf("DisablePassphrase on >32MiB legacy vault = %v, want ErrVaultTooLarge", err)
	}
	// Trimming back below 32MiB unlocks rotation again.
	if ver, err := pst.Save(1, trimmed); err != nil || ver != 2 {
		t.Fatalf("Save trimmed payload on passphrase legacy vault = (%d, %v)", ver, err)
	}
	if _, err := pst.ChangePassphrase(testPassphrase, "another-passphrase-123"); err != nil {
		t.Fatalf("ChangePassphrase after trimming legacy vault: %v", err)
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
