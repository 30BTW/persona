package agentexec

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// ErrModelInvokerNotFound is the sentinel behind a typed miss from
// LookupModelInvoker. Callers can errors.Is it to distinguish an unknown
// family/protocol from a failure inside the adapter.
var ErrModelInvokerNotFound = errors.New("agentexec: no model invoker registered for adapter key")

// ModelInvokerNotFoundError names the exact key that had no ModelInvoker. It is
// returned rather than a silent default driver so an unregistered family fails
// closed.
type ModelInvokerNotFoundError struct {
	Key AdapterKey
}

func (e *ModelInvokerNotFoundError) Error() string {
	return fmt.Sprintf("%s: %q/%q", ErrModelInvokerNotFound, e.Key.Family, e.Key.Protocol)
}

func (e *ModelInvokerNotFoundError) Unwrap() error { return ErrModelInvokerNotFound }

// LookupModelInvoker resolves one typed model invoker. A miss is a
// *ModelInvokerNotFoundError wrapping ErrModelInvokerNotFound.
func LookupModelInvoker(r *Registry, key AdapterKey) (ModelInvoker, error) {
	if r == nil {
		return nil, &ModelInvokerNotFoundError{Key: key}
	}
	invoker, ok := r.ModelInvokers.Lookup(key)
	if !ok {
		return nil, &ModelInvokerNotFoundError{Key: key}
	}
	return invoker, nil
}

// LookupDynamicModelInvoker resolves a connected driver's live model.run
// capability. The descriptor and invoker must both be dynamic registrations at
// the same adapter key, and the descriptor must declare both model invocation
// and the model-run behavior. A selected runtime id is authoritative: it never
// falls back to a different runtime that merely shares the family. Family-only
// lookup is used when no runtime id is supplied.
func LookupDynamicModelInvoker(r *Registry, runtimeID, family string) (ModelInvoker, DriverDescriptor, AdapterKey, bool) {
	var zeroInvoker ModelInvoker
	var zeroDescriptor DriverDescriptor
	var zeroKey AdapterKey
	if r == nil {
		return zeroInvoker, zeroDescriptor, zeroKey, false
	}
	runtimeID = strings.TrimSpace(runtimeID)
	family = strings.TrimSpace(family)
	id, runtimeMatch := runtimeID, true
	if runtimeID == "" {
		id, runtimeMatch = family, false
	}
	if id == "" {
		return zeroInvoker, zeroDescriptor, zeroKey, false
	}
	for _, key := range r.Descriptors.Keys() {
		desc, ok := r.Descriptors.LookupDynamic(key)
		if !ok {
			continue
		}
		if runtimeMatch {
			if !matchesDynamicRuntimeID(key, desc, id) {
				continue
			}
		} else if !matchesDynamicFamily(key, desc, id) {
			continue
		}
		if !desc.Uses.ModelInvocation || !desc.Behaviors.ModelRun {
			continue
		}
		invoker, ok := r.ModelInvokers.LookupDynamic(key)
		if !ok || invoker == nil {
			continue
		}
		return invoker, desc, key, true
	}
	return zeroInvoker, zeroDescriptor, zeroKey, false
}

func matchesDynamicRuntimeID(key AdapterKey, desc DriverDescriptor, id string) bool {
	id = strings.TrimSpace(id)
	if id == "" {
		return false
	}
	return matchesRuntimeID(desc, id) ||
		strings.EqualFold(strings.TrimSpace(string(key.Family)), id) ||
		strings.EqualFold(strings.TrimSpace(string(desc.Identity.Family)), id)
}

func matchesDynamicFamily(key AdapterKey, desc DriverDescriptor, family string) bool {
	return desc.MatchesFamily(family) || matchesDynamicRuntimeID(key, desc, family)
}

// ValidateDynamicModelEffort applies the connected descriptor's own effort
// vocabulary. Empty effort means the driver chooses its default.
func ValidateDynamicModelEffort(desc DriverDescriptor, effort string) error {
	if effort == "" || desc.AcceptsEffort(effort) {
		return nil
	}
	return fmt.Errorf("effort %q is not supported by driver %q", effort, desc.Identity.Family)
}

// ModelInvokeRequest is one isolated model.run. Timeout is the typed deadline error to return when the run's context
// wins. VerifiedRuntime: the launcher belongs to a connected runtime the node verified as its own account, so the CLI
// that runtime runs answers.
type ModelInvokeRequest struct {
	Params          proto.ModelRunParams
	Timeout         error
	VerifiedRuntime bool
}

// ModelInvoker answers one model.run for its AdapterKey, from the audited command to its isolated directory. It never
// answers with another launcher or account than the one asked for. Implementations are safe for concurrent use.
type ModelInvoker interface {
	Invoke(context.Context, ModelInvokeRequest) (proto.ModelRunAnswer, error)
}

// OrchestratorInvoker is an invoker whose CLI runs the planner and executor models of an Orchestrator.
type OrchestratorInvoker interface {
	// CheckOrchestrator refuses settings its CLI would ignore.
	CheckOrchestrator(proto.ModelRunParams) error
}

// ModelRunChecker is an invoker whose isolation can fail for a launcher whose ordinary turn succeeds, so a check for
// model.run goes through it.
type ModelRunChecker interface {
	CheckRun(ctx context.Context, launcher, model, prompt string) proto.LauncherCheck
}

// ModelRunKey is the adapter key of a family's own CLI for model.run. A family with no invoker has a key too: its
// lookup is a typed miss, never a default driver.
func ModelRunKey(family Family) AdapterKey {
	return AdapterKey{Family: family, Protocol: ProtocolHeadlessCLI}
}

// InvokeDynamicModel runs one request on the connected driver LookupDynamicModelInvoker found, with that driver's own
// limits. An effort or Orchestrator settings it does not take are errors rather than reasons to fall back.
func InvokeDynamicModel(ctx context.Context, driver ModelInvoker, desc DriverDescriptor, req ModelInvokeRequest) (proto.ModelRunAnswer, error) {
	if !req.Params.Orchestrator.Empty() {
		return proto.ModelRunAnswer{}, errors.New("model.run: orchestrator settings require an Antigravity launcher")
	}
	if err := ValidateDynamicModelEffort(desc, req.Params.Effort); err != nil {
		return proto.ModelRunAnswer{}, fmt.Errorf("model.run: %s: %w", req.Params.Launcher, err)
	}
	if deadline, ok := ctx.Deadline(); ok {
		req.Params.TimeoutMS = max(1, time.Until(deadline).Milliseconds())
	}
	return driver.Invoke(ctx, req)
}
