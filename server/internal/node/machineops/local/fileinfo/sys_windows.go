//go:build windows

package fileinfo

import (
	"os"
	"syscall"
	"time"
)

// Sys: Windows has no owner or mode bits here (the client shows no permissions for a Windows
// computer), only a creation time when the filesystem stores one.
func Sys(info os.FileInfo, _ string) Owner {
	if info == nil {
		return Owner{}
	}
	d, ok := info.Sys().(*syscall.Win32FileAttributeData)
	if !ok || d == nil {
		return Owner{}
	}
	if d.CreationTime.HighDateTime == 0 && d.CreationTime.LowDateTime == 0 {
		return Owner{}
	}
	return Owner{birth: time.Unix(0, d.CreationTime.Nanoseconds()), birthKnown: true}
}

// ChangeTime is not exposed by the Windows attribute data used here.
func ChangeTime(os.FileInfo) time.Time { return time.Time{} }
