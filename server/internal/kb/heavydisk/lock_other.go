//go:build !(linux || darwin || freebsd || netbsd || openbsd || dragonfly)

package heavydisk

import "os"

// CrossProcess reports whether the lock excludes other processes on this platform.
const CrossProcess = false

// tryLock takes nothing on disk where flock(2) does not exist: Lock still counts this process's holders.
func tryLock(string) (*os.File, error) { return nil, nil }

func unlock(*os.File) {}
