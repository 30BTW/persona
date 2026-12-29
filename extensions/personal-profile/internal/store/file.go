package store

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sync"
)

var (
	ErrVersionConflict = errors.New("vault version conflict")
	ErrVaultExists     = fmt.Errorf("%w: vault already exists", ErrVersionConflict)
	ErrLocked          = errors.New("vault is locked")
	ErrVaultTooLarge   = errors.New("vault exceeds maximum size")
	ErrDirSync         = errors.New("vault replaced but directory sync failed; reload before retrying")
	errReplaced        = ErrDirSync
)

var fileMu sync.RWMutex

type Store struct {
	path    string
	key     wrappingKey
	id      [16]byte
	syncDir func(*os.File) error
}

type ProbeInfo struct {
	Exists        bool
	KeyMode       KeyMode
	VaultID       string
	FormatVersion uint32
	Version       uint64
}

const (
	// maxVaultFileBytes caps the serialized size of any vault written by Save,
	// passphrase rotation, or backup restore.
	maxVaultFileBytes = 32 << 20
	// maxLegacyVaultFileBytes bounds reads of pre-existing vault or backup files
	// created before maxVaultFileBytes was enforced so owners can open, export,
	// and trim oversized legacy vaults back below maxVaultFileBytes safely.
	maxLegacyVaultFileBytes = 64 << 20
)

func regularFile(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, ErrCorruptedVault
	}
	return info, nil
}

func openRegularVaultFile(path string) (*os.File, os.FileInfo, error) {
	linfo, err := regularFile(path)
	if err != nil {
		return nil, nil, err
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	finfo, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, nil, err
	}
	if !finfo.Mode().IsRegular() || !os.SameFile(linfo, finfo) || finfo.Size() > maxLegacyVaultFileBytes {
		file.Close()
		return nil, nil, ErrCorruptedVault
	}
	return file, finfo, nil
}

func readVaultFile(path string) ([]byte, error) {
	file, _, err := openRegularVaultFile(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, maxLegacyVaultFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxLegacyVaultFileBytes {
		return nil, ErrCorruptedVault
	}
	return raw, nil
}

func probeHeader(path string) (envelopeHeader, error) {
	file, info, err := openRegularVaultFile(path)
	if err != nil {
		return envelopeHeader{}, err
	}
	defer file.Close()
	return readHeader(file, info.Size())
}

func Probe(dataDir string) (ProbeInfo, error) {
	fileMu.RLock()
	defer fileMu.RUnlock()
	meta, err := probeHeader(filepath.Join(dataDir, "vault.pv"))
	if errors.Is(err, os.ErrNotExist) {
		return ProbeInfo{}, nil
	}
	if err != nil {
		return ProbeInfo{}, err
	}
	return ProbeInfo{
		Exists: true, KeyMode: meta.KeyMode, VaultID: hex.EncodeToString(meta.ID[:]),
		FormatVersion: meta.Format, Version: meta.Version,
	}, nil
}

func prepareDir(dataDir string) error {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	return os.Chmod(dataDir, 0o700)
}

func secureVault(path string) error {
	if err := os.Chmod(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

func Open(dataDir, keyHex string) (*Store, error) {
	return OpenWithDirSync(dataDir, keyHex, (*os.File).Sync)
}

func OpenWithDirSync(dataDir, keyHex string, syncDir func(*os.File) error) (*Store, error) {
	fileMu.Lock()
	defer fileMu.Unlock()
	path := filepath.Join(dataDir, "vault.pv")
	raw, err := readVaultFile(path)
	var meta envelopeHeader
	if err == nil {
		meta, err = readHeader(bytes.NewReader(raw), int64(len(raw)))
		if err != nil {
			return nil, err
		}
		if meta.KeyMode == KeyModePassphrase {
			return nil, ErrPassphraseRequired
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	key, err := parseKey(keyHex)
	if err != nil {
		return nil, err
	}
	store := &Store{path: path, key: key, syncDir: syncDir}
	if raw == nil {
		rand.Read(store.id[:])
		err = prepareDir(dataDir)
	} else {
		state, decryptErr := meta.decrypt(key, raw)
		if decryptErr != nil {
			key.wipe()
			return nil, decryptErr
		}
		store.id = state.id
		state.wipe()
		err = secureVault(path)
	}
	if err != nil {
		key.wipe()
		return nil, err
	}
	return store, nil
}

func (store *Store) VaultID() string {
	return hex.EncodeToString(store.id[:])
}

func (store *Store) FormatVersion() uint32 {
	return formatVersion
}

func (store *Store) read() (*snapshot, error) {
	if store.key.material == nil {
		return nil, ErrLocked
	}
	raw, err := readVaultFile(store.path)
	if errors.Is(err, os.ErrNotExist) && store.key.mode == KeyModeVaultKey {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeEnvelope(store.key, raw)
}

func (store *Store) Load() ([]byte, uint64, bool, error) {
	fileMu.RLock()
	defer fileMu.RUnlock()
	state, err := store.read()
	if err != nil || state == nil {
		return nil, 0, false, err
	}
	if state.id != store.id {
		state.wipe()
		return nil, 0, false, ErrCorruptedVault
	}
	clear(state.dek[:])
	return state.payload, state.version, true, nil
}

func (store *Store) Save(expectedVersion uint64, payload []byte) (uint64, error) {
	fileMu.Lock()
	defer fileMu.Unlock()
	if store.key.material == nil {
		return 0, ErrLocked
	}
	if len(payload) > maxVaultFileBytes {
		return 0, ErrVaultTooLarge
	}
	state, err := store.read()
	if err != nil {
		return 0, err
	}
	if state == nil {
		if expectedVersion != 0 {
			return 0, ErrVersionConflict
		}
		state = &snapshot{id: store.id}
		rand.Read(state.dek[:])
	} else if expectedVersion == 0 {
		state.wipe()
		return 0, ErrVaultExists
	}
	clear(state.payload)
	defer clear(state.dek[:])
	if state.id != store.id || state.version != expectedVersion || expectedVersion == math.MaxUint64 {
		return 0, ErrVersionConflict
	}
	state.version++
	state.payload = payload
	raw, err := state.encode(store.key)
	if err != nil {
		return 0, err
	}
	if err := writeAtomicWithSync(store.path, raw, store.syncDir); err != nil {
		return 0, err
	}
	return state.version, nil
}

func writeAtomic(path string, raw []byte) error {
	return writeAtomicWithSync(path, raw, (*os.File).Sync)
}

func writeAtomicWithSync(path string, raw []byte, syncDir func(*os.File) error) error {
	return writeAtomicWithLimit(path, raw, syncDir, maxVaultFileBytes)
}

func writeAtomicWithLimit(path string, raw []byte, syncDir func(*os.File) error, maxBytes int) error {
	if len(raw) > maxBytes {
		return ErrVaultTooLarge
	}
	if syncDir == nil {
		syncDir = (*os.File).Sync
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	temp, err := os.CreateTemp(dir.Name(), ".vault-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if _, err = temp.Write(raw); err == nil {
		err = temp.Sync()
	}
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		return err
	}
	if err := syncDir(dir); err != nil {
		return fmt.Errorf("%w: %w", ErrDirSync, err)
	}
	return nil
}
