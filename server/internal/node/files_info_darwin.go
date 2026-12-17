//go:build darwin

package node

import (
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/larkgate"
)

func fileInfoSys(info os.FileInfo, path string) fileOwner {
	return larkgate.FileInfoSys(info, path)
}

func fileChangeTime(info os.FileInfo) time.Time {
	return larkgate.FileChangeTime(info)
}
