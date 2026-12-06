package node

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// resolveCodexRolloutPath checks path and, when a .jsonl path is missing on disk, its compressed .jsonl.zst
// counterpart in a single stat before falling back to a rollout directory lookup.
func resolveCodexRolloutPath(path string, pass *codexListPass) (string, error) {
	if path == "" {
		return "", os.ErrNotExist
	}
	if _, err := pass.stat(path); err == nil {
		return path, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if strings.HasSuffix(path, ".jsonl") {
		zst := path + ".zst"
		if _, err := pass.stat(zst); err == nil {
			return zst, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	return "", os.ErrNotExist
}

// The registry remembers routing identities, not whether a conversation is still
// listed. Reconcile moved rollouts before consulting stale Desktop/remote caches.
// Keep archived transcripts addressable by ID without advertising them as agents.
// pass (codexListPass) keeps the stat for the row and each directory's resolved path for the threads beside it.
func (n *Node) listedCodexSource(id string, src codexSource, pass *codexListPass) (codexSource, bool) {
	origPath := src.path
	if src.path != "" {
		resolved, err := resolveCodexRolloutPath(src.path, pass)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				n.logf("codex inventory: stat %s: %v", src.thread, err)
				return src, true
			}
			src.path = rolloutPathIn(src.home, src.thread, pass)
		} else {
			src.path = resolved
		}
	} else {
		src.path = rolloutPathIn(src.home, src.thread, pass)
	}
	if pass.homeUnavailable(src.home) {
		return src, false
	}
	// A missed path during refresh is inconclusive. Keep the registry path for revalidation on the next pass.
	if src.path != origPath && (src.path != "" || !pass.refreshingRollouts(src.home)) {
		n.cacheCodexSourcePath(id, origPath, src.path)
	}
	if src.path != "" {
		return src, pass.realPath(filepath.Dir(src.path)) != filepath.Join(src.home, "archived_sessions")
	}
	// A live app-server thread may not have written a rollout yet. A remembered
	// identity alone (after deletion or disconnection) is not an offline session.
	if _, _, err := n.codexOwner(id); err != errCodexNoOwner {
		return src, true
	}
	// Nor is one without a rollout, unless the Codex App's sidebar lists it and its database has it (codex_appdb.go).
	_, app := codexAppThreadOfIn(src, pass)
	return src, app
}
