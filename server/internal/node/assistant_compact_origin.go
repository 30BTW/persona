package node

import (
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func (n *Node) beginAutomaticCompact(id string) {
	if n.state == nil {
		return
	}
	f, err := n.file(id)
	if err != nil {
		return // No transcript evidence: keep the runtime's own attribution.
	}
	if err := n.refresh(id, f); err != nil {
		return
	}
	end := f.End()
	n.state.BeginAutomaticCompact(id, end.To, end.History)
}

func (n *Node) finishAutomaticCompact(id string, success bool) {
	if n.state == nil {
		return
	}
	st, _ := n.state.Get(id)
	if !record.PendingAutomaticCompacts(st.AutomaticCompacts()) {
		return
	}
	if success {
		if f, err := n.file(id); err == nil {
			// The boundary may have reached stdout before the file watcher read it.
			_ = n.refresh(id, f)
			n.automaticCompactItems(id, f, nil)
		}
	}
	n.state.FinishAutomaticCompact(id)
}

// automaticCompactItems projects the existing auto trigger for every transcript
// reader (pushes, pages and individual items), reusing all clients' localized labels.
func (n *Node) automaticCompactItems(id string, f *transcript.File, items []proto.Item) []proto.Item {
	if n.state == nil || f == nil {
		return items
	}
	history := f.End().History
	st, _ := n.state.Get(id)
	for _, r := range st.AutomaticCompacts() {
		if r.Boundary != "" || r.History != history {
			continue
		}
		fetchPage := func(after, limit int) ([]proto.Item, bool) {
			page, more, _ := f.After(after, limit)
			return page, more
		}
		if boundary := nodeassistant.FindCompactBoundary(r.AfterSeq, fetchPage); boundary != "" {
			n.state.BindAutomaticCompact(id, r.AfterSeq, history, boundary)
		}
	}
	st, _ = n.state.Get(id)
	return assistant.TagAutomaticCompactItems(items, st.AutomaticCompacts(), history)
}
