package node

import (
	"github.com/nwverse/persona/server/internal/node/nodekit"
)

// errFileChanged: the file is not at the revision a download (or a transfer) pinned. The canonical sentinel lives in
// node/nodekit so the computer-use browser downloads return the identical wire error; this alias keeps the node root's
// file-transfer call sites and errors.Is checks on the same pointer.
var errFileChanged = nodekit.ErrFileChanged
