package devices

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// nodeUpdateBusy asks the node once whether it would refuse an update's commit now: the legacy update protocol's wait
// for idle (deploy_legacy.go waitNodeIdle). handoff asks the node to refuse new headless turns meanwhile
// (update_handoff); without it nothing pauses.
func (m *Machine) nodeUpdateBusy(ctx context.Context, handoff bool) (bool, error) {
	sessions, ownBusy, err := m.listForUpdate(ctx, handoff)
	if err != nil || ownBusy != nil {
		return ownBusy != nil && *ownBusy, err
	}
	// A node that commits on the old rule refuses while anything works: wait for that here too, rather than
	// transfer the whole build again on every refusal.
	return m.machinePending() || slices.ContainsFunc(sessions, sessionAtWork), nil // a question of its agents waits on the phone
}

// stdioRestartBusy asks the node once whether restarting it now, as the automatic update of a node that cannot hand
// over does (deploy.go waitAutoDeployIdle, #23086), would cut work. A node that reports its own check (update_busy) is
// trusted. One that does not (every build since #23899) is judged by restartCutsWork rather than by the legacy commit
// rule, which waits on every Agent at work: a computer with a dozen Agents in herdr panes was never idle by it, and
// its update never went (#24458).
func (m *Machine) stdioRestartBusy(ctx context.Context) (bool, error) {
	sessions, ownBusy, err := m.listForUpdate(ctx, false)
	if err != nil || ownBusy != nil {
		return ownBusy != nil && *ownBusy, err
	}
	return slices.ContainsFunc(sessions, restartCutsWork), nil
}

// listForUpdate lists the node's sessions for an update's idle check. ownBusy is the node's own check when it reports
// one (node_update_idle), and then sessions are not needed.
func (m *Machine) listForUpdate(ctx context.Context, handoff bool) (sessions []proto.Session, ownBusy *bool, err error) {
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
	err = m.callWithSnapshot(check, "sessions.list", params, &list, snapshot)
	cancel()
	if err != nil {
		return nil, nil, explain(i18n.Err("devices-deploy.idle_check_failed", i18n.Args{"err": err.Error()}), err)
	}
	sessions, accepted := m.acceptSessionsList(snapshot, list.Sessions, false)
	m.mu.Lock()
	ownCheck := nodeHas(m.info, nodeproto.NodeUpdateIdle) && list.UpdateBusy != nil
	m.mu.Unlock()
	if ownCheck {
		// Only the node knows whether a conversation it runs headless is busy: its rows do not say so (#6364).
		// A rejected response has no current update_busy to accept, so ask the node again rather than deploy on it.
		busy := !accepted || *list.UpdateBusy
		return nil, &busy, nil
	}
	return sessions, nil, nil
}

// sessionAtWork: the old commit check (nodes before node_update_idle) refuses while s is at work.
func sessionAtWork(s proto.Session) bool {
	if s.Starting || s.State == proto.StateWorking || s.State == proto.StateNeedsYou || s.Status == proto.StatusWorking || s.PendingInteractions > 0 || len(s.Background) > 0 {
		return true
	}
	return slices.ContainsFunc(s.Subagents, func(sub proto.Subagent) bool { return sub.Running })
}

// restartCutsWork: restarting a node that cannot hand over would cut s's work. A session in a terminal host (herdr's
// and the Herdr App's panes, Orca's terminals and chats) runs in that app's process, not under the node: its turn,
// background commands and subagents go on through the restart, and only its calls to Persona's tools fail for the
// few seconds the node is away, as the hub's own update already counts it (hub/selfupdate_install.go updateBusy).
// Only a launch still starting there is the node's. Any other session at work may be the node's own (a conversation
// it runs headless, a host it does not name) and waits, its question on the phone included.
func restartCutsWork(s proto.Session) bool {
	if s.Starting {
		return true
	}
	return !terminalHosted(s.Host) && sessionAtWork(s)
}

// terminalHosted: host (proto.Session.Host) is a terminal app whose sessions outlive the node.
func terminalHosted(host string) bool {
	return host == proto.EngineHerdr || host == proto.EngineHerdrCore || host == proto.EngineOrca
}
