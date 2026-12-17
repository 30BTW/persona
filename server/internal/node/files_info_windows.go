//go:build windows

package node

import (
	"os"
	"syscall"
	"time"
)

// fileInfoSys: Windows has no owner or mode bits here (the client shows no permissions for a Windows computer), only a
// creation time.
func fileInfoSys(info os.FileInfo, _ string) fileOwner {
	d, ok := info.Sys().(*syscall.Win32FileAttributeData)
	if !ok {
		return fileOwner{}
	}
	return fileOwner{Birth: time.Unix(0, d.CreationTime.Nanoseconds()), BirthKnown: true}
}

func fileChangeTime(os.FileInfo) time.Time { return time.Time{} }
