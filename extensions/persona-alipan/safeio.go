package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

const (
	maxTokenFileBytes = 1 << 20 // 1 MiB: credential records are small JSON
	maxAuditReadBytes = 8 << 20 // tail read stays bounded even for a long log
	maxAuditLineBytes = 1 << 16
)

// ensureRealDir creates dir with owner-only permissions and refuses an
// existing symlink or non-directory, so a symlink planted at the data path
// cannot redirect token/audit writes outside the extension directory.
func ensureRealDir(dir string) error {
	if dir == "" {
		return errors.New("empty data directory")
	}
	if info, err := os.Lstat(dir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("%s must be a real directory", dir)
		}
	} else if errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		info, err = os.Lstat(dir)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("%s must be a real directory", dir)
		}
	} else {
		return err
	}
	return os.Chmod(dir, 0o700)
}

// ensurePrivateDir is the historical name used by credential writers.
func ensurePrivateDir(dir string) error { return ensureRealDir(dir) }

// openRegularFile opens path without following a symlink and verifies the
// descriptor still names the same regular file observed by Lstat. This closes
// the symlink/time-of-check/time-of-use window between metadata inspection and
// open for files handed to the uploader.
func openRegularFile(path string) (*os.File, os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s must be a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	finfo, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !finfo.Mode().IsRegular() || !os.SameFile(info, finfo) {
		_ = f.Close()
		return nil, nil, fmt.Errorf("%s must be a regular file", path)
	}
	return f, finfo, nil
}

// readRegularFile opens path only when it is a real regular file and reads at
// most max+1 bytes. Lstat plus f.Stat/os.SameFile closes the symlink/TOCTOU
// window between the metadata check and the open.
func readRegularFile(path string, max int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s must be a regular file", path)
	}
	if max > 0 && info.Size() > max {
		return nil, fmt.Errorf("%s exceeds %d bytes", path, max)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	finfo, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !finfo.Mode().IsRegular() || !os.SameFile(info, finfo) {
		return nil, fmt.Errorf("%s must be a regular file", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if max > 0 && int64(len(data)) > max {
		return nil, fmt.Errorf("%s exceeds %d bytes", path, max)
	}
	return data, nil
}

// writePrivateFile atomically replaces path with data, refusing a symlinked
// target or an oversized payload. The temporary file is created 0600 in the
// same verified directory and renamed, so concurrent readers never observe a
// truncated credential file.
func writePrivateFile(path string, data []byte, max int64) error {
	if max > 0 && int64(len(data)) > max {
		return fmt.Errorf("%s payload exceeds %d bytes", path, max)
	}
	dir := filepath.Dir(path)
	if err := ensureRealDir(dir); err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("%s must be a regular file", path)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".persona-alipan-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if _, err := tmp.Write(data); err != nil {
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

// openAppendPrivate opens path for append-only writing after verifying the
// directory and, when present, the target is a regular non-symlink file.
func openAppendPrivate(path string) (*os.File, error) {
	if err := ensureRealDir(filepath.Dir(path)); err != nil {
		return nil, err
	}
	var info os.FileInfo
	if st, err := os.Lstat(path); err == nil {
		if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
			return nil, fmt.Errorf("%s must be a regular file", path)
		}
		info = st
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	// Fail closed: stat the opened descriptor unconditionally and make sure
	// the file we appended through is a regular file and, when it existed
	// before the open, the same inode observed at Lstat.
	finfo, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !finfo.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("%s must be a regular file", path)
	}
	if info != nil && !os.SameFile(info, finfo) {
		_ = f.Close()
		return nil, fmt.Errorf("%s must be a regular file", path)
	}
	return f, nil
}

// readTailBounded reads at most max bytes from the end of a regular file. It
// refuses symlinks and avoids loading an arbitrarily large audit log.
func readTailBounded(path string, max int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s must be a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	finfo, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !finfo.Mode().IsRegular() || !os.SameFile(info, finfo) {
		return nil, fmt.Errorf("%s must be a regular file", path)
	}
	size := finfo.Size()
	start := int64(0)
	if max > 0 && size > max {
		start = size - max
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, max))
	if err != nil {
		return nil, err
	}
	return data, nil
}
