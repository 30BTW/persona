package rolepipeline

import (
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type stageLauncher bool

func (l stageLauncher) AllowAll() bool                     { return bool(l) }
func (l stageLauncher) AllowAllOver(string) bool           { return bool(l) }
func (l stageLauncher) SupportsPermissionMode(string) bool { return true }

func drawLaunch(rt *rapid.T, what string) assistantwire.ResolvedLaunchWire {
	return assistantwire.ResolvedLaunchWire{
		Runtime:      rapid.SampledFrom([]string{"claude", "codex", "agy", ""}).Draw(rt, what+" runtime"),
		Capability:   rapid.SampledFrom([]string{"readonly", "readonly", "workspace", "full"}).Draw(rt, what+" capability"),
		ReadonlyMode: rapid.SampledFrom([]string{"prompt", "prompt", "sandbox", ""}).Draw(rt, what+" readonly_mode"),
	}
}

// The session of the stage before takes an enforced stage only if it is no session on instructions alone, and the
// guard is no reason to leave it for any other stage (#46122).
func TestRapidLosesReadonlyGuard(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		prior, next := drawLaunch(rt, "prior"), drawLaunch(rt, "next")
		lost := losesReadonlyGuard(prior, next)
		if next.EnforcesReadonly() && !lost && prior.PromptOnlyReadonly() {
			rt.Fatalf("an enforced stage would run in a session on instructions alone: %+v after %+v", next, prior)
		}
		if lost && (next.Capability != "readonly" || next.PromptOnlyReadonly() || !prior.PromptOnlyReadonly()) {
			rt.Fatalf("the guard forces a new Agent without need: %+v after %+v", next, prior)
		}
	})
}

// A read-only stage is either enforced, whatever mode the start names, or names the mode it runs in on instructions
// alone. A writable stage is neither.
func TestRapidWorkerParamsHoldReadonlyStages(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		launch, role := drawLaunch(rt, "stage"), rapid.Bool().Draw(rt, "read-only role")
		fit := stageLauncher(rapid.Bool().Draw(rt, "allow all"))
		params := WorkerParams(launch, role, func() dispatchcap.TaskLauncher { return fit }, "")
		mode, named := params["permission_mode"]
		launch.ApplyToParams(params, true)
		readonly := launch.Capability == "readonly"
		if (params["readonly"] == true) != readonly || (params["enforce_readonly"] == true) != launch.EnforcesReadonly() {
			rt.Fatalf("params %v for %+v", params, launch)
		}
		if named != launch.PromptOnlyReadonly() || named && mode == proto.ModePlan && (bool(fit) || !role) {
			rt.Fatalf("permission_mode = %v (named %t) for %+v", mode, named, launch)
		}
	})
}
