package node

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
	machineops "github.com/nwverse/persona/server/internal/node/machineops"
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
