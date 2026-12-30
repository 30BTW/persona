package node

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/nwverse/persona/server/internal/identity"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// Historical display status never supplies activity evidence. Retained task or
// child metadata can, however, expose work absent from a live parent's list and
// must remain a blocker until its own authoritative completion is available.
func (n *Node) observeUpdateRetained(ctx context.Context, target nodeclient.UpdateInventoryTarget) (string, error) {
	states, loading := n.state.retained()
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
		observed, err := doctor.ObserveUpdateSubagentTree(ctx, directory)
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

func (n *Node) observeUpdateAssistant(ctx context.Context, p *nodeassistant.Process) ([]nodeclient.UpdateActivity, string, error) {
	if p.Codex() == nil {
		// The Claude stream has no read-only barrier proving a complete current
		// background list. A previous event is not fresh idle evidence.
		return nil, "", errors.New("live assistant lacks synchronous background inventory authority")
	}
	c := p.Codex()
	id, _, _, closed := c.Inventory()
	if id == "" || closed {
		return nil, "", errors.New("assistant app-server is starting or disconnected")
	}
	key := "owned:" + strconv.Itoa(p.PID())
	reader := &codexRemote{spec: proto.CodexServer{ID: key}, generation: doctor.UpdateDigest([]any{p.PID(), p.StartedWith().Born}), wire: c, ready: true}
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
	nowID, turn, pending, ended := c.Inventory()
	if nowID != id || ended || !p.Alive() {
		return nil, "", errors.New("owned assistant source changed during read")
	}
	busy, compacting, _, _ := p.Activity()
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
