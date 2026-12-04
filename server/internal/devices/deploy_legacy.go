package devices

// Legacy node deployment compatibility for nodes that do not announce session_host_v1.
//
// Every legacy idle-wait, draining, busy-retry and Claude-only runner-counting
// confirmation path is isolated in this file so that the entire file can be
// deleted once every node runs session_host_v1 (E2).

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Package-level drain durations overridden by legacy drain tests.
var (
	nodeUpdateDrainDisconnectGrace = 30 * time.Second
	nodeUpdateDrainMaxWait         = 2 * time.Hour
)

func legacyInitialDeployPhase(info proto.NodeInfo) string {
	if nodeHas(info, nodeproto.NodeHotUpdate) {
		return "switching"
	}
	return "waiting_idle"
}

func matchesDrainingInfo(record nodeDeployRecord, info proto.NodeInfo) bool {
	if info.UpdateDraining == nil || info.UpdateDraining.ID == "" {
		return false
	}
	if record.TransactionID != "" {
		return string(info.UpdateDraining.ID) == record.TransactionID
	}
	return info.UpdateDraining.Target != "" && info.UpdateDraining.Target == record.Target
}

// nodeUpdateDraining records that a legacy resident node is draining active work for an accepted update transaction.
func (m *Machine) nodeUpdateDraining(params json.RawMessage) {
	var draining proto.NodeUpdateDraining
	if json.Unmarshal(params, &draining) != nil || draining.ID == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.info.UpdateDraining = &draining
	if w := m.deployWatch; w != nil && (w.id == "" || w.id == string(draining.ID)) {
		select {
		case w.draining <- struct{}{}:
		default:
		}
	}
}

// nodeUpdateHandover wakes a legacy draining deployment when the resident announces exec/restart handover.
func (m *Machine) nodeUpdateHandover(params json.RawMessage) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nodeUpdateHandoverLocked(params)
}

func (m *Machine) nodeUpdateHandoverLocked(params json.RawMessage) {
	var p struct {
		ID string `json:"id"`
	}
	if len(params) > 0 {
		_ = json.Unmarshal(params, &p)
	}
	if m.info.UpdateDraining != nil && (p.ID == "" || string(m.info.UpdateDraining.ID) == p.ID) {
		m.info.UpdateDraining = nil
	}
	if w := m.deployWatch; w != nil && (p.ID == "" || w.id == "" || w.id == p.ID) {
		select {
		case w.handover <- struct{}{}:
		default:
		}
	}
}

func (d *Devices) updateHandoffGrace() time.Duration {
	if d.opts.UpdateHandoffGrace == nil {
		return time.Duration(proto.DefaultNodeUpdateHandoffGraceSeconds) * time.Second
	}
	grace := d.opts.UpdateHandoffGrace()
	if grace < 0 {
		return 0
	}
	if max := time.Duration(proto.MaxNodeUpdateHandoffGraceSeconds) * time.Second; grace > max {
		return max
	}
	return grace
}

