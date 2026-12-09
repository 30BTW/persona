//go:build !unix

package node

import (
	"errors"
	"os"
)

var errTargetCacheUnsupported = errors.New("worktree target cache requires unix filesystem locking")

func acquireTargetCacheLock(string) (func(), error) { return nil, errTargetCacheUnsupported }

func tryAcquireTargetCacheLock(string) (func(), bool, error) {
	return nil, false, errTargetCacheUnsupported
}

func sameFilesystemDevice(string, string) bool { return false }

func availableDiskBytes(string) (uint64, error) { return 0, errTargetCacheUnsupported }

func fileDevIno(os.FileInfo) (uint64, uint64, bool) { return 0, 0, false }

func fileDiskStat(os.FileInfo) (uint64, uint64, uint64, int64, bool) { return 0, 0, 0, 0, false }
