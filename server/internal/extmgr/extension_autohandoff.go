package extmgr

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/extension"
)

// builtinAutoHandoffMarket is the market the unattended built-in handoff
// resolves through. A SourceBuiltin row has no market origin, so it is treated
// as a candidate only against the host's official market, and only when the
// extension explicitly opted in and its persisted row is a real, finalized
// installation.
func (h *Manager) builtinAutoHandoffMarket() (string, bool) {
	for _, v := range h.marketViews() {
		if extension.IsOfficialMarket(v.Spec) {
			return v.ID, true
		}
	}
	return "", false
}

// autoHandoffEligible reports whether p is a persisted SourceBuiltin installation
// the hub may hand off to the official market without an owner confirmation.
func (h *Manager) autoHandoffEligible(p *extension.Extension) bool {
	return p != nil && p.Record.Source == extension.SourceBuiltin && h.builtinHandoffHold(p) == ""
}

// builtinHandoffHold is why the hub does not hand built-in p off to the
// official market by itself, "" when it may. Every condition is fail-closed: a
// fresh or disabled hub, a shell, a bootstrap failure, a pending grant, a module
// switch or a proxy row never becomes an automatic candidate.
func (h *Manager) builtinHandoffHold(p *extension.Extension) string {
	r, reg := p.Record, h.extensions.reg
	if h.extensions.voice != nil && h.extensions.isVoice(p) {
		return handoffHubJSON // its id, switch and upstreams are the file's
	}
	hold := autoHandoffHold(autoHandoffFacts{
		OptedIn:        reg.AutoBuiltinHandoffOptedIn(r.ID),
		PersistedRow:   !r.MemoryOnlyBuiltin(), // the first owner edit creates the row
		Enabled:        r.Enabled,
		Finalized:      !r.InstalledAt.IsZero() && !r.UpdatedAt.IsZero(), // an uninstalled shell keeps UpdatedAt zero
		BootstrapOK:    !p.ReadOnly(),
		NoPendingGrant: p.PendingBuiltin == nil,
		NotSuperseded:  !r.SupersedesPackage(),
		ModuleOn:       !reg.ModuleHeld(r.ID),
		NotReadOnly:    !p.ReadOnly(),
	})
	if hold == handoffManual && !reg.CanHandoffBuiltin(r.ID) {
		return handoffBuiltinOnly
	}
	if hold != "" {
		return hold
	}
	// The live registry state must match a persisted SourceBuiltin row of the
	// same installation. A row another actor replaced is not an automatic
	// candidate.
	stored := reg.PersistedBuiltinRow(context.Background(), r.ID)
	if stored == nil || !stored.Enabled || stored.UpdatedAt.IsZero() || !stored.InstalledAt.Equal(r.InstalledAt) {
		return handoffBlocked
	}
	return ""
}

// marketHandoff is where built-in p stands on its way to the official market
// (ExtensionView.MarketHandoff), "" for any other extension. up is its newer
// version when found: its state says it all, unless the built-in itself waits.
func (h *Manager) marketHandoff(p *extension.Extension, up ExtensionUpgrade, found bool) string {
	if p.Record.Source != extension.SourceBuiltin {
		return ""
	}
	if found && p.PendingBuiltin == nil {
		return up.State
	}
	if hold := h.builtinHandoffHold(p); hold != "" {
		return hold
	}
	if mid, ok := h.builtinAutoHandoffMarket(); ok {
		if _, _, err := h.marketEntry(mid, p.Record.ID); err == nil {
			return upgradeIncompatible // listed, but that package cannot take the built-in's place
		}
	}
	return handoffNotOffered
}

// upgradeMarketFor returns the market an installed extension upgrades from and
// whether this is the first SourceBuiltin -> market handoff (which skips
// cross-source version ordering). A built-in held only by its own pending grant
// has one too: candidateIn never lets it in unasked, and the owner is told.
func (h *Manager) upgradeMarketFor(p *extension.Extension) (mid string, builtin bool, ok bool) {
	if mid := upgradesFrom(p); mid != "" {
		return mid, false, true
	}
	if p.Record.Source == extension.SourceBuiltin && slices.Contains([]string{"", upgradeNeedsConsent}, h.builtinHandoffHold(p)) {
		if mid, exists := h.builtinAutoHandoffMarket(); exists {
			return mid, true, true
		}
	}
	return "", false, false
}
