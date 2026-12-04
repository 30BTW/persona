//go:build !windows

package node

import (
	"os"
	"path/filepath"
)

func prepareNodeSocketDir(path string) error {
	return os.MkdirAll(filepath.Dir(path), 0o700)
}

func verifyNodeSocketDACL(string) error { return nil }
