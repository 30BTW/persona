package node

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

	filelocal "github.com/nwverse/persona/server/internal/node/machineops/local"
	"github.com/nwverse/persona/server/internal/node/machineops/local/machinefile"
)

// maxFileBytes caps what the phone can pull in one request: a bigger text file comes in pages (`offset`, `next`).
const maxFileBytes = filelocal.MaxFileBytes

type fileReadDependencies = filelocal.FileReadDeps

// FileContent is a file read for the phone's file viewer (paths mentioned in a conversation).
type FileContent = filelocal.FileContent

// resolvePath turns a path as the conversation wrote it into one on this machine: ~ is the home, a relative path is
// in cwd. "" when there is nothing to resolve it against. Path bytes are kept intact (#4567).
func (n *Node) resolvePath(path, cwd string) string {
	return filelocal.ResolveExactPath(path, n.home, cwd)
}

// explainDenied turns macOS refusing a protected folder into what to do about it; other errors pass through. Who has
// to be given Full Disk Access depends on what started this node (launchedVia).
func explainDenied(path, home string, err error) error {
	if !errors.Is(err, fs.ErrPermission) {
		return err
	}
	exe, _ := os.Executable()
	via := launchedVia(os.Getenv)
	return machinefile.ExplainDeniedFor(path, home, via, fullDiskAccessProgram(via, home, os.Getenv("XPC_SERVICE_NAME"), exe), err)
}

// DirEntry is one row of the phone's file tree.
type DirEntry = filelocal.DirEntry

const maxDirEntries = filelocal.MaxDirEntries

// resolveDir turns a listing request's path (empty: cwd, ~/, relative to cwd) into the clean path shown to the app and
// the real path behind it, refused when the path guard says so.
func (n *Node) resolveDir(path, cwd string) (shown, real string, err error) {
	path = filelocal.ExpandExactPath(path, n.home, cwd)
	if path == "" {
		return "", "", fmt.Errorf("empty path")
	}
	real, err = n.realPath(filelocal.AbsLocal(path))
	if err != nil {
		return "", "", explainDenied(path, n.home, err)
	}
	return path, real, nil
}
