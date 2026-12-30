package node

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
	filelocal "github.com/nwverse/persona/server/internal/node/machineops/local"
	"github.com/nwverse/persona/server/internal/node/workspace"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// What an Agent's file transfer reads on the computer it sends from (file.pack, docs/protocol/file-transfer.md
// "Agents and the assistant"): a file as it is, or a folder zipped into a temporary file, each with the SHA-256 of
// the bytes the manager will stream (file.chunk) to the other computer, which checks it before the file gets its
// name (upload.go). Both go through the read guard (pathguard.go) and, on top of it, refuse credentials by name
// wherever they are (identity.TransferSecretName): a named one is refused, one inside a folder is left out and
// counted. Links inside a folder are not carried (they would lead elsewhere on the other computer, or nowhere).

// packBase is where file.pack keeps the folders' zips, one temporary folder each (p-*).
func packBase() string { return filepath.Join(os.TempDir(), "persona-transfers") }

// errTransferSecret refuses a credential by its name.
func errTransferSecret(shown string) error {
	return &rpc.Error{Code: proto.CodeTransferSecret, Message: fmt.Sprintf("%s looks like a credential (by its name) and is not sent between computers", shown)}
}

// The methods, from the node's method table (node_methods.go): neither is bound to a session.
func init() {
	nodeRPC(proto.MethodFilePack, (*Node).filePack)
	nodeRPC(proto.MethodFilePackDone, (*Node).filePackDone)
}

// filePackDoneParams is file.pack.done's request: the zip file.pack answered.
type filePackDoneParams struct {
	Path string `json:"path"`
}

// filePackDone removes a folder's zip once it was sent (or not).
func (n *Node) filePackDone(_ context.Context, p filePackDoneParams) (map[string]any, error) {
	if err := removePack(p.Path); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

// filePack prepares the file or folder p names for sending.
func (n *Node) filePack(ctx context.Context, p proto.FilePackRequest) (*proto.FilePack, error) {
	shown := p.Path
	asked := n.resolvePath(shown, p.Cwd)
	if asked == "" {
		return nil, errors.New("the path must be absolute or start with ~/")
	}
	if identity.TransferSecretPath(filepath.ToSlash(asked)) {
		return nil, errTransferSecret(shown)
	}
	real, err := n.realPath(filelocal.AbsLocal(asked))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, errNotFound(shown)
		}
		return nil, explainDenied(asked, n.home, err)
	}
	if err := n.offLimitsResolved(real); err != nil {
		return nil, err
	}
	if identity.TransferSecretPath(filepath.ToSlash(real)) { // a link with an innocent name to a key
		return nil, errTransferSecret(shown)
	}
	st, err := os.Lstat(real)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, errNotFound(shown)
		}
		return nil, explainDenied(asked, n.home, err)
	}
	switch {
	case st.Mode().IsRegular():
		return n.packFile(ctx, asked, real, st)
	case st.IsDir() && (isHome(fold(real), n.home) || filepath.Dir(real) == real || n.home != "" && isHomeUnder(real, n.home)):
		return nil, fmt.Errorf("%s holds the whole home folder: name a folder in it", shown)
	case st.IsDir():
		return n.packDir(ctx, asked, real)
	}
	return nil, fmt.Errorf("%s is neither a file nor a folder", shown)
}

// isHomeUnder: dir is a folder above the home (the home is in it).
func isHomeUnder(dir, home string) bool {
	for _, h := range []string{home, realHome(home)} {
		if h != "" && strings.HasPrefix(fold(filepath.Clean(h)), fold(filepath.Clean(dir))+"/") {
			return true
		}
	}
	return false
}

// packFile hashes a file to send as it is; a file that changes while it is read is refused (try again).
func (n *Node) packFile(ctx context.Context, asked, real string, info os.FileInfo) (*proto.FilePack, error) {
	if identity.InICloud(real) {
		return nil, errICloud
	}
	return workspace.PackFile(ctx, asked, real, info, func(err error) error {
		return explainDenied(asked, n.home, err)
	})
}

// packDir zips the folder real into a temporary file under its own name.
func (n *Node) packDir(ctx context.Context, asked, real string) (*proto.FilePack, error) {
	name := filepath.Base(asked)
	if name == "" || name == "." || name == string(filepath.Separator) {
		name = "folder"
	}
	return workspace.PackDir(ctx, packBase(), asked, real, name, filelocal.CleanUploadNameForOS(name, runtime.GOOS == "windows"), filelocal.CopyMaxFiles, filelocal.CopyMaxBytes, n.offLimitsResolved, func(err error) error {
		return explainDenied(asked, n.home, err)
	})
}

// removePack removes a folder's zip file.pack made, with its temporary folder; any other path is refused.
func removePack(p string) error {
	base := packBase()
	rel, err := filepath.Rel(base, filepath.Clean(p))
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if err != nil || !filepath.IsAbs(p) || len(parts) != 2 || !strings.HasPrefix(parts[0], "p-") {
		return fmt.Errorf("%s is not a zip file.pack made", p)
	}
	return os.RemoveAll(filepath.Join(base, parts[0]))
}
