package rolepipeline

import (
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// WorkerParams are the start parameters every stage Agent and review seat shares. A read-only stage on instructions
// alone names its mode. An enforced one names none, so the resolved launch supplies the legacy plan value beside
// enforce_readonly.
func WorkerParams(resolved assistantwire.ResolvedLaunchWire, readonlyRole bool, fit func() dispatchcap.TaskLauncher, key proto.StartIdempotencyKey) map[string]any {
	params := map[string]any{"cwd": resolved.Workdir}
	if key != "" {
		params["idempotency_key"] = key
	}
	if resolved.Capability == "readonly" {
		params["readonly"] = true
	}
	if resolved.PromptOnlyReadonly() {
		params["permission_mode"] = dispatchcap.PromptOnlyReadonlyMode(fit(), readonlyRole)
	}
	return params
}

// losesReadonlyGuard reports whether prior runs on instructions alone while next must be enforced: the owner turned
// the protection back on between two read-only stages, and a running Agent cannot gain the guard.
func losesReadonlyGuard(prior, next assistantwire.ResolvedLaunchWire) bool {
	return prior.PromptOnlyReadonly() && next.EnforcesReadonly()
}
