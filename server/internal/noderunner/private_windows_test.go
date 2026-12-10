package noderunner

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestRecordedRootWindowsKeepsLengthError(t *testing.T) {
	dir := filepath.Join(t.TempDir(), strings.Repeat("d", 90))
	t.Setenv("XDG_RUNTIME_DIR", dir)
	t.Setenv("LOCALAPPDATA", dir)
	if err := CheckSocketPaths(dir, "47000000-0000-4000-8000-0000000000a7"); !errors.Is(err, ErrSocketPathTooLong) {
		t.Fatalf("error=%v, want ErrSocketPathTooLong", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "run")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unusable root created state: %v", err)
	}
}

func TestPrivateWindowsDACL(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if privateRoot(dir) {
		t.Fatal("directory with inherited DACL accepted")
	}
	if err := privatePath(dir, true); err != nil {
		t.Fatal(err)
	}
	if !privateRoot(dir) {
		t.Fatal("private directory rejected")
	}
	sd, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	control, _, err := sd.Control()
	if err != nil {
		t.Fatal(err)
	}
	if control&windows.SE_DACL_PROTECTED == 0 {
		t.Fatal("directory still inherits the parent DACL")
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	if got := sd.String(); got != "D:P(A;OICI;FA;;;"+user.User.Sid.String()+")(A;OICI;FA;;;SY)" {
		t.Fatalf("unexpected DACL: %s", got)
	}
}