// endUpdateHandoff reopens admission after a failed or completed legacy deployment. The flag is unknown to older nodes;
// newer ones resume their own headless admission too. The old transport may already be gone, so this is best effort.
func (m *Machine) endUpdateHandoff() {
	m.mu.Lock()
	was := m.updateHandoff
	m.updateHandoff = false
	m.mu.Unlock()
	if !was {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = m.call(ctx, "sessions.list", map[string]any{"update_handoff": false}, nil)
}

// legacyNodeUpdate runs the pre-session_host_v1 deploy flow: waiting for idle,
// retrying node_update_busy, draining active work and confirming via runner counts.
func (m *Machine) legacyNodeUpdate(ctx context.Context, bin string, record *nodeDeployRecord, resuming bool) error {
	m.mu.Lock()
	already := resuming && m.online && replacementProcessReady(m.info, record, nil, m.peer, "")
	resumingDrain := !already && record.Phase == "draining" && matchesDrainingInfo(*record, m.info)
	peer := m.peer
	preVersion := m.info.Version
	drainingID := ""
	if resumingDrain && m.info.UpdateDraining != nil {
		drainingID = string(m.info.UpdateDraining.ID)
	}
	m.mu.Unlock()
	if already {
		return m.confirmNodeDeployment(ctx, record, nil, nil, "", false)
	}
	if resumingDrain {
		txID := cmp.Or(record.TransactionID, drainingID)
		if txID != "" {
			record.TransactionID = txID
		}
		watch := newNodeDeployWatch(txID, record.Target)
		clearWatch := m.setDeployWatch(watch)
		defer clearWatch()
		return m.waitNodeDrain(ctx, record, watch, peer, preVersion)
	}
	grace := m.d.updateHandoffGrace()
	var handoffDeadline time.Time
	if grace > 0 {
		handoffDeadline = time.Now().Add(grace)
	}
	defer m.endUpdateHandoff()
	for {
		record.TransactionID = ""
		m.mu.Lock()
		hot := nodeHas(m.info, nodeproto.NodeHotUpdate)
		m.mu.Unlock()
		if !hot {
			if err := m.deploymentPhase(ctx, record, "waiting_idle"); err != nil {
				return err
			}
			if err := m.waitNodeIdle(ctx, handoffDeadline); err != nil {
				return err
			}
		}
		// A legacy hot-update node bounds Starting and admitted RPC waits inside commit;
		// it must refuse with node_update_busy before switching if those cannot drain.
		// Natural idle has no deadline. After the configured grace, new headless turns are refused while current work
		// drains. Each transfer RPC is bounded by progress (nodeUpdateTransferStep) rather than a short total wall-clock
		// deadline so slow links that keep advancing chunks are not cut off, and commit keeps its full deployCommitWait
		// budget for first-run scans and signing.
		outcome, err := m.transferAndCommitNodeUpdate(ctx, bin, record, int(grace/time.Second))
		var remote *rpc.Error
		if errors.As(err, &remote) && remote.Code == proto.CodeNodeUpdateBusy {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(m.deployRetry):
			}
			continue
		}
		if err != nil {
			return err
		}
		defer outcome.clearWatch()
		if outcome.drainCapable && !outcome.commitLost {
			return m.waitNodeDrain(ctx, record, outcome.watch, outcome.commitPeer, outcome.preVersion)
		}
		return m.confirmNodeDeployment(ctx, record, outcome.watch, outcome.commitPeer, outcome.preVersion, outcome.drainCapable && outcome.commitLost)
	}
}

func (m *Machine) waitNodeIdle(ctx context.Context, handoffDeadline time.Time) error {
	for {
		handoff := !handoffDeadline.IsZero() && !time.Now().Before(handoffDeadline)
		params := map[string]any{}
		m.mu.Lock()
		if handoff {
			m.updateHandoff = true
			params["update_handoff"] = true
		}
		m.mu.Unlock()
		var list struct {
			Sessions   []proto.Session `json:"sessions"`
			UpdateBusy *bool           `json:"update_busy"` // the node's own commit check (node_update_idle)
		}
		snapshot := new(sessionSnapshot)
		check, cancel := context.WithTimeout(ctx, 15*time.Second)
		err := m.callWithSnapshot(check, "sessions.list", params, &list, snapshot)
		cancel()
		if err != nil {
			return explain(i18n.Err("devices-deploy.idle_check_failed", i18n.Args{"err": err.Error()}), err)
		}
		sessions, accepted := m.acceptSessionsList(snapshot, list.Sessions, false)
		m.mu.Lock()
		ownCheck := nodeHas(m.info, nodeproto.NodeUpdateIdle) && list.UpdateBusy != nil
		m.mu.Unlock()
		var busy bool
		if ownCheck {
			// Only the node knows whether a conversation it runs headless is busy: its rows do not say so (#6364).
			// A rejected response has no current update_busy to accept, so ask the node again rather than deploy on it.
			busy = !accepted || *list.UpdateBusy
		} else {
			// A node that commits on the old rule refuses while anything works: wait for that here too, rather than
			// transfer the whole build again on every refusal.
			busy = m.machinePending() || slices.ContainsFunc(sessions, sessionAtWork) // a question of its agents waits on the phone
		}
		if !busy {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(m.deployRetry):
		}
	}
}

// sessionAtWork: the old commit check (nodes before node_update_idle) refuses while s is at work.
func sessionAtWork(s proto.Session) bool {
	if s.Starting || s.State == proto.StateWorking || s.State == proto.StateNeedsYou || s.Status == proto.StatusWorking || s.PendingInteractions > 0 || len(s.Background) > 0 {
		return true
	}
	return slices.ContainsFunc(s.Subagents, func(sub proto.Subagent) bool { return sub.Running })
}

type nodeCommitOutcome struct {
	watch        *nodeDeployWatch
	clearWatch   func()
	commitPeer   *rpc.Peer
	preVersion   string
	drainCapable bool
	commitLost   bool
}

