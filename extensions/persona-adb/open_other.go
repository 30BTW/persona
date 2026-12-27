//go:build !unix

package main

import (
	"errors"
	"os"
)

func openFileNoFollow(path string, flag int, perm os.FileMode) (*os.File, error) {
	if err := rejectSymlink(path); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, flag, perm)
	if err != nil {
		return nil, err
	}
	lfi, lerr := os.Lstat(path)
	ffi, ferr := f.Stat()
	if lerr != nil || ferr != nil || lfi.Mode()&os.ModeSymlink != 0 || !ffi.Mode().IsRegular() || !os.SameFile(lfi, ffi) {
		_ = f.Close()
		return nil, errors.New("refused non-regular or symlink file")
	}
	return f, nil
}
