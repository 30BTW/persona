//go:build !unix

package node

import "errors"

var errTargetCacheUnsupported = errors.New("worktree target cache requires unix filesystem locking")

func acquireTargetCacheLock(string) (func(), error) { return nil, errTargetCacheUnsupported }

func tryAcquireTargetCacheLock(string) (func(), bool, error) {
	return nil, false, errTargetCacheUnsupported
}

func sameFilesystemDevice(string, string) bool { return false }
