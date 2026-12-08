// Package managedworkspace handles Git sources, common directories and linked
// worktrees for Node-managed tasks.
//
//persona:layer application
package managedworkspace

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

var ErrSymlink = errors.New("symbolic link")

// NoLinks checks that an absolute path has no symlink components.
func NoLinks(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("invalid path")
	}
	next := filepath.VolumeName(path) + string(filepath.Separator)
	for _, part := range strings.Split(strings.TrimPrefix(path, next), string(filepath.Separator)) {
		if part == "" {
			continue
		}
		next = filepath.Join(next, part)
		st, err := os.Lstat(next)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return ErrSymlink
		}
	}
	return nil
}

// SamePath reports whether two absolute paths that differ at most in
// letter case name the same existing file. Git reports a worktree's top level
// with the stored spelling and lists it with the spelling it was created with;
// on a case-insensitive volume both are the same directory. Paths that differ
// in anything but case are never the same here, which keeps the layout checks
// as strict about symlinks, mounts and moved directories as an exact match.
func SamePath(a, b string) bool {
	if a == b {
		return true
	}
	if !strings.EqualFold(a, b) {
		return false
	}
	sa, err := os.Lstat(a)
	if err != nil {
		return false
	}
	sb, err := os.Lstat(b)
	return err == nil && os.SameFile(sa, sb)
}

// StillListed reports whether `git worktree list --porcelain` still
// names path, a checkout whose directory may already be gone. Git for Windows
// lists paths with forward slashes, so a listed path is compared in native
// form; nothing else about it is relaxed (#21550).
func StillListed(fields []string, path string) bool {
	return slices.ContainsFunc(fields, func(field string) bool {
		listed, ok := strings.CutPrefix(strings.TrimSpace(field), "worktree ")
		return ok && listed != "" && filepath.Clean(filepath.FromSlash(listed)) == path
	})
}
