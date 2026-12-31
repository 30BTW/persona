package node

import (
	"context"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/node/agentexec/usageledger"
	"github.com/nwverse/persona/server/internal/node/usagezst"
)

// usageDirsOn holds the directory book while this connection's manager keeps it.
type usageDirsOn struct {
	p atomic.Pointer[usageledger.DirBook]
}

// usageKeepsDirs asks the manager for directory attribution features.
func (n *Node) usageKeepsDirs(ctx context.Context) (keeps, temps, sessions bool) {
	if n.peer == nil {
		return false, false, false
	}
	var out struct {
		Dirs     bool `json:"dirs"`
		TempDirs bool `json:"temp_dirs"`
		Sessions bool `json:"sessions"`
	}
	cctx, cancel := context.WithTimeout(ctx, usageledger.BackfillCall)
	defer cancel()
	if n.peer.Call(cctx, "usage.features", map[string]any{}, &out) != nil || !out.Dirs {
		return false, false, false
	}
	return true, out.TempDirs, out.Sessions
}

// meterDirs wires the meter's directory attribution ports.
func (n *Node) meterDirs(m *usageledger.Meter, dirs *usageledger.DirBook) {
	m.Dirs = dirs
	fileDir := n.usageFileDirs(dirs.Temps)
	m.FileDir = func(f usageledger.Path) string {
		dir := fileDir(f)
		dirs.Want(dir)
		return dir
	}
	m.RecordDir = func(q usageledger.Query, session string) string {
		dir := n.usageSessionDir(session, q.Dir(session), dirs.Temps)
		dirs.Want(dir)
		return dir
	}
}

// usageFileDirs names where a usage file's session started, cached per session.
func (n *Node) usageFileDirs(temps bool) func(usageledger.Path) string {
	sessions := map[string]string{}
	return func(f usageledger.Path) string {
		session := f.Source.Session(f.Path)
		key := f.Source.Agent() + "\x00" + session
		if dir, ok := sessions[key]; ok && session != "" {
			return dir
		}
		dir := n.usageSessionDir(session, f.Source.StartDir(f.Path, func(path string) string {
			return usagezst.HeadCwd(path, usageledger.Host.Open, usageledger.DirHeadMost)
		}), temps)
		sessions[key] = dir
		return dir
	}
}

// usageSessionDir is where a session started: Persona's state, else its record.
func (n *Node) usageSessionDir(session, recorded string, temps bool) string {
	if session != "" {
		if st, ok := n.state.Get(session); ok && st.Cwd() != "" {
			return usageledger.DirKey(st.Cwd(), n.home, temps)
		}
	}
	return usageledger.DirKey(recorded, n.home, temps)
}