func (m *Machine) transferAndCommitNodeUpdate(ctx context.Context, bin string, record *nodeDeployRecord, handoffGraceSeconds int) (nodeCommitOutcome, error) {
	var hot, drainCapable bool
	peer, preVersion, txID, abort, err := m.uploadNodeUpdateBinary(ctx, bin, record, func() {
		hot = nodeHas(m.info, nodeproto.NodeHotUpdate)
		drainCapable = !hot && nodeHas(m.info, nodeproto.NodeUpdateDrain)
		record.HotUpdate = hot
		if hot {
			record.RunnersBefore = len(m.info.Runners)
		}
	})
	if err != nil {
		return nodeCommitOutcome{}, err
	}
	committed := false
	defer func() {
		if !committed {
			abort()
			if hot {
				m.exitSwitching()
			}
		}
	}()
	record.TransactionID = txID
	nextPhase := "restarting"
	if hot {
		nextPhase = "switching"
	} else if drainCapable {
		nextPhase = "draining"
	}
	if err := m.deploymentPhase(ctx, record, nextPhase); err != nil {
		return nodeCommitOutcome{}, err
	}
	// Preflight, draining, or handover events can arrive as soon as the node writes the commit reply.
	watch := newNodeDeployWatch(txID, record.Target)
	clearWatch := m.setDeployWatch(watch)
	commit, cancelCommit := context.WithTimeout(ctx, deployCommitWait())
	// An explicit zero grace keeps the resident waiting for natural idle.
	_, err = buswire.Call(commit, peer, devicewire.NodeUpdateCommitMethod, proto.NodeUpdateCommitParams{
		ID: txID, HandoffGraceSeconds: &handoffGraceSeconds,
	})
	cancelCommit()
	commitLost := false
	if err != nil {
		if ctx.Err() != nil {
			clearWatch()
			return nodeCommitOutcome{}, ctx.Err()
		}
		var remote *rpc.Error
		if errors.As(err, &remote) {
			clearWatch()
			return nodeCommitOutcome{}, explain(i18n.Err("devices-deploy.install_update_failed", i18n.Args{"err": err.Error()}), err)
		}
		// A lost commit response is ambiguous: the node may already have
		// replaced itself. Never report success until it reconnects and confirms.
		commitLost = true
		m.d.logf("[%s] node update commit response lost, checking reconnect: %v", m.cfg.ID, err)
	}
	committed = true
	return nodeCommitOutcome{
		watch:        watch,
		clearWatch:   clearWatch,
		commitPeer:   peer,
		preVersion:   preVersion,
		drainCapable: drainCapable,
		commitLost:   commitLost,
	}, nil
}

