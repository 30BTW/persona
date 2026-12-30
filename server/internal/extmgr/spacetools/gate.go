// Package spacetools checks extension tool offers against host-owned space
// bindings, current declarations and the running installation.
//
//persona:layer application
package spacetools

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extension/hostmodule"
	"github.com/nwverse/persona/server/internal/modapi"
)

type spacePolicy interface {
	WorkspaceSpace(modapi.InstallationProviderStatus) (string, bool)
}

// Gate uses the configured owner even when its claim cannot currently be
// verified. A failed claim must never turn a private tool into a main tool.
type Gate struct {
	hostTools func(string) []hostmodule.HostToolDecl
	policy    modapi.ClaimedModulePolicy
	source    modapi.InstallationProviderSource
	bound     func(string, string) bool
	admit     func(context.Context, string, string, exttools.SpaceCall, connector.SpaceBinding) bool
	current   func(*extension.Extension, string) *host.Proc
}

func New(policy modapi.ClaimedModulePolicy, source modapi.InstallationProviderSource,
	bound func(string, string) bool, admit func(context.Context, string, string, exttools.SpaceCall, connector.SpaceBinding) bool,
	current func(*extension.Extension, string) *host.Proc, hostTools func(string) []hostmodule.HostToolDecl) Gate {
	return Gate{hostTools, policy, source, bound, admit, current}
}

func (g Gate) claimed(id string) bool {
	return g.policy != nil && string(g.policy.Contract().ID) == id
}

func (g Gate) HostBound(id, name string) bool {
	return g.claimed(id) || g.bound != nil && g.bound(id, name)
}

// A manager without a claim policy may still serve the legacy host catalog
// through its own admission callback. New sibling tools cannot use that fallback.
func (g Gate) needsClaim(id, name string) bool {
	if g.hostTools == nil {
		return false
	}
	tools := g.hostTools(id)
	for _, tool := range tools {
		if string(tool.ID) == name {
			return false
		}
	}
	return len(tools) > 0
}

// Protected consults the full manifest too. Switching off the last kind
// withdraws access instead of moving the extension into the main chat.
func (g Gate) Protected(p *extension.Extension, name string) bool {
	return p != nil && (g.HostBound(p.Record.ID, name) || g.needsClaim(p.Record.ID, name) ||
		p.Manifest != nil && len(p.Manifest.TrackKinds()) > 0 || p.Full != nil && len(p.Full.TrackKinds()) > 0)
}

func matches(r extension.Record, b connector.SpaceBinding) bool {
	return b.Valid() && r.ID == b.Extension() && r.Enabled && !r.InstalledAt.IsZero() &&
		db.ExtensionInstallationScope(r.StorageKey(), r.InstalledAt) == b.Installation()
}

func TrackAllows(p *extension.Extension, b connector.SpaceBinding) bool {
	return p != nil && p.Manifest != nil && matches(p.Record, b) && slices.Contains(p.Record.Granted.Hub, extension.ScopeSpaces) &&
		slices.ContainsFunc(p.Manifest.TrackKinds(), func(k extension.TrackKindItem) bool { return k.ID == b.Kind() })
}

// Scope survives a deferred approval whose resolution has a different context.
type Scope struct {
	call         exttools.SpaceCall
	binding      connector.SpaceBinding
	marked, main bool
}

func FromContext(ctx context.Context, assistant bool) Scope {
	main, _, _ := connector.ToolCallScopeOf(ctx)
	space, known, binding, guest, marked := connector.ToolCallSpaceOf(ctx)
	session, _ := connector.ToolCallSessionOf(ctx)
	attested, _ := connector.ToolCallAssistantOf(ctx)
	return Scope{exttools.NewSpaceCall(assistant && attested, space, known, session, guest, false), binding, marked, main}
}

// Run pins approvals and RPCs to one verified claim and process. Ordinary
// tools keep their lazy-start behavior through the zero value.
type Run struct {
	proc       *host.Proc
	generation uint64
	epoch      int64
	storage    modapi.StorageSpaceID
}

func (r Run) Call(ctx context.Context, proc *host.Proc, method string, params, out any) error {
	if r.proc == nil {
		return proc.Call(ctx, method, params, out)
	}
	if proc != r.proc {
		return host.ErrNotRunning
	}
	return proc.CallInRun(ctx, r.generation, method, params, out)
}

func (s Scope) Session() string { return s.call.SessionID() }

func (g Gate) Dispatch(ctx context.Context, s Scope, p *extension.Extension, name string, assistant bool, session string) (Run, bool) {
	if !g.Protected(p, name) {
		return Run{}, !s.marked || !s.call.Guest() && (!assistant || s.call.Known() && s.main)
	}
	if !s.marked || s.main || !assistant || session != s.call.SessionID() {
		return Run{}, false
	}
	return g.Admit(ctx, p, name, s.call, s.binding)
}

// Admit receives only resolved offers. The manager checks that the immutable
// manifest that supplied the declaration is still the effective one.
func (g Gate) Admit(ctx context.Context, p *extension.Extension, name string, c exttools.SpaceCall, b connector.SpaceBinding) (Run, bool) {
	if ctx.Err() != nil || p == nil || name == "" || !c.Assistant() || !c.Known() || c.Guest() || c.Visitor() || strings.TrimSpace(c.SessionID()) == "" ||
		c.Space() == "" || c.Space() != b.Space() || !matches(p.Record, b) {
		return Run{}, false
	}
	id := p.Record.ID
	if g.claimed(id) {
		policy, ok := g.policy.(spacePolicy)
		if !ok || g.source == nil || g.current == nil {
			return Run{}, false
		}
		status, err := g.source.ModuleProviderStatus(ctx)
		provider := status.Provider
		if err != nil || !status.Writes() || provider == nil || provider.Extension != id || provider.StorageKey != p.Record.StorageKey() ||
			provider.InstallationGeneration != p.Record.InstalledAt.UnixMicro() || provider.Identity.InstallationScope != b.Installation() || provider.SpaceID == "" {
			return Run{}, false
		}
		space, ok := policy.WorkspaceSpace(status)
		if !ok || space != b.Space() || b.Kind() != space {
			return Run{}, false
		}
		proc := g.current(p, name)
		if proc == nil {
			return Run{}, false
		}
		gen := proc.Generation()
		if gen == 0 || strconv.FormatUint(gen, 10) != provider.Identity.Run {
			return Run{}, false
		}
		return Run{proc, gen, status.Epoch, provider.SpaceID}, true
	}
	if g.needsClaim(id, name) {
		return Run{}, false
	}
	if g.HostBound(id, name) {
		return Run{}, g.admit != nil && g.admit(ctx, id, name, c, b)
	}
	return Run{}, TrackAllows(p, b)
}
