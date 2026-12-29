package node

import (
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/node/machineops/local/fileinfo"
)

// fileChangeTime returns the platform change time used by the file Info sheet.
func fileChangeTime(info os.FileInfo) time.Time { return fileinfo.ChangeTime(info) }