// waitNodeDrain waits while a drain-capable legacy resident node drains active work before handover.
// The 2-minute confirmation timer does not start until handover (node.restarting) or a sustained disconnect.
func (m *Machine) waitNodeDrain(ctx context.Context, record *nodeDeployRecord, watch *nodeDeployWatch, commitPeer *rpc.Peer, preVersion string) error {
	poll := nodeUpdateConfirmPoll
	if poll <= 0 {
		poll = time.Second
	}
	var maxDeadline <-chan time.Time
	if nodeUpdateDrainMaxWait > 0 {
		t := time.NewTimer(nodeUpdateDrainMaxWait)
		defer t.Stop()
		maxDeadline = t.C
	}
	lastPeer := commitPeer
	var disconnectedSince time.Time
	for {
		select {
		case err := <-watch.failed:
			return err
		case <-watch.handover:
			if err := m.deploymentPhase(ctx, record, "restarting"); err != nil {
				return err
			}
			return m.confirmNodeDeployment(ctx, record, watch, commitPeer, preVersion, false)
		default:
		}
		m.mu.Lock()
		peer, online, info := m.peer, m.online, m.info
		m.mu.Unlock()
		peerDead := peer == nil
		if peer != nil {
			select {
			case <-peer.Done():
				peerDead = true
			default:
			}
		}
		if online && !peerDead && replacementProcessReady(info, record, commitPeer, peer, preVersion) {
			return m.confirmNodeDeployment(ctx, record, watch, commitPeer, preVersion, false)
		}
		if !online || peerDead {
			if disconnectedSince.IsZero() {
				disconnectedSince = time.Now()
			}
			if time.Since(disconnectedSince) >= nodeUpdateDrainDisconnectGrace {
				if err := m.deploymentPhase(ctx, record, "restarting"); err != nil {
					return err
				}
				return m.confirmNodeDeployment(ctx, record, watch, commitPeer, preVersion, false)
			}
		} else {
			disconnectedSince = time.Time{}
			if lastPeer != nil && peer != lastPeer {
				if matchesDrainingInfo(*record, info) {
					lastPeer = peer
				} else {
					return i18n.Err("devices-deploy.rolled_back")
				}
			}
		}
		timer := time.NewTimer(poll)
		select {
		case err := <-watch.failed:
			timer.Stop()
			return err
		case <-watch.handover:
			timer.Stop()
			if err := m.deploymentPhase(ctx, record, "restarting"); err != nil {
				return err
			}
			return m.confirmNodeDeployment(ctx, record, watch, commitPeer, preVersion, false)
		case <-watch.draining:
			timer.Stop()
		case <-maxDeadline:
			timer.Stop()
			return i18n.Err("devices-deploy.drain_timeout")
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (m *Machine) confirmNodeDeployment(ctx context.Context, record *nodeDeployRecord, watch *nodeDeployWatch, commitPeer *rpc.Peer, preVersion string, allowDrainFallback bool) error {
	if record.HotUpdate {
		defer m.exitSwitching()
	}
	var preflightFailed <-chan error
	if watch != nil {
		preflightFailed = watch.failed
	}
	select {
	case err := <-preflightFailed:
		return err
	default:
	}
	phase := "confirming"
	if record.HotUpdate {
		phase = "switching"
	}
	if err := m.deploymentPhase(ctx, record, phase); err != nil {
		return err
	}
	timeout := nodeUpdateConfirmTimeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	poll := nodeUpdateConfirmPoll
	if poll <= 0 {
		poll = time.Second
	}
	deadline, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		m.mu.Lock()
		peer, online, info := m.peer, m.online, m.info
		m.mu.Unlock()
		// Reattachment may finish after the replacement connects. Refresh its evidence
		// instead of waiting on the initial handshake snapshot until the watchdog fires.
		if record.HotUpdate && online && peer != nil && info.Version == record.Target && !hotUpdateReady(info, record) {
			query, qcancel := context.WithTimeout(deadline, 10*time.Second)
			refreshed, err := buswire.Call(query, peer, devicewire.NodeInfoMethod, nodeproto.NodeInfoQuery{})
			qcancel()
			if err == nil && refreshed.Version != "" {
				m.mu.Lock()
				if m.peer == peer && m.online {
					m.info, info = refreshed, refreshed
				} else {
					online = false
				}
				m.mu.Unlock()
				m.d.changed()
			}
		}
		if online && peer != nil && replacementProcessReady(info, record, commitPeer, peer, preVersion) {
			if err := m.d.CheckDevelopmentTarget(ctx, record.Development); err != nil {
				return err
			}
			if err := confirmNodeUpdate(deadline, peer, record.Target); err == nil {
				return nil
			}
		} else if allowDrainFallback && watch != nil && online && peer != nil && matchesDrainingInfo(*record, info) {
			cancel()
			if err := m.deploymentPhase(ctx, record, "draining"); err != nil {
				return err
			}
			return m.waitNodeDrain(ctx, record, watch, peer, preVersion)
		}
		timer := time.NewTimer(poll)
		select {
		case err := <-preflightFailed:
			timer.Stop()
			return err
		case <-deadline.Done():
			timer.Stop()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return i18n.Err("devices-deploy.not_confirmed")
		case <-timer.C:
		}
	}
}

func legacyReplacementProcessReady(info proto.NodeInfo, record *nodeDeployRecord, commitPeer, peer *rpc.Peer, preVersion string) bool {
	if !hotUpdateReady(info, record) {
		return false
	}
	if record.PreviousInstance != "" {
		if info.Instance.Valid() {
			if info.Instance.ID == record.PreviousInstance {
				return false
			}
		} else if record.HotUpdate || nodeHas(info, nodeproto.NodeInstance) || (commitPeer != nil && peer == commitPeer) || (preVersion != "" && info.Version == preVersion) {
			return false
		}
	} else if preVersion != "" && preVersion == record.Target {
		if (commitPeer != nil && peer == commitPeer) || !info.Instance.Valid() {
			return false
		}
	}
	return true
}

// Legacy Claude-only hot-update check: no confirmation is sent on missing, partial or
// mismatched runner-counter evidence, leaving the watchdog armed to restore the old binary.
func hotUpdateReady(info proto.NodeInfo, record *nodeDeployRecord) bool {
	hot := nodeHas(info, nodeproto.NodeHotUpdate) || record != nil && record.HotUpdate
	if !hot {
		return true
	}
	if !nodeHas(info, nodeproto.NodeHotUpdate) || !info.Instance.Valid() || info.RunnersBefore == nil || info.RunnersReattached == nil {
		return false
	}
	before, attached := *info.RunnersBefore, *info.RunnersReattached
	if before < 0 || before != attached {
		return false
	}
	if record != nil && record.HotUpdate {
		return record.PreviousInstance != "" && info.Instance.ID != record.PreviousInstance && before >= record.RunnersBefore
	}
	return true
}
