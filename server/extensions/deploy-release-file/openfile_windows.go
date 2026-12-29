//go:build windows

package deployreleasefile

import (
	"errors"
	"os"
	"syscall"
)

var (
	errLedgerSymlink    = errors.New("release ledger must not be a symlink")
	errLedgerNotRegular = errors.New("release ledger must be a regular file")
)

// openLedgerFile opens path atomically without following symlinks or other
// reparse points, and rejects directories, named pipes, and device handles.
func openLedgerFile(path string) (*os.File, error) {
	pathPtr, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	const shareMode = syscall.FILE_SHARE_READ | syscall.FILE_SHARE_WRITE | syscall.FILE_SHARE_DELETE
	const flags = syscall.FILE_ATTRIBUTE_NORMAL | syscall.FILE_FLAG_OPEN_REPARSE_POINT | syscall.FILE_FLAG_BACKUP_SEMANTICS
	h, err := syscall.CreateFile(pathPtr, syscall.GENERIC_READ, shareMode, nil, syscall.OPEN_EXISTING, flags, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	ft, err := syscall.GetFileType(h)
	if err != nil || ft != syscall.FILE_TYPE_DISK {
		_ = syscall.CloseHandle(h)
		return nil, errLedgerNotRegular
	}
	var info syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(h, &info); err != nil {
		_ = syscall.CloseHandle(h)
		return nil, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	if info.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		_ = syscall.CloseHandle(h)
		return nil, errLedgerSymlink
	}
	if info.FileAttributes&syscall.FILE_ATTRIBUTE_DIRECTORY != 0 {
		_ = syscall.CloseHandle(h)
		return nil, errLedgerNotRegular
	}
	return os.NewFile(uintptr(h), path), nil
}

func isSymlinkOpenError(err error) bool {
	return errors.Is(err, errLedgerSymlink)
}

func isNotRegularOpenError(err error) bool {
	return errors.Is(err, errLedgerNotRegular)
}
