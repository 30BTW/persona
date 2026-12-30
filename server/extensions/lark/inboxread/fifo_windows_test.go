//go:build windows

package inboxread

import "testing"

func requirePOSIXThreadTest(t *testing.T) {
	t.Skip("POSIX shell scripts and FIFOs")
}

func makeThreadTestFIFO(path string) error { return nil }
