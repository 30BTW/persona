package main

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"unicode/utf8"
)

// Bounds of the files this extension reads and writes. Each limit is checked on both sides: a read
// refuses a larger file, and the matching write refuses to produce one, so a file written here can
// always be read back by this version.
const (
	maxStateFileBytes     int64 = 16 << 20
	maxColdFileBytes      int64 = 32 << 20
	maxLocatorFileBytes   int64 = 64 << 10
	maxDiscoveryFileBytes int64 = 4 << 20
)

var (
	errNotRegularFile = errors.New("不是普通文件")
	errFileTooLarge   = errors.New("文件太大")
)

// withoutPath strips the host filesystem path from an OS path, link or syscall error while keeping
// its cause so errors.Is and errors.As keep working.
func withoutPath(err error) error {
	if err == nil {
		return nil
	}
	var pe *fs.PathError
	if errors.As(err, &pe) {
		if pe.Err != nil {
			return pe.Err
		}
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		if le.Err != nil {
			return le.Err
		}
	}
	var se *os.SyscallError
	if errors.As(err, &se) {
		if se.Err != nil {
			return se.Err
		}
	}
	return err
}

// openRegularFile opens path read-only only when it is a regular file that is not a symlink,
// directory, FIFO or device, and the opened descriptor still names the same file Lstat saw. On
// Unix the open is non-blocking and refuses a trailing symlink, so a file swapped for a FIFO
// cannot hang the caller. An atomic replacement between Lstat and open is retried so concurrent
// state writes do not look like a non-regular file. Errors never carry the host path.
func openRegularFile(path string) (*os.File, error) {
	var lastErr error
	for range 8 {
		info, err := os.Lstat(path)
		if err != nil {
			return nil, withoutPath(err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil, errNotRegularFile
		}
		f, err := os.OpenFile(path, os.O_RDONLY|openNoFollowFlag|openNonBlockFlag, 0)
		if err != nil {
			return nil, withoutPath(err)
		}
		opened, err := f.Stat()
		if err != nil {
			_ = f.Close()
			return nil, withoutPath(err)
		}
		if opened.Mode().IsRegular() && os.SameFile(info, opened) {
			return f, nil
		}
		_ = f.Close()
		if !opened.Mode().IsRegular() {
			return nil, errNotRegularFile
		}
		lastErr = errNotRegularFile
	}
	return nil, lastErr
}

// readRegularFileInfoBounded reads path only when it is a regular file of at most maxBytes bytes
// and returns the opened file's info, whose stamp names the bytes actually read. Errors never
// carry the host path.
func readRegularFileInfoBounded(path string, maxBytes int64) ([]byte, os.FileInfo, error) {
	f, err := openRegularFile(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, withoutPath(err)
	}
	if !info.Mode().IsRegular() {
		return nil, nil, errNotRegularFile
	}
	if info.Size() > maxBytes {
		return nil, nil, errFileTooLarge
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, nil, withoutPath(err)
	}
	if int64(len(raw)) > maxBytes {
		return nil, nil, errFileTooLarge
	}
	return raw, info, nil
}

// readRegularFileBounded reads path only when it is a regular file of at most maxBytes bytes.
// Errors never carry the host path.
func readRegularFileBounded(path string, maxBytes int64) ([]byte, error) {
	raw, _, err := readRegularFileInfoBounded(path, maxBytes)
	return raw, err
}

// readDiscoveryFileBounded reads a user configuration file that may legitimately be a symbolic
// link (a dotfiles checkout, say). It still refuses directories, FIFOs, devices and files above
// maxBytes, opens non-blocking and rechecks the opened descriptor, so a file swapped for a FIFO
// cannot hang the caller. Errors never carry the host path.
func readDiscoveryFileBounded(path string, maxBytes int64) ([]byte, error) {
	for range 8 {
		info, err := os.Stat(path)
		if err != nil {
			return nil, withoutPath(err)
		}
		if !info.Mode().IsRegular() {
			return nil, errNotRegularFile
		}
		if info.Size() > maxBytes {
			return nil, errFileTooLarge
		}
		f, err := os.OpenFile(path, os.O_RDONLY|openNonBlockFlag, 0)
		if err != nil {
			return nil, withoutPath(err)
		}
		opened, err := f.Stat()
		if err != nil {
			_ = f.Close()
			return nil, withoutPath(err)
		}
		if !opened.Mode().IsRegular() {
			_ = f.Close()
			return nil, errNotRegularFile
		}
		if !os.SameFile(info, opened) {
			_ = f.Close()
			continue
		}
		if opened.Size() > maxBytes {
			_ = f.Close()
			return nil, errFileTooLarge
		}
		raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
		_ = f.Close()
		if err != nil {
			return nil, withoutPath(err)
		}
		if int64(len(raw)) > maxBytes {
			return nil, errFileTooLarge
		}
		return raw, nil
	}
	return nil, errNotRegularFile
}

// tempBaseLimit keeps the temporary sibling's name well under NAME_MAX.
const tempBaseLimit = 180

func tempPattern(base string) string {
	if len(base) > tempBaseLimit {
		cut := tempBaseLimit
		for cut > 0 && !utf8.RuneStart(base[cut]) {
			cut--
		}
		if cut == 0 {
			base = "tmp"
		} else {
			base = base[:cut]
		}
	}
	return "." + base + ".*.tmp"
}

// checkAtomicTarget refuses a write target whose existing entry is a symlink or non-regular file,
// and an empty or special path name. Errors never carry the host path.
func checkAtomicTarget(path string) error {
	if path == "" {
		return errors.New("空文件路径")
	}
	base := filepath.Base(path)
	if base == "." || base == ".." || base == string(filepath.Separator) {
		return errors.New("文件路径不对")
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return errNotRegularFile
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return withoutPath(err)
	}
	return nil
}

// writeFileAtomicFile replaces path with data through a fresh temporary sibling in the same
// directory and a rename. An existing symlink or non-regular target is refused. Every failure
// removes the temporary file and leaves the existing file as it was. Errors never carry the host
// path.
func writeFileAtomicFile(path string, data []byte, perm os.FileMode) error {
	if err := checkAtomicTarget(path); err != nil {
		return err
	}
	base := filepath.Base(path)
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, tempPattern(base))
	if err != nil {
		return withoutPath(err)
	}
	tmpName := tmp.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(perm); err != nil {
		return withoutPath(err)
	}
	if _, err := tmp.Write(data); err != nil {
		return withoutPath(err)
	}
	if err := tmp.Sync(); err != nil {
		return withoutPath(err)
	}
	if err := tmp.Close(); err != nil {
		return withoutPath(err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return withoutPath(err)
	}
	renamed = true
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
