//go:build darwin

package fileinfo

import (
	"os"
	"syscall"
	"time"
)

func hasDarwinBirthTime(ts syscall.Timespec) bool {
	if ts.Sec == 0 && ts.Nsec == 0 {
		return false
	}
	if ts.Sec == -1 && ts.Nsec == 0 {
		return false
	}
	return true
}

// Sys reads the owner, status change time and the creation time macOS keeps for files on volumes that store one.
func Sys(info os.FileInfo, _ string) Owner {
	if info == nil {
		return Owner{}
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return Owner{}
	}
	o := Owner{uid: int(st.Uid), gid: int(st.Gid), ok: true, changeTime: ChangeTime(info)}
	if hasDarwinBirthTime(st.Birthtimespec) {
		o.birth, o.birthKnown = time.Unix(st.Birthtimespec.Unix()), true
	}
	return o
}

// ChangeTime is the ctime from stat.
func ChangeTime(info os.FileInfo) time.Time {
	if info == nil {
		return time.Time{}
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st != nil {
		return time.Unix(st.Ctimespec.Unix())
	}
	return time.Time{}
}
