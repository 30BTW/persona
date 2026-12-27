//go:build windows

package fileinfo_test

import (
	"io/fs"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/machineops/local/fileinfo"
)

type stubWinFileInfo struct {
	sys any
}

func (s stubWinFileInfo) Name() string       { return "stub" }
func (s stubWinFileInfo) Size() int64        { return 0 }
func (s stubWinFileInfo) Mode() fs.FileMode  { return 0o644 }
func (s stubWinFileInfo) ModTime() time.Time { return time.Time{} }
func (s stubWinFileInfo) IsDir() bool        { return false }
func (s stubWinFileInfo) Sys() any           { return s.sys }

func TestSysWindowsBirthTimeValidity(t *testing.T) {
	zeroBirth := fileinfo.Sys(stubWinFileInfo{sys: &syscall.Win32FileAttributeData{}}, "")
	if zeroBirth.BirthKnown() || !zeroBirth.Birth().IsZero() {
		t.Fatalf("zero CreationTime must not set BirthKnown=true, got known=%v birth=%v", zeroBirth.BirthKnown(), zeroBirth.Birth())
	}

	ft := syscall.NsecToFiletime(time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC).UnixNano())
	validBirth := fileinfo.Sys(stubWinFileInfo{sys: &syscall.Win32FileAttributeData{CreationTime: ft}}, "")
	if !validBirth.BirthKnown() || validBirth.Birth().Year() != 2026 {
		t.Fatalf("valid CreationTime should set BirthKnown=true, got known=%v birth=%v", validBirth.BirthKnown(), validBirth.Birth())
	}

	if got := fileinfo.Sys(nil, ""); got.BirthKnown() {
		t.Fatalf("Sys(nil) should return zero Owner, got %+v", got)
	}
	var typedNil *syscall.Win32FileAttributeData
	if got := fileinfo.Sys(stubWinFileInfo{sys: typedNil}, ""); got.BirthKnown() {
		t.Fatalf("Sys(typed nil) should return zero Owner, got %+v", got)
	}
}
