package node

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
)

type agyCompactionCursor = agy.CompactionCursor

func localAgyCompactionRuntime(h *runtimeConn) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return agy.IsLocalCompactionRuntime(h.hello.Agent, h.hello.Runtime, h.daemon, h.hello.Caps.RemoteAgent)
}

func (n *Node) refreshAgyCompactions(id string, assistant bool, pass *agyRound) {
	if n.state == nil {
		return
	}
	st, ok := n.state.Get(id)
	h := n.runtimes.ownerOf(id)
	if !ok || !agy.CompactionSessionEligible(st.RemoteAgent(), assistant, st.RuntimeAssistant(), st.TaskExecution(), st.IsMain()) || !localAgyCompactionRuntime(h) {
		return
	}
	// Never hold Writes() across transcript disk I/O; acquire only if no write ran in between.
	if seq, busy := n.execution().Writes().Snapshot(id); !busy {
		n.observeAgyCompactions(h, id, false, pass, &seq)
	}
}

func (n *Node) observeAgyCompactionsLocked(h *runtimeConn, id string, startedNew bool) *agyCompactionCursor {
	return n.observeAgyCompactions(h, id, startedNew, nil, nil)
}

func (n *Node) observeAgyCompactionsLockedIn(id string, startedNew bool, pass *agyRound) *agyCompactionCursor {
	return n.observeAgyCompactions(nil, id, startedNew, pass, nil)
}

func (n *Node) observeAgyCompactions(h *runtimeConn, id string, startedNew bool, pass *agyRound, snapshotSeq *uint64) *agyCompactionCursor {
	if h == nil {
		h = n.runtimes.ownerOf(id)
	}
	var conversation, dir string
	var ok bool
	if localAgyCompactionRuntime(h) {
		dir = h.agyDataDir()
		n.rememberAgyRoot(dir)
		conversation, _, ok = n.agyRuntimeConversation(h, id)
	} else {
		conversation, ok = agy.CompactionConversationID(id, validID)
	}
	if !ok {
		return nil
	}
	dir = agy.ResolveCompactionRoot(dir, conversation, n.agyRootKnownFor)
	u, readable := n.agyTranscriptMetaIn(dir, conversation, time.Now().UTC(), agyTranscriptPath)
	pass.rememberAgyMeta(conversation, u, readable)
	if snapshotSeq != nil {
		unlock, ok := n.execution().Writes().TryTakeIfUnchanged(id, *snapshotSeq)
		if !ok {
			return nil
		}
		defer unlock()
	}
	cursor, compacted := agy.ObserveCompaction(&n.mu, &n.agyCompactions, id, startedNew, readable, u.Checkpoints(), u.LastInput())
	if compacted {
		n.contextCompacted(id)
	}
	return cursor
}

func (n *Node) explicitRuntimeContextCompacted(id string, cursor *agyCompactionCursor) {
	cursor.MarkExplicitPending()
	n.contextCompacted(id)
}
