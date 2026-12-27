package volc

import (
	"errors"
	"io"
	"os"
	"path/filepath"
)

// statusFileMax bounds status.json: it holds a fingerprint and two small
// service states, so 64 KiB is far above any legitimate file.
const statusFileMax = 1 << 16

var errUnsafeStatusFile = errors.New("status file is not a regular file in a real directory")

// realDataDir reports whether dir is an existing directory that is not itself
// a symbolic link. The hub gives the extension its own data directory, so a
// missing or linked directory is treated as unusable rather than created or
// followed on the write path.
func realDataDir(dir string) bool {
	if dir == "" {
		return false
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeSymlink == 0 && info.IsDir()
}

// readStatusFile reads a regular file after closing the symlink/TOCTOU window:
// Lstat rejects links and oversized entries, the opened descriptor is checked
// against the Lstat identity through os.SameFile, and the read is bounded.
func readStatusFile(path string) ([]byte, bool, error) {
	linkInfo, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if linkInfo.Mode()&os.ModeSymlink != 0 || !linkInfo.Mode().IsRegular() || linkInfo.Size() > statusFileMax {
		return nil, false, errUnsafeStatusFile
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() || info.Size() > statusFileMax || !os.SameFile(linkInfo, info) {
		return nil, false, errUnsafeStatusFile
	}
	raw, err := io.ReadAll(io.LimitReader(f, statusFileMax+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(raw)) > statusFileMax {
		return nil, false, errUnsafeStatusFile
	}
	return raw, true, nil
}

// writeStatusFile replaces path atomically (O_CREATE|O_EXCL temporary plus
// rename, mode 0600) only when its parent is a real directory. A symbolic link
// at path is replaced rather than followed by the rename.
func writeStatusFile(path string, raw []byte) error {
	if len(raw) > statusFileMax {
		return errUnsafeStatusFile
	}
	if !realDataDir(filepath.Dir(path)) {
		return errUnsafeStatusFile
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return err
	}
	return nil
}
