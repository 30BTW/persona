package workspace

import (
	"errors"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ReadMissing is the error of a method that reads what a client asked for (file.read, file.chunk, thumbnails, the
// listings, the Files page's reads) as it goes back to the hub: when that path, or a folder above it, is not there,
// proto.CodeNotFound with the same words, which the hub answers as 404 not_found and the apps show as a file that is
// gone, not as a service that failed (#18227). Any other error is err.
func ReadMissing(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return &rpc.Error{Code: proto.CodeNotFound, Message: err.Error()}
	}
	return err
}

// maxReadRoots is how many folders one read may be confined to (InsideVisible).
const maxReadRoots = 8

// InsideVisible reports whether a client may read path (absolute and clean, links not followed) when it confines the
// read to roots (file/download's within, docs/protocol/protocol.md): path lies below one of roots, and the file it
// names with links followed (real) lies below one of roots with links followed, each with no folder or file name
// below that root starting with a dot, and the real file keeps path's extension. A root that is, with links followed,
// the computer's home folder (home), the file system's root or a folder above home confines to the files directly in
// it, on both sides, so a link beside the file cannot reach a subfolder; so does every root when home is unknown ("" or
// not followable). No roots: nothing is confined (true). A root that is not absolute, more than maxReadRoots, or a
// path real cannot follow: false.
func InsideVisible(path string, roots []string, home string, real func(string) (string, error)) bool {
	if len(roots) == 0 {
		return true
	}
	if len(roots) > maxReadRoots || !filepath.IsAbs(path) {
		return false
	}
	file, err := real(path)
	if err != nil || !strings.EqualFold(filepath.Ext(path), filepath.Ext(file)) {
		return false
	}
	realHome := ""
	if home != "" {
		if h, err := real(home); err == nil {
			realHome = h
		}
	}
	asked, followed := false, false
	for _, root := range roots {
		if !filepath.IsAbs(root) {
			return false
		}
		root = filepath.Clean(root)
		realRoot, err := real(root)
		direct := err != nil || wideFolder(realRoot, realHome)
		asked = asked || visibleBelow(root, path, direct)
		if err == nil {
			followed = followed || visibleBelow(realRoot, file, direct)
		}
	}
	return asked && followed
}

// wideFolder reports whether dir (links followed) is the file system's root, home or a folder above home; with home
// unknown (""), every folder is. Names compare case-insensitively, as macOS's and Windows' default file systems do
// (the node's own guard folds them too); on a case-sensitive file system that only counts more folders as wide.
func wideFolder(dir, home string) bool {
	if home == "" || filepath.Dir(dir) == dir {
		return true
	}
	d, h := strings.ToLower(filepath.Clean(dir)), strings.ToLower(filepath.Clean(home))
	return d == h || strings.HasPrefix(h, d+string(filepath.Separator))
}

// visibleBelow reports whether p lies below dir with no name on the way there, p's own included, starting with a
// dot (so no "..", no .git, no .env); direct: only directly in dir.
func visibleBelow(dir, p string, direct bool) bool {
	rel, err := filepath.Rel(dir, p)
	if err != nil || rel == "." {
		return false
	}
	names := strings.Split(rel, string(filepath.Separator))
	if direct && len(names) != 1 {
		return false
	}
	for _, name := range names {
		if name == "" || strings.HasPrefix(name, ".") {
			return false
		}
	}
	return true
}
