//go:build windows

package local

import (
	"strings"

	"golang.org/x/sys/windows"
)

// openWorkspaceDirectory follows junctions through the Windows file API when EvalSymlinks fails.
func openWorkspaceDirectory(path string) string {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return ""
	}
	h, err := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)

	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil || info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return ""
	}
	return FinalPath(h)
}

// FinalPath is the path Windows resolves for an open handle, without the \\?\ prefix.
func FinalPath(h windows.Handle) string {
	buf := make([]uint16, windows.MAX_PATH)
	for {
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
		if err != nil {
			return ""
		}
		if int(n) < len(buf) {
			p := windows.UTF16ToString(buf[:n])
			if rest, ok := strings.CutPrefix(p, `\\?\UNC\`); ok {
				return `\\` + rest
			}
			return strings.TrimPrefix(p, `\\?\`)
		}
		if n > 1<<15 {
			return ""
		}
		buf = make([]uint16, n+1)
	}
}
