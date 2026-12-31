// Wave 12-2 rewind branch cores: read-only JSONL branch summaries and the
// abandoned subtree items. The node root owns transcript.File lookup and the
// legacy map-shaped RPC result; this package works with typed proto items.
package assistant

import (
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// BranchDeps opens the conversation transcript file for a session id.
type BranchDeps interface {
	OpenTranscript(id string) (*transcript.File, error)
}

// BranchSubtreeResult is the typed projection of an abandoned JSONL subtree.
type BranchSubtreeResult struct {
	rootUUID string
	items    []proto.Item
	partial  bool
}

// NewBranchSubtreeResult builds a subtree projection.
func NewBranchSubtreeResult(rootUUID string, items []proto.Item, partial bool) BranchSubtreeResult {
	return BranchSubtreeResult{rootUUID: rootUUID, items: items, partial: partial}
}

func (r BranchSubtreeResult) RootUUID() string    { return r.rootUUID }
func (r BranchSubtreeResult) Items() []proto.Item { return r.items }
func (r BranchSubtreeResult) Partial() bool       { return r.partial }

// SessionBranches returns read-only branch summaries for session id.
func SessionBranches(d BranchDeps, id string) ([]proto.BranchPoint, error) {
	f, err := d.OpenTranscript(id)
	if err != nil {
		return nil, nil
	}
	_, _, _ = f.RefreshSpan()
	return f.Branches(), nil
}

// BranchSubtree returns the items of one abandoned Claude JSONL subtree.
func BranchSubtree(d BranchDeps, id, rootUUID string, foldWork bool) (BranchSubtreeResult, error) {
	f, err := d.OpenTranscript(id)
	if err != nil {
		return BranchSubtreeResult{}, err
	}
	_, _, _ = f.RefreshSpan()
	items, partial, err := f.Branch(rootUUID, foldWork)
	if err != nil {
		return BranchSubtreeResult{}, err
	}
	return NewBranchSubtreeResult(rootUUID, items, partial), nil
}
