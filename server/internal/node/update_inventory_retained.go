package node

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// Historical display status never supplies activity evidence. Retained task or
// child metadata can, however, expose work absent from a live parent's list and
// must remain a blocker until its own authoritative completion is available.
func (n *Node) observeUpdateRetained(ctx context.Context, target nodeclient.UpdateInventoryTarget) (string, error) {
	n.state.mu.Lock()
	states := map[string]sessionState{}
	for id, state := range n.state.Sessions {
		states[id] = state
	}
	loading := n.state.loading != nil
	n.state.mu.Unlock()
	if loading {
		return "", errors.New("retained session state is loading")
	}
	children := map[string]any{}
	for id, state := range states {
		if len(state.Tasks) > 0 || state.Compaction != nil && state.Compaction.State != "done" && state.Compaction.State != "failed" {
			return "", fmt.Errorf("retained background or compaction completion is unresolved: session=%s", id)
		}
		if !identity.IsAssistantDirOf(state.Cwd, target.Manager) {
			continue
		}
		if _, codex := n.codexSource(id); codex || launcherAgentType(state.Launcher) == "codex" {
			continue
		}
		directory := n.subagentDir(id)
		if directory == "" {
			return "", errors.New("retained assistant child inventory path unavailable")
		}
		observed, err := nodekit.ObserveUpdateSubagentTree(ctx, directory)
		if err != nil {
			return "", err
		}
		for _, child := range observed {
			if child.Running {
				return "", fmt.Errorf("retained subagent completion is unresolved: session=%s child=%s", id, child.ID)
			}
		}
		children[id] = observed
	}
	return doctor.UpdateDigest(struct {
		States   map[string]sessionState
		Children map[string]any
	}{states, children}), ctx.Err()
}

func (n *Node) observeUpdateAssistant(ctx context.Context, p *assistantProc) ([]nodeclient.UpdateActivity, string, error) {
	if p.cx == nil {
		// The Claude stream has no read-only barrier proving a complete current
		// background list. A previous event is not fresh idle evidence.
		return nil, "", errors.New("live assistant lacks synchronous background inventory authority")
	}
	c := p.cx
	c.mu.Lock()
	id, closed := c.threadID, c.closed
	c.mu.Unlock()
	if id == "" || closed {
		return nil, "", errors.New("assistant app-server is starting or disconnected")
	}
	key := "owned:" + strconv.Itoa(p.cmd.Process.Pid)
	reader := &codexRemote{spec: proto.CodexServer{ID: key}, generation: doctor.UpdateDigest([]any{p.cmd.Process.Pid, p.born}), wire: c, ready: true}
	observation, err := reader.observeUpdateThreads(ctx)
	if err != nil {
		return nil, "", err
	}
	found := false
	for _, row := range observation.Threads {
		found = found || row.ID == id
	}
	if !found {
		return nil, "", errors.New("owned main thread is absent from its live app-server inventory")
	}
	c.mu.Lock()
	pending, turn, nowID, ended := len(c.asks), c.turnID, c.threadID, c.closed
	c.mu.Unlock()
	if nowID != id || ended || !p.alive() {
		return nil, "", errors.New("owned assistant source changed during read")
	}
	p.mu.Lock()
	busy, compacting := p.busy, p.compacting
	p.mu.Unlock()
	rows := []nodeclient.UpdateActivity{}
	for _, row := range observation.Threads {
		activity := doctor.UpdateCodexActivity(key, row, observation.Revision)
		if row.ID == id {
			activity.PendingInteractions += pending
			activity.Compacting = compacting
			if busy || turn != "" {
				activity.Status = proto.StatusWorking
			}
		}
		rows = append(rows, activity)
	}
	revision := doctor.UpdateDigest(rows)
	if revision == "" {
		return nil, "", errors.New("owned assistant revision unavailable")
	}
	return rows, revision, nil
}
