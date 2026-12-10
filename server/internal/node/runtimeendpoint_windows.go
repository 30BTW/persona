//go:build windows

package node

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"

	"github.com/nwverse/persona/server/internal/managerconf"
)

func publishRuntimePipe(path, name string) error {
	if !validRuntimePipeName(name) {
		return fmt.Errorf("invalid runtime pipe name %q", name)
	}
	dir := filepath.Dir(path)
	if err := EnsurePrivateDir(dir); err != nil {
		return err
	}
	unlock, err := managerconf.LockDir(dir)
	if err != nil {
		return err
	}
	defer unlock()
	sddl, err := currentUserOnlySDDL()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	acl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "runtime.pipe.tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	// The protected directory excludes other users; restrict the empty file before writing the pipe name.
	if err := windows.SetNamedSecurityInfo(f.Name(), windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		return err
	}
	if _, err := f.WriteString(name); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func clearRuntimePipe(path, name string) error {
	// Publication and compare/remove must share a cross-process lock during handover.
	unlock, err := managerconf.LockDir(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer unlock()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if string(data) != name || !validRuntimePipeName(name) {
		return nil
	}
	return os.Remove(path)
}
