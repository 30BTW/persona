//go:build !(linux || darwin || freebsd || netbsd || openbsd || dragonfly)

package causaltrace

import "sync"

var sampleMu sync.Mutex

func lockSampleDir(string) (func(), error) {
	sampleMu.Lock()
	return sampleMu.Unlock, nil
}
