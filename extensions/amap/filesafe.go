package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
)

const (
	usageFileMax  = 1 << 20
	placesFileMax = 1 << 20
)

var errUnsafeDataPath = errors.New("data path is not a regular file in a real directory")

// ensureSafeDataDir rejects a symlinked or non-directory parent. When create
// is true, a missing directory is created and rechecked after creation.
func ensureSafeDataDir(dir string, create bool) error {
	if dir == "" {
		return errUnsafeDataPath
	}
	info, err := os.Lstat(dir)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errUnsafeDataPath
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) || !create {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err = os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errUnsafeDataPath
	}
	return nil
}

// readRegularFile follows the Lstat-open-Stat identity chain and reads at
// most max bytes. A missing file or directory is reported as no data.
func readRegularFile(path string, max int64) ([]byte, error) {
	if path == "" {
		return nil, nil
	}
	dir := filepath.Dir(path)
	if err := ensureSafeDataDir(dir, false); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}

	linfo, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() || linfo.Size() > max {
		return nil, errUnsafeDataPath
	}

	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()

	finfo, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !finfo.Mode().IsRegular() || finfo.Size() > max || !os.SameFile(linfo, finfo) {
		return nil, errUnsafeDataPath
	}

	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, errUnsafeDataPath
	}
	return data, nil
}
