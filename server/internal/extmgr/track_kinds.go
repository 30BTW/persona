package extmgr

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extmgr/spacetools"
)

// DomainTrackKinds returns the enabled extensions' declarative track kinds.
// The assistant validates their configurations before applying them. Disabled
// and removed contributions disappear without deleting any track records.
func (h *Manager) DomainTrackKinds(ctx context.Context) ([]extension.TrackKindItem, error) {
	var out []extension.TrackKindItem
	for _, k := range h.domainTrackKinds() {
		out = append(out, k.TrackKindItem)
	}
	return out, nil
}

// domainTrackKind is a contributed kind with the extension that contributes it: the hub's word, never the manifest's
// (TrackKindItem takes no such field), so the assistant can tell the conversations that kind's own extension opens in
// one of its spaces from those any other extension opens (assistant/track_space_md.go spaceStateRefusal).
type domainTrackKind struct {
	extension.TrackKindItem
	Extension string `json:"extension"`
	// Installation is the live installation generation the host pins when a track is created from this kind. A
	// reinstall of the same public id gets a different value and cannot inherit the space.
	Installation string `json:"installation,omitempty"`
}

func (h *Manager) domainTrackKinds() []domainTrackKind {
	if h.extensions == nil || h.extensions.reg == nil {
		return nil
	}
	var out []domainTrackKind
	for _, p := range h.extensions.reg.List() {
		if p.Record.Enabled && p.Problem == "" && p.Manifest != nil {
			installation := ""
			if !p.Record.InstalledAt.IsZero() {
				installation = db.ExtensionInstallationScope(p.Record.StorageKey(), p.Record.InstalledAt)
			}
			for _, item := range p.Manifest.TrackKinds() {
				out = append(out, domainTrackKind{TrackKindItem: item, Extension: p.Record.ID, Installation: installation})
			}
		}
	}
	return out
}

// DomainTrackKindsJSON is the small in-process seam used by the assistant: each kind with the extension that
// contributes it.
func (h *Manager) DomainTrackKindsJSON(context.Context) (json.RawMessage, error) {
	if !h.startedNow() {
		return nil, errAssistantOffline
	}
	return json.Marshal(h.domainTrackKinds())
}

func (h *Manager) toolGate() spacetools.Gate {
	return spacetools.New(h.opts.ClaimedModule, h, h.opts.HostSpaceBound, h.opts.HostSpaceAdmit, h.currentToolProcess, h.opts.HostTools)
}

func (h *Manager) currentToolProcess(p *extension.Extension, name string) *host.Proc {
	live, epoch := h.extensions.reg.SnapshotExactWithSettingsEpoch(p.Record.ID)
	if !sameExtensionRevision(p, live) || live.Problem != "" || !live.Record.Enabled {
		return nil
	}
	if h.hostManagedToolName(p.Record.ID, name) {
		if !live.HostMCPToolEnabled(name) {
			return nil
		}
	} else if !slices.Contains(live.Manifest.Items(mcpToolsPoint), name) {
		return nil
	}
	slot := Installation{host: h, provider: live, epoch: epoch}
	if runtime := slot.activeRuntime(); runtime != nil {
		return runtime.proc
	}
	return nil
}

// InstallationScope returns the current generation scope for an enabled extension (storage identity + installed
// microsecond), used by the assistant to synthesize a builtin-space binding. False when no live exact install.
func (h *Manager) InstallationScope(extensionID string) (string, bool) {
	if h.extensions == nil || h.extensions.reg == nil {
		return "", false
	}
	p := h.extensions.reg.SnapshotExact(extensionID)
	if p == nil || !p.Record.Enabled || p.Record.InstalledAt.IsZero() {
		return "", false
	}
	return db.ExtensionInstallationScope(p.Record.StorageKey(), p.Record.InstalledAt), true
}

func (h *Manager) verifiedSpaceExtension(binding exttools.SpaceBinding) (*extension.Extension, bool) {
	if h.extensions == nil || h.extensions.reg == nil || !binding.Valid() {
		return nil, false
	}
	p := h.extensions.reg.SnapshotExact(binding.Extension())
	if p == nil || p.Problem != "" || p.Manifest == nil || !spacetools.TrackAllows(p, binding) {
		return nil, false
	}
	return p, true
}

// VerifySpaceExtension verifies a host session action against the space's pinned installation.
func (h *Manager) VerifySpaceExtension(_ context.Context, binding exttools.SpaceBinding) bool {
	_, ok := h.verifiedSpaceExtension(binding)
	return ok
}

// ToolOffers resolves every tool offered to assistant conversations once, for a caller that decides a whole list.
// Offer resolution applies the contribution switch, shadowing and memory-source exclusions as every other call.
func (h *Manager) ToolOffers() exttools.Offers {
	out := exttools.Offers{}
	gate := h.toolGate()
	for _, t := range h.offeredTools(context.Background()) {
		name := string(t.item.ID)
		out[name] = exttools.NewOffer(t.item.Access, gate.Protected(t.ext, name),
			func(ctx context.Context, call exttools.SpaceCall, binding exttools.SpaceBinding) bool {
				_, ok := gate.Admit(ctx, t.ext, name, call, binding)
				return ok
			})
	}
	return out
}
