//go:build unix

package inboxread

import (
	"syscall"
	"testing"
)

func requirePOSIXThreadTest(t *testing.T) {}

func makeThreadTestFIFO(path string) error { return syscall.Mkfifo(path, 0o600) }
