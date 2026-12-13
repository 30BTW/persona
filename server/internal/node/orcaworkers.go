package node

import (
	"maps"
	"sync"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/orcahost"
	"github.com/nwverse/persona/server/internal/proto"
)

// orcaWorkerHeads remembers the sessions whose transcript opens with Orca's dispatch preamble, by session id. A first
// prompt never changes, so an entry stays; the map is cleared past maxOrcaWorkerHeads, and the next list notes the
// workers it lists again.
type orcaWorkerHeads struct {
	mu  sync.Mutex
	ids map[string]orcaWorkerHead
}

// orcaWorkerHead is what a worker's transcript says: the coordinator's Orca session id ("" when the preamble names
// none), and whether it is a copy of a worker's history (a fork the user branched off a worker, which is the user's
// own conversation and no worker).
type orcaWorkerHead struct {
	coordinator string
	fork        bool
}

// maxOrcaWorkerHeads bounds orcaWorkerHeads.
const maxOrcaWorkerHeads = 4096

// note records session id's first prompt, its transcript at path, when it is a worker's.
func (h *orcaWorkerHeads) note(id, first, path string) {
	coordinator, ok := orcahost.DispatchOf(first)
	if !ok || id == "" {
		return
	}
	h.mu.Lock()
	_, known := h.ids[id]
	h.mu.Unlock()
	if known {
		return
	}
	head := orcaWorkerHead{coordinator: coordinator}
	if path != "" {
		parent, whole := forkedFrom(path)
		if !whole {
			return // its first record is still being written: the next list notes it
		}
		head.fork = parent != ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ids == nil || len(h.ids) >= maxOrcaWorkerHeads {
		h.ids = map[string]orcaWorkerHead{}
	}
	h.ids[id] = head
}

// of is the coordinator's Orca session id of session id, when note found it a worker.
func (h *orcaWorkerHeads) of(id string) (coordinator string, ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	head, ok := h.ids[id]
	return head.coordinator, ok && !head.fork
}

// orcaWorkerSigns is what tells linkOrcaWorkers which rows are Orca's workers, and whose.
type orcaWorkerSigns struct {
	// agents are the hosts' panes: an Orca worker's names its coordinator's pane (host.Agent.ParentPaneID).
	agents map[string]host.Agent
	// chats maps an Orca chat's session id to its Persona session id (the bridge's, Node.orcaChatSessions).
	chats map[string]string
	// dispatched reports a row whose first prompt is Orca's dispatch preamble, and the coordinator's Orca session id it
	// names; nil: none is.
	dispatched func(s *proto.Session) (coordinator string, ok bool)
}

func linkOrcaWorkers(list []proto.Session, signs orcaWorkerSigns) {
	orcahost.LinkWorkers(list, signs.agents, signs.chats, signs.dispatched)
}

// setOrcaChats keeps the Orca chats the bridge lists (Orca session id → Persona session id) for the session list, and
// has the list pushed again when they changed: a worker an Orca chat dispatched folds under that chat's row.
func (rh *RuntimeHost) setOrcaChats(chats map[string]string) {
	if len(chats) == 0 {
		chats = nil
	}
	var next *map[string]string
	if chats != nil {
		next = &chats
	}
	if old := rh.orcaChats.Swap(next); old == next || old != nil && next != nil && maps.Equal(*old, *next) {
		return
	}
	if n := rh.current(); n != nil {
		n.notifySessionsSoon()
	}
}

// orcaChatSessions are the Orca chats the bridge lists now, Orca session id → Persona session id; nil without an Orca
// bridge. The map is never changed once published.
func (n *Node) orcaChatSessions() map[string]string {
	if n.runtimeHost == nil {
		return nil
	}
	if m := n.runtimeHost.orcaChats.Load(); m != nil {
		return *m
	}
	return nil
}

// orcaDispatchedRow reports a row whose agent was dispatched by Orca by its first prompt: a Claude or Codex transcript
// the node read (orcaWorkerHeads), or an Antigravity conversation its runtime lists is_subagent (the runtime reads the
// preamble; agyRuntime maps an agy pane's session to its runtime row's id).
func (n *Node) orcaDispatchedRow(s *proto.Session, agyRuntime map[string]string) (string, bool) {
	if coordinator, ok := n.orcaHeads.of(s.SessionID); ok {
		return coordinator, true
	}
	if s.Agent != agyAgent {
		return "", false
	}
	if s.IsSubagent && s.SourceInstanceID == agyRuntimeID {
		return "", true
	}
	if id := agyRuntime[s.SessionID]; id != "" {
		if row, _, ok := n.runtimes.agyPaneRuntimeRow(id); ok && row.IsSubagent {
			return "", true
		}
	}
	return "", false
}
