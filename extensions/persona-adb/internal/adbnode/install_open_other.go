//go:build !unix

package adbnode

import (
	"errors"
	"os"
)

func openInstallFileNoFollow(path string) (*os.File, error) {
	lfi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if lfi.Mode()&os.ModeSymlink != 0 || !lfi.Mode().IsRegular() {
		return nil, errors.New("refused non-regular or symlink file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	lfi2, lerr := os.Lstat(path)
	ffi, ferr := f.Stat()
	if lerr != nil || ferr != nil || lfi2.Mode()&os.ModeSymlink != 0 || !ffi.Mode().IsRegular() || !os.SameFile(lfi2, ffi) {
		_ = f.Close()
		return nil, errors.New("refused non-regular or symlink file")
	}
	return f, nil
}
