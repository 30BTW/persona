package main

import (
	"errors"
	"io"
	"os"
)

// errStateUnsafe marks a state path that is a symbolic link or another special
// file rather than a regular file in the extension's own data directory.
var errStateUnsafe = errors.New("state file is not a regular file")

var errStateTooLarge = errors.New("state file is too large")

// readStateFile reads path through a TOCTOU-safe sequence: Lstat rejects links
// and special files up front, the opened handle is re-checked against the same
// inode, and the body is bounded to stateMaxBytes+1.
func readStateFile(file string) ([]byte, error) {
	linfo, err := os.Lstat(file)
	if err != nil {
		return nil, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
		return nil, errStateUnsafe
	}
	if linfo.Size() > stateMaxBytes {
		return nil, errStateTooLarge
	}
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	finfo, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !finfo.Mode().IsRegular() || !os.SameFile(linfo, finfo) {
		return nil, errStateUnsafe
	}
	if finfo.Size() > stateMaxBytes {
		return nil, errStateTooLarge
	}
	raw, err := io.ReadAll(io.LimitReader(f, stateMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > stateMaxBytes {
		return nil, errStateTooLarge
	}
	return raw, nil
}

// readState decodes the JSON in file into a new T. A missing file gives the zero
// value and is not logged. One that exists but cannot be read or parsed is
// renamed to <file>.corrupt (replacing an older one) and logged, and gives the
// zero value too: the next save would otherwise replace what it held with only
// that change (#274).
func readState[T any](file string, logf func(string, ...any)) (T, bool) {
	var v T
	raw, err := readStateFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return v, false
	}
	if err == nil {
		if err = decodeStateJSON(raw, &v); err == nil {
			return v, true
		}
		var zero T
		v = zero // a type error leaves part of the file decoded
	}
	if rerr := os.Rename(file, file+".corrupt"); rerr != nil {
		logf("state: %s unreadable (%v), and it could not be moved aside: %v", file, err, rerr)
	} else {
		logf("state: %s unreadable (%v), moved to %s.corrupt", file, err, file)
	}
	return v, false
}
