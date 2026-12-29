//go:build !windows

package local

import "errors"

// toRecycleBin and RecycledAt are Windows' (trash_windows.go); RestoreOne asks
// for them only there.
func toRecycleBin(real, shown string, _ func(string, string) error) (string, error) {
	return "", errors.ErrUnsupported
}

func RecycledAt(real, name string) (item, info string, err error) {
	return "", "", errors.ErrUnsupported
}
