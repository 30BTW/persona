//go:build darwin

package fileinfo_test

import (
	"io/fs"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/machineops/local/fileinfo"
)

type stubFileInfo struct {
	sys any
}

func (s stubFileInfo) Name() string       { return "stub" }
func (s stubFileInfo) Size() int64        { return 0 }
func (s stubFileInfo) Mode() fs.FileMode  { return 0o644 }
func (s stubFileInfo) ModTime() time.Time { return time.Time{} }
func (s stubFileInfo) IsDir() bool        { return false }
func (s stubFileInfo) Sys() any           { return s.sys }

func TestSysDarwinBirthTimeValidity(t *testing.T) {
	zeroBirth := fileinfo.Sys(stubFileInfo{sys: &syscall.Stat_t{
		Uid:           501,
		Gid:           20,
		Ctimespec:     syscall.Timespec{Sec: 1700000000},
		Birthtimespec: syscall.Timespec{Sec: 0, Nsec: 0},
	}}, "")
	if !zeroBirth.OK() || zeroBirth.UID() != 501 || zeroBirth.GID() != 20 {
		t.Fatalf("expected valid uid/gid metadata, got %+v", zeroBirth)
	}
	if zeroBirth.BirthKnown() || !zeroBirth.Birth().IsZero() {
		t.Fatalf("zero Birthtimespec must not set BirthKnown=true, got known=%v birth=%v", zeroBirth.BirthKnown(), zeroBirth.Birth())
	}

	negBirth := fileinfo.Sys(stubFileInfo{sys: &syscall.Stat_t{
		Uid:           501,
		Gid:           20,
		Birthtimespec: syscall.Timespec{Sec: -1, Nsec: 0},
	}}, "")
	if negBirth.BirthKnown() || !negBirth.Birth().IsZero() {
		t.Fatalf("negative Birthtimespec must not set BirthKnown=true, got known=%v birth=%v", negBirth.BirthKnown(), negBirth.Birth())
	}

	validBirth := fileinfo.Sys(stubFileInfo{sys: &syscall.Stat_t{
		Uid:           501,
		Gid:           20,
		Birthtimespec: syscall.Timespec{Sec: 1700000000, Nsec: 500},
	}}, "")
	if !validBirth.BirthKnown() || validBirth.Birth().Unix() != 1700000000 {
		t.Fatalf("valid Birthtimespec should set BirthKnown=true, got known=%v birth=%v", validBirth.BirthKnown(), validBirth.Birth())
	}

	preEpochSec := time.Date(1960, 6, 15, 0, 0, 0, 0, time.UTC).Unix()
	preEpochBirth := fileinfo.Sys(stubFileInfo{sys: &syscall.Stat_t{
		Uid:           501,
		Gid:           20,
		Birthtimespec: syscall.Timespec{Sec: preEpochSec, Nsec: 0},
	}}, "")
	if !preEpochBirth.BirthKnown() || preEpochBirth.Birth().UTC().Year() != 1960 {
		t.Fatalf("valid pre-1970 Birthtimespec must preserve BirthKnown=true, got known=%v birth=%v", preEpochBirth.BirthKnown(), preEpochBirth.Birth())
	}

	if got := fileinfo.Sys(nil, ""); got.OK() {
		t.Fatalf("Sys(nil) should return zero Owner, got %+v", got)
	}
	if got := fileinfo.ChangeTime(nil); !got.IsZero() {
		t.Fatalf("ChangeTime(nil) should return zero time, got %v", got)
	}
	var typedNil *syscall.Stat_t
	if got := fileinfo.Sys(stubFileInfo{sys: typedNil}, ""); got.OK() {
		t.Fatalf("Sys(typed nil *Stat_t) should return zero Owner, got %+v", got)
	}
}
