package node

import (
	"context"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/workspace/gitops"
)

const maxGitStat = 300

// gitSignature is a hash of `git status` for cwd plus the times of the files it
// lists. Not a repository, or git failing, is a signature of its own.
func (n *Node) gitSignature(ctx context.Context, cwd string) string {
	dir, err := gitopsService(n).GitDir(cwd)
	if err != nil {
		return "err"
	}
	root, err := gitTimed(ctx, dir, 5*time.Second, "rev-parse", "--show-toplevel")
	if err != nil {
		return "none"
	}
	root = strings.TrimSpace(root)
	out, err := gitTimed(ctx, root, 8*time.Second, "status", "--porcelain=v2", "--branch", "-z", "--untracked-files=all")
	if err != nil {
		return "err"
	}
	h := fnv.New64a()
	h.Write([]byte(out))
	var st gitops.GitStatus
	for i, f := range gitops.ParseStatusV2(out, &st) {
		if i >= maxGitStat {
			break
		}
		if info, err := os.Lstat(filepath.Join(root, f.Path)); err == nil {
			fmt.Fprintf(h, "%s\x00%d\x00%d\x00", f.Path, info.Size(), info.ModTime().UnixNano())
		}
	}
	return fmt.Sprintf("%x", h.Sum64())
}
