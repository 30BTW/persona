//go:build !darwin && !linux

package ossandbox

import "io/fs"

func singleFileLink(fs.FileInfo) bool { return false }
