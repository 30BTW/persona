package node

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/checkpointrewind"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/node/workspace/gitops"
)

// gitopsDeps is the node root's implementation of gitops.Deps: it connects the moved Git orchestration to the live
// Node's home, path guard, trusted repository-adapter registry, GitHub CLI lookup and delivery-aware refusal. The Git
// command bodies themselves live in node/workspace/gitops.
type gitopsDeps struct{ n *Node }

func (d gitopsDeps) Home() string {
	if d.n == nil {
		return ""
	}
	return d.n.home
}

// GuardRepoPath keeps the historical git.go body: a relative path joins the repository root, then the node path guard
// refuses iCloud/off-limits resolutions with the same sentinels.
func (d gitopsDeps) GuardRepoPath(root, path string) error {
	p := path
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	if _, err := d.n.realPath(filepath.Clean(p)); errors.Is(err, localpath.ErrOffLimits) || errors.Is(err, errICloud) {
		return err
	}
	return nil
}

func (d gitopsDeps) Adapters() gitops.PRAdapterPort { return d.n.repoAdapters }

func (d gitopsDeps) LookGH() (string, error) { return ghLookPath() }

func (d gitopsDeps) GHMissing(err error) string { return ghMissing(err) }

func (d gitopsDeps) Refuse(code, message string) error { return refusal(code, message, nil) }

func (d gitopsDeps) CheckpointRefs(ctx context.Context, root, session string) ([]gitops.CheckpointRef, error) {
	refs, err := checkpointrewind.Refs(ctx, localws.EnvGit{}.Git, root, session)
	if err != nil {
		return nil, err
	}
	out := make([]gitops.CheckpointRef, len(refs))
	for i, r := range refs {
		out[i] = gitops.NewCheckpointRef(r.Ref, r.Hash, r.Turn)
	}
	return out, nil
}

// gitopsService builds a Service bound to n. The Service holds no per-Node state beyond Deps, so constructing it per
// call keeps the Node struct unchanged.
func gitopsService(n *Node) *gitops.Service { return gitops.New(gitopsDeps{n: n}) }
