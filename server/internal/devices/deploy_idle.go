package devices

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// nodeUpdateBusy asks the node once whether restarting it now would cut work: the legacy update protocol's wait for
// idle (deploy_legacy.go waitNodeIdle) and the automatic update of a node that cannot hand over (deploy.go
// waitAutoDeployIdle, #23086) both ask it here. handoff asks the node to refuse new headless turns meanwhile
// (update_handoff); without it nothing pauses.
func (m *Machine) nodeUpdateBusy(ctx context.Context, handoff bool) (bool, error) {
	params := map[string]any{}
	if handoff {
		params["update_handoff"] = true
	}
	var list struct {
		Sessions   []proto.Session `json:"sessions"`
		UpdateBusy *bool           `json:"update_busy"` // the node's own commit check (node_update_idle)
	}
	snapshot := new(sessionSnapshot)
	check, cancel := context.WithTimeout(ctx, 15*time.Second)
	err := m.callWithSnapshot(check, "sessions.list", params, &list, snapshot)
	cancel()
	if err != nil {
		return false, explain(i18n.Err("devices-deploy.idle_check_failed", i18n.Args{"err": err.Error()}), err)
	}
	sessions, accepted := m.acceptSessionsList(snapshot, list.Sessions, false)
	m.mu.Lock()
	ownCheck := nodeHas(m.info, nodeproto.NodeUpdateIdle) && list.UpdateBusy != nil
	m.mu.Unlock()
	if ownCheck {
		// Only the node knows whether a conversation it runs headless is busy: its rows do not say so (#6364).
		// A rejected response has no current update_busy to accept, so ask the node again rather than deploy on it.
		return !accepted || *list.UpdateBusy, nil
	}
	// A node that commits on the old rule refuses while anything works: wait for that here too, rather than
	// transfer the whole build again on every refusal.
	return m.machinePending() || slices.ContainsFunc(sessions, sessionAtWork), nil // a question of its agents waits on the phone
}

// sessionAtWork: the old commit check (nodes before node_update_idle) refuses while s is at work.
func sessionAtWork(s proto.Session) bool {
	if s.Starting || s.State == proto.StateWorking || s.State == proto.StateNeedsYou || s.Status == proto.StatusWorking || s.PendingInteractions > 0 || len(s.Background) > 0 {
		return true
	}
	return slices.ContainsFunc(s.Subagents, func(sub proto.Subagent) bool { return sub.Running })
}
