package node

import (
	"net"
	"slices"

	"github.com/nwverse/persona/server/internal/node/localext"
)

// putMCPCallerCwd attests only the launch directory of a process this node owns.
// A session name, runtime row, hook cwd or tool argument cannot supply it.
func (n *Node) putMCPCallerCwd(c net.Conn, params map[string]any, session string) {
	if cwd := n.mcpCallerCwd(c, session); cwd != "" {
		params["caller_cwd"] = cwd
	}
}

func (n *Node) mcpCallerCwd(c net.Conn, session string) string {
	pid, err := peerPID(c)
	if err != nil {
		return ""
	}
	return n.mcpCallerCwdIn(lineage(pid, parentPID), session)
}

func (n *Node) mcpCallerCwdIn(pids []int, session string) string {
	if session == "" {
		return ""
	}
	roots := localext.NewCallerRoots()
	for _, r := range n.Assistants().PIDRoots() {
		id := r.Session
		if id == "" {
			id = string(r.ID)
		}
		if id == "" {
			id = r.CXKey
		}
		roots.Put(r.PID, id, r.Cwd)
	}
	n.cursor.roots.CollectCallerRoots(n.cursorACPEnabled(), func(pid int, sid, cwd, start string) {
		if start == "" || procStartMarkOf(pid) == start {
			roots.PutIfAbsent(pid, sid, cwd)
		}
	})
	for _, w := range n.runtimes.allAssistantWorkers() {
		lineageOK := slices.Contains(pids, w.pid) && runtimeWorkerLineageValid(w, parentPID)
		bound := !w.closed && !w.revoked && lineageOK && n.runtimeWorkerBoundToSession(w.host, w.session)
		roots.AddRuntimeWorker(w.pid, w.session, lineageOK, bound, func() string { return n.recordedRuntimeSessionCwd(w.session) })
	}
	return roots.Resolve(pids, session, func(key string) string {
		return n.canonicalAssistantSession(n.resolveAssistantKey(key))
	})
}
