//go:build !unix

package office

import (
	"errors"
	"fmt"
	"os"
)

// probeOutputTarget checks whether abs is an existing writable regular file
// and verifies the opened descriptor still refers to that regular file.
func probeOutputTarget(abs string) (*os.FileMode, error) {
	st, err := os.Lstat(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if st.IsDir() {
		return nil, fmt.Errorf("%s is a directory", abs)
	}
	if !st.Mode().IsRegular() {
		return nil, nil
	}
	f, err := os.OpenFile(abs, os.O_WRONLY, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || !os.SameFile(st, fi) {
		return nil, nil
	}
	perm := fi.Mode().Perm()
	return &perm, nil
}
