//go:build darwin

package larkgate

import (
	"os"
	"syscall"
	"time"
)

const SfDataless = 0x40000000

func Dataless(st os.FileInfo) bool {
	s, ok := st.Sys().(*syscall.Stat_t)
	return ok && s.Flags&SfDataless != 0
}

// FileInfoSys: the owner, the status change time and the creation time macOS keeps for every file.
func FileInfoSys(info os.FileInfo, _ string) FileOwner {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return FileOwner{}
	}
	return FileOwner{UID: int(st.Uid), GID: int(st.Gid), OK: true,
		Ctime: FileChangeTime(info), Birth: time.Unix(st.Birthtimespec.Unix()), BirthKnown: true}
}

func FileChangeTime(info os.FileInfo) time.Time {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return time.Unix(st.Ctimespec.Unix())
	}
	return time.Time{}
}
