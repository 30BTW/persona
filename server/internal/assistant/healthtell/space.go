// The builtin Health space has no manifest track kind: the Manager binds it to the one claimed official
// installation generation. This file is the assistant-side composition of that restricted binding and the single
// authorization predicate shared by tool discovery and execution (healthhost.AuthorizeTool).
package healthtell

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/identity"
)

// BuiltinSpaceKind is the synthetic track kind of the host-managed Health space. It is never a plugin manifest kind:
// the generic track-kind mechanism therefore cannot admit another plugin to the space.
const BuiltinSpaceKind = identity.SpaceHealth

// StatusSource is the extmgr Manager's exact claim-status seam.
type StatusSource interface {
	ModuleProviderStatus(ctx context.Context) (healthhost.ProviderStatus, error)
}

// ScopeSource reports the live installation generation scope (stable storage key + installed microsecond).
type ScopeSource interface {
	InstallationScope(extensionID string) (string, bool)
}

// SpacePolicy authorizes Health tool discovery and execution and synthesizes the restricted space binding.
type SpacePolicy struct {
	status StatusSource
	scopes ScopeSource

	mu      sync.Mutex
	fetched time.Time
	cached  healthhost.ProviderStatus
}

// NewSpacePolicy wires the optional seams; a nil source fails closed for every claim decision.
func NewSpacePolicy(source any) *SpacePolicy {
	p := &SpacePolicy{}
	if s, ok := source.(StatusSource); ok {
		p.status = s
	}
	if s, ok := source.(ScopeSource); ok {
		p.scopes = s
	}
	return p
}

// Invalidate drops the short status cache after an authority or installation change.
func (p *SpacePolicy) Invalidate() {
	p.mu.Lock()
	p.fetched = time.Time{}
	p.mu.Unlock()
}

const spaceStatusTTL = time.Second

func (p *SpacePolicy) current(ctx context.Context) (healthhost.ProviderStatus, error) {
	if p == nil || p.status == nil {
		return healthhost.ProviderStatus{}, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fetched.IsZero() || time.Since(p.fetched) >= spaceStatusTTL {
		status, err := p.status.ModuleProviderStatus(ctx)
		if err != nil {
			return healthhost.ProviderStatus{}, err
		}
		p.cached, p.fetched = status, time.Now()
	}
	return p.cached, nil
}

// Evidence converts the extmgr/exttools caller evidence into the domain predicate's trusted inputs.
func Evidence(call exttools.SpaceCall) healthhost.ToolEvidence {
	return healthhost.NewToolEvidence(
		call.Assistant(), call.Space(), call.Known(), call.SessionID(), call.Guest(), call.Visitor(),
	)
}

// Authorize runs the shared predicate against the live claim status.
func (p *SpacePolicy) Authorize(ctx context.Context, call exttools.SpaceCall) healthhost.ToolDecision {
	status, err := p.current(ctx)
	if err != nil {
		// A status read failure is an unknown authority: fail closed.
		return healthhost.DenyDecision(healthhost.ReasonAuthority)
	}
	return healthhost.AuthorizeTool(status, Evidence(call))
}

// HealthBinding returns the Manager-established restricted binding for the builtin Health space and the verdict.
// The binding is empty unless the same predicate admits the caller; callers must not cache it across reinstalls.
func (p *SpacePolicy) HealthBinding(ctx context.Context, call exttools.SpaceCall) (exttools.SpaceBinding, healthhost.ToolDecision) {
	status, err := p.current(ctx)
	if err != nil {
		return exttools.SpaceBinding{}, healthhost.DenyDecision(healthhost.ReasonAuthority)
	}
	decision := healthhost.AuthorizeTool(status, Evidence(call))
	if !decision.Allow() {
		return exttools.SpaceBinding{}, decision
	}
	binding, ok := healthhost.Binding(status)
	if !ok || p.scopes == nil {
		return exttools.SpaceBinding{}, healthhost.DenyDecision(healthhost.ReasonInstallation)
	}
	scope, ok := p.scopes.InstallationScope(healthhost.ProviderID)
	if !ok || scope == "" || status.Provider.Identity.InstallationScope != "" && status.Provider.Identity.InstallationScope != scope {
		return exttools.SpaceBinding{}, healthhost.DenyDecision(healthhost.ReasonInstallation)
	}
	return connector.NewSpaceBinding(binding.Space(), BuiltinSpaceKind, healthhost.ProviderID, scope), decision
}

// Bound recognizes only the legacy host catalog. Manifest offers use the
// manager's installation snapshot and never need an entry in this catalog.
func Bound(extensionID, toolID string) bool {
	return extensionID == healthhost.ProviderID && slices.Contains(healthhost.DeviceToolNames(), toolID)
}

// Admit is the extmgr HostSpaceAdmit composition hook. It runs the same predicate as discovery and additionally
// pins the binding to the live generation scope.
func (p *SpacePolicy) Admit(ctx context.Context, extensionID, toolID string, call exttools.SpaceCall, binding exttools.SpaceBinding) bool {
	if !Bound(extensionID, toolID) {
		return false
	}
	if p == nil || p.status == nil {
		return false
	}
	status, err := p.status.ModuleProviderStatus(ctx)
	if err != nil || !healthhost.AuthorizeTool(status, Evidence(call)).Allow() {
		return false
	}
	if binding.Space() != identity.SpaceHealth || binding.Kind() != BuiltinSpaceKind || binding.Extension() != healthhost.ProviderID || !binding.Valid() {
		return false
	}
	if p.scopes == nil {
		return false
	}
	scope, ok := p.scopes.InstallationScope(healthhost.ProviderID)
	return ok && scope != "" && binding.Installation() == scope
}

// AdmitEvidence builds the exttools evidence for an assistant call from the root's verified facts.
func AdmitEvidence(assistant bool, space string, known bool, session string, guest, visitor bool) exttools.SpaceCall {
	return exttools.NewSpaceCall(assistant, space, known, session, guest, visitor)
}
