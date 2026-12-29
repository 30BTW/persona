//go:build !linux && !darwin

package store

import "errors"

// diskFree is unavailable on platforms without statfs. The unpacked-size
// limit still bounds extraction; only the advisory free-space check is skipped.
func diskFree(string) (uint64, error) {
	return 0, errors.New("disk free is unavailable on this platform")
}
