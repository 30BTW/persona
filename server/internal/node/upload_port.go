package node

import (
	"crypto/rand"
	"encoding/hex"

	filelocal "github.com/nwverse/persona/server/internal/node/machineops/local"
	"github.com/nwverse/persona/server/internal/node/workspace"
)

// uploadFS bridges the upload owner's filesystem commit operations to the
// shared workspace helpers and the node's live path guard.
type uploadFS struct{}

var _ filelocal.UploadFS = uploadFS{}

func (uploadFS) RenamePart(from, to string, noReplace bool) error {
	return workspace.RenameUpload(from, to, noReplace)
}

func (uploadFS) UnpackStaging(zipPath, dir string) (string, int, int, error) {
	return workspace.UnpackStaging(zipPath, dir)
}

func (uploadFS) PlaceUnpacked(staging, dir, name, conflict string, check func(string) error) (string, error) {
	return workspace.PlaceUnpacked(staging, dir, name, conflict, check)
}

// uploadOwner is the connection's Files upload registry. It is constructed on
// first use so tests that build a bare Node keep working; the registry itself
// lives in machineops/local, not in the node package.
func (n *Node) uploadOwner() *filelocal.Uploads {
	n.uploadsOnce.Do(func() {
		n.uploads = filelocal.NewUploads(uploadFS{})
	})
	return n.uploads
}

// randHex returns n random bytes encoded as lowercase hex.
func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
