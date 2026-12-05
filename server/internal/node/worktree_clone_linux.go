package node

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// platformCloneEntry clones with `cp -a --reflink=auto`, but only once a FICLONE ioctl from one of the entry's own
// files into the destination folder has worked: Btrfs, XFS with reflink, bcachefs, OpenZFS 2.2 with block cloning.
// On a file system that cannot (ext4, another device) --reflink=auto would copy every byte, so the entry is
// errCloneUnsupported instead. A cp that fails leaves nothing behind.
func platformCloneEntry(ctx context.Context, srcDir, destDir, name string) error {
	src, dest := filepath.Join(srcDir, name), filepath.Join(destDir, name)
	if err := reflinkProbe(src, destDir); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "cp", "-a", "--reflink=auto", "-T", "--", src, dest)
	if out, err := cmd.CombinedOutput(); err != nil {
		_ = os.RemoveAll(dest) // nothing was there before (cloneWorktreeCaches checked)
		return fmt.Errorf("cp: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// reflinkProbe clones the first regular file under src (src itself when it is one) into a temporary file in destDir
// and removes it again: nil when that worked or there is no file to copy, errCloneUnsupported when the file system
// refused.
func reflinkProbe(src, destDir string) error {
	sample := ""
	seen := 0
	_ = filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if seen++; seen > 10000 {
			return filepath.SkipAll
		}
		if d.Type().IsRegular() {
			sample = p
			return filepath.SkipAll
		}
		return nil
	})
	if sample == "" {
		return nil // folders and links only: cp copies no data
	}
	in, err := os.Open(sample)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(destDir, ".worktreeclone-probe-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if err := unix.IoctlFileClone(int(tmp.Fd()), int(in.Fd())); err != nil {
		if errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EXDEV) || errors.Is(err, unix.EINVAL) ||
			errors.Is(err, unix.ENOTTY) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EBADF) {
			return errCloneUnsupported
		}
		return err
	}
	return nil
}
