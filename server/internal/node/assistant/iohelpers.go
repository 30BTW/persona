package assistant

import (
	"bytes"
	"os"

	"github.com/nwverse/persona/server/internal/localpath"
)

// WriteIfChanged writes b to path atomically (0600) unless it already holds b.
// It mirrors the node root helper so moved assistant modules keep identical
// write semantics without importing the root package.
func WriteIfChanged(path string, b []byte) error {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, b) {
		return nil
	}
	return writeFileAtomic(path, b)
}

// writeFileAtomic writes b through the shared local-path atomic writer.
func writeFileAtomic(path string, b []byte) error {
	return localpath.WriteAtomic(path, bytes.NewReader(b))
}
