//go:build darwin

package larkgate

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

type withoutDarwinStat struct{ os.FileInfo }

func (withoutDarwinStat) Sys() any { return nil }

func TestDarwinDownloadOwner(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "attachment")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	st := info.Sys().(*syscall.Stat_t)
	owner := FileInfoSys(info, path)
	if !owner.OK || owner.UID != int(st.Uid) || owner.GID != int(st.Gid) ||
		!owner.Ctime.Equal(time.Unix(st.Ctimespec.Unix())) ||
		!owner.BirthKnown || !owner.Birth.Equal(time.Unix(st.Birthtimespec.Unix())) {
		t.Error("owner and timestamps must come from the supplied stat")
	}
	if !SafeLarkCLITempOutput(path) {
		t.Error("a private file and directory owned by the caller should be eligible")
	}
	if SafeLarkCLITempOutputForUID(path, os.Geteuid()+1, FileInfoSys) {
		t.Error("a different caller must not inherit the owner's access")
	}
	unknown := withoutDarwinStat{info}
	if FileInfoSys(unknown, path) != (FileOwner{}) || !FileChangeTime(unknown).IsZero() {
		t.Error("do not infer missing ownership or timestamps from the path")
	}
}
