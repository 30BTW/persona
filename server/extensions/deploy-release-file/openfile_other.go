//go:build !unix && !windows

package deployreleasefile

import (
	"errors"
	"os"
)

var (
	errLedgerSymlink    = errors.New("release ledger must not be a symlink")
	errLedgerNotRegular = errors.New("release ledger must be a regular file")
	errLedgerReplaced   = errors.New("release ledger changed during open")
)

func openLedgerFile(path string) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, errLedgerSymlink
	}
	if !info.Mode().IsRegular() {
		return nil, errLedgerNotRegular
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	openedInfo, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !openedInfo.Mode().IsRegular() {
		_ = f.Close()
		return nil, errLedgerNotRegular
	}
	if !os.SameFile(info, openedInfo) {
		_ = f.Close()
		if afterInfo, lerr := os.Lstat(path); lerr == nil && afterInfo.Mode()&os.ModeSymlink != 0 {
			return nil, errLedgerSymlink
		}
		return nil, errLedgerReplaced
	}
	return f, nil
}

func isSymlinkOpenError(err error) bool {
	return errors.Is(err, errLedgerSymlink)
}

func isNotRegularOpenError(err error) bool {
	return errors.Is(err, errLedgerNotRegular)
}
