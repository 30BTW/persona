package node

import (
	"context"

	machineops "github.com/nwverse/persona/server/internal/node/machineops"
	"github.com/nwverse/persona/server/internal/node/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/proto"
)

// The disk usage map's orchestration lives in machineops (storage_usage.go); the
// node implements UsageHost over its path guards and the file browser's trash.
// The service is built once and cached on the Node.

func init() {
	nodeRPC(proto.MethodMachineStorageUsage, usageRPC((*machineops.UsageService).Usage))
	nodeRPC(proto.MethodMachineStorageTrash, usageRPC((*machineops.UsageService).Trash))
	nodeRPC(proto.MethodMachineStorageUntrash, usageRPC((*machineops.UsageService).Untrash))
	nodeRPC(proto.MethodMachineStoragePurge, usageRPC((*machineops.UsageService).Purge))
	nodeRPC(proto.MethodMachineStorageCheck, usageRPC((*machineops.UsageService).Check))
	nodeRPC(proto.MethodMachineWorkDirGet, func(n *Node, _ context.Context, _ struct{}) (proto.MachineWorkDirState, error) {
		return n.workRoots.GetWorkDir(n.home, n.dir), nil
	})
	nodeRPC(proto.MethodMachineWorkDirSet, func(n *Node, _ context.Context, p proto.MachineWorkDirSetParams) (proto.MachineWorkDirState, error) {
		return n.workRoots.SetWorkDir(n.home, n.dir, p.Path, n.offLimitsResolved)
	})
}

func usageRPC[P, R any](call func(*machineops.UsageService, context.Context, P) (R, error)) func(*Node, context.Context, P) (R, error) {
	return func(n *Node, ctx context.Context, p P) (R, error) { return call(n.usageService(), ctx, p) }
}

// usageMapHost adapts the Node to machineops.UsageHost.
type usageMapHost struct{ n *Node }

func (h usageMapHost) Home() string                       { return h.n.home }
func (h usageMapHost) DataDir() string                    { return h.n.dir }
func (h usageMapHost) Loggerf(format string, args ...any) { h.n.logf(format, args...) }
func (h usageMapHost) OffLimitsResolved(real string) error {
	return h.n.offLimitsResolved(real)
}
func (h usageMapHost) ToTrash(real, shown string) (string, error) {
	return h.n.machineEditor.ToTrash(real, shown)
}
func (h usageMapHost) TrashDirs() (string, string, error) {
	return h.n.machineEditor.TrashDirs()
}
func (h usageMapHost) RestoreOne(files, info string, t machinefile.TrashID) error {
	return h.n.machineEditor.RestoreOne(files, info, t)
}
func (h usageMapHost) VerifyTrashDirs() error { return h.n.machineEditor.VerifyTrashDirs() }

func (n *Node) usageService() *machineops.UsageService {
	wd, failClosed := n.workRoots.StorageWorkDir(n.home, n.dir)
	return n.usageSvc.GetWithWorkDirGuard(usageMapHost{n: n}, wd, failClosed)
}

// rememberTrash/purgeOne keep the file-edit white-box tests on the node entry
// points; the ledger and purge engine live in machineops.
func (n *Node) rememberTrash(id, real string, bytes int64) {
	n.usageService().LedgerRemember(id, real, bytes)
}

func (n *Node) purgeOne(id proto.StorageTrashID) proto.StoragePurgeItem {
	return n.usageService().PurgeOne(id)
}
