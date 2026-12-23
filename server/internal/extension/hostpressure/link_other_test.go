//go:build !unix

package hostpressure

import (
	"os"
	"testing"
)

// checkSingleLink has no portable link count outside Unix; the rename-based write still replaces the name.
func checkSingleLink(*testing.T, os.FileInfo) {}
