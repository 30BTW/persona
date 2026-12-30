package node

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
	machineops "github.com/nwverse/persona/server/internal/node/machineops"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Machine health (#20496, docs/server/machines.md "Health problems"): the cache and
// refresh engine live in machineops (health.go); this shell keeps the Node field alias
// and the coded start refusal.

type machineHealth = machineops.HealthMonitor

// startHealthRefusal is the refusal of an Agent start in cwd that a critical problem would break; nil when none would.
func (n *Node) startHealthRefusal(ctx context.Context, cwd string) error {
	blocking := n.health.StartBlocking(ctx, cwd, time.Now(), n.home, n.dir, n.logf)
	if blocking == nil {
		return nil
	}
	return refusal(proto.MachineUnhealthy, apierr.MachineProblemText(i18n.From(ctx), *blocking), apierr.MachineProblemData(*blocking))
}

// machineProcsOps is the node-side injection seam for process inspection and
// signaling. RPC tests substitute deterministic functions; the guardrail engine
// itself lives in machineops (process_kill.go).
type machineProcsOps struct {
	inspect    func(context.Context, int) (proto.MachineProcess, bool, string, error)
	sendSignal func(int, string) error
}

func init() {
	nodeRPC(proto.MethodMachineProcessKill, (*Node).machineProcessKill)
}

// machineProcessKill handles machine.process.kill with strict ownership and
// Persona self-protection guardrails.
func (n *Node) machineProcessKill(ctx context.Context, params json.RawMessage) (any, error) {
	var p proto.MachineProcessKillParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, errors.New("bad machine.process.kill params")
	}
	deps := machineops.NewProcessKillDeps()
	if ops := n.machineProcs; ops != nil {
		deps = machineops.NewProcessKillDepsWith(ops.inspect, ops.sendSignal)
	}
	return machineops.KillProcess(ctx, p, deps)
}

// machine.storage.cleanup is the RPC entry point for the selective cleanup engine. The
// validation, target scanning, command orchestration and accounting live in
// machineops (storage_cleanup.go); this shell only decodes params and supplies the
// node's real operating-system dependencies.
func (n *Node) machineStorageCleanup(ctx context.Context, params json.RawMessage) (any, error) {
	var p proto.StorageCleanupParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &rpc.Error{Code: machineops.StorageCodeBadRequest, Message: err.Error()}
	}
	return machineops.RunStorageCleanup(ctx, machineops.NewCleanupDeps(n.home, n.dir, n.logger), p)
}

func (n *Node) machineNodeInfo(ctx context.Context, params json.RawMessage) (any, error) {
	var q nodeproto.NodeInfoQuery
	parsed := json.Unmarshal(params, &q) == nil
	if parsed && q.ClaudeVersionOnly {
		// This is a follow-up read. Do not replay the handshake or
		// change any manager features while the shell is running.
		return proto.NodeInfo{ClaudeVersion: n.claudeV.get(ctx)}, nil
	}
	if len(params) == 0 || parsed {
		n.stopLoss.ObserveManagerSync(slices.Contains(q.ManagerFeatures, nodeproto.StopLossSync))
	}
	if parsed {
		// Source evidence is opt-in on the very first handshake. An empty
		// feature list cannot be upgraded by a subsequent info probe.
		n.sourceSend.CompareAndSwap(nil, new(slices.Contains(q.ManagerFeatures, nodeproto.SourcePermissions)))
		resident.ApplyManagerFeatures(q.ManagerFeatures, &n.managerInfoOnce, &n.managerToolVisibility, &n.managerNetTunnel, &n.managerRouteLeases, &n.managerListPatch, &n.managerGoalWait, n.hookOut.FirstTry())
		n.resident.ManagerEpochs().NoteHandshake(&n.mgrEpoch, q.ManagerScope, q.ManagerEpoch, rpc.CallerEpoch(ctx))
		n.resident.HandoverHold().ObserveHandshake(ctx, &n.mgrEpoch, n.peer, q.ManagerEpoch, rpc.CallerEpoch(ctx), q.Probation)
		if q.RouteEpochPrefix != "" {
			n.execution().Routes().NotePrefix(q.RouteEpochPrefix)
		}
		n.writeUnread(ctx, q.Replay) // before the answer: the last manager's unread events come first
	}
	return n.connectionInfo(ctx, parsed && slices.Contains(q.ManagerFeatures, nodeproto.DeferredClaudeVersion)), nil
}

func (n *Node) machineHerdrServerStart(ctx context.Context, params json.RawMessage) (any, error) {
	return n.startHerdrServer(ctx)
}

func (n *Node) machineHerdrServerStatus(ctx context.Context, params json.RawMessage) (any, error) {
	running, known := n.herdrRunning(ctx)
	installing, installErr := n.herdrInstalling() // herdrinstall.go
	return map[string]any{"running": running, "known": known, "installing": installing, "install_error": installErr}, nil
}

func (n *Node) machineCredentialGhToken(ctx context.Context, params json.RawMessage) (any, error) {
	var c struct {
		Host string `json:"host"`
	}
	_ = json.Unmarshal(params, &c)
	return ghToken(ctx, c.Host)
}

func (n *Node) machineClaudeDirsList(ctx context.Context, params json.RawMessage) (any, error) {
	return map[string]any{"dirs": n.claudeDirsOwner().ListDirs()}, nil
}

func (n *Node) machineHealthReportsList(ctx context.Context, params json.RawMessage) (any, error) {
	return n.healthReportsCall("health.reports.list", params)
}

func (n *Node) machineHealthReportsDelete(ctx context.Context, params json.RawMessage) (any, error) {
	return n.healthReportsCall("health.reports.delete", params)
}

func (n *Node) machineScreenDial(ctx context.Context, params json.RawMessage) (any, error) {
	return n.screenMethod(ctx, "screen.dial", params)
}

func (n *Node) machineScreenPhone(ctx context.Context, params json.RawMessage) (any, error) {
	return n.screenMethod(ctx, "screen.phone", params)
}

func init() {
	nodeRequest("node.info", (*Node).machineNodeInfo)
	nodeRequest("herdr.server.start", (*Node).machineHerdrServerStart)
	nodeRequest("herdr.server.status", (*Node).machineHerdrServerStatus)
	nodeRequest("credential.gh_token", (*Node).machineCredentialGhToken)
	nodeRequest("claude.dirs.list", (*Node).machineClaudeDirsList)
	nodeRequest("health.reports.list", (*Node).machineHealthReportsList)
	nodeRequest("health.reports.delete", (*Node).machineHealthReportsDelete)
	nodeRequest("port.dial", (*Node).portDial)
	nodeRequest("port.probe", (*Node).portProbeRPC)
	nodeRequest("screen.dial", (*Node).machineScreenDial)
	nodeRequest("screen.phone", (*Node).machineScreenPhone)
}
