//go:build !linux

package kb

import "io/fs"

func directoryChange(fs.FileInfo) (uint64, int64) { return 0, 0 }
