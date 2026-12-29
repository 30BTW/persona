package node

import (
	"os"
	"path/filepath"
)

// zipTempBase is the fixed download-zip staging directory. The literal stays
// in this file for the archguard temp-name allowlist
// (TestNoFixedNamesUnderTempDir); the zip engine reaches it through the host.
func zipTempBase() string { return filepath.Join(os.TempDir(), "persona-zips") }
