package workspace

import (
	"os"

	"github.com/nwverse/persona/server/internal/node/machineops/local/machinefile"
)

// CheckName refuses what cannot be one file's name in a folder.
func CheckName(name string) error {
	return machinefile.CheckEntryName(name)
}

// InFolder is the path of name beside shown, as the app writes paths ("~/a/b" + "c" = "~/a/c").
func InFolder(dir, name string) string {
	return machinefile.InFolder(dir, name)
}

// FolderOf returns the parent directory of shown as the app spells paths.
func FolderOf(shown string) string {
	return machinefile.FolderOf(shown)
}

// IsSameOrSubdir reports whether dir is parent or a descendant of parent for a
// lexical separator comparison.
func IsSameOrSubdir(dir, parent string, sep byte) bool {
	return machinefile.IsSameOrSubdir(dir, parent, sep)
}

// SameRealDir reports whether two existing directory paths refer to the same directory (including
// case-mismatched paths on case-insensitive filesystems, Windows long paths, and mount/symlink aliases).
func SameRealDir(a, b string) bool {
	return machinefile.SameRealDir(a, b)
}

// DirIsSameOrSubdir reports whether dir is parent or a descendant of parent, combining lexical
// containment with an ancestor walk using os.SameFile so case-mismatched paths on case-insensitive
// filesystems (and mount aliases) cannot bypass self-move or self-copy guards.
func DirIsSameOrSubdir(dir, parent string, parentInfo os.FileInfo) bool {
	return machinefile.DirIsSameOrSubdir(dir, parent, parentInfo)
}
