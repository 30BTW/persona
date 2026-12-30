package kb

import (
	"io/fs"
	"syscall"
)

// Directory links also track child directories on filesystems that support
// it. ctime covers renames even if a writer restores the modification time.
func directoryChange(info fs.FileInfo) (uint64, int64) {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Nlink), st.Ctim.Nano()
	}
	return 0, 0
}
