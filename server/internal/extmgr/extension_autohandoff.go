package extmgr

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/autohandoff"
)

// builtinAutoHandoffMarket is the market the unattended built-in handoff
// resolves through. A SourceBuiltin row has no market origin, so it is treated
// as a candidate only against the host's official market, and only when the
// extension explicitly opted in and nothing else holds it (builtinHandoffHold).
func (h *Manager) builtinAutoHandoffMarket() (string, bool) {
	for _, v := range h.marketViews() {
		if extension.IsOfficialMarket(v.Spec) {
			return v.ID, true
		}
	}
	return "", false
}

// autoHandoffEligible reports whether p is a built-in the hub may hand off to
// the official market without an owner confirmation.
func (h *Manager) autoHandoffEligible(p *extension.Extension) bool {
	return p != nil && p.Record.Source == extension.SourceBuiltin && h.builtinHandoffHold(p) == ""
}

// builtinHandoffHold is why the hub does not hand built-in p off to the
// official market by itself, "" when it may. Every condition is fail-closed: one
// that is off or was uninstalled, a bootstrap failure, a pending grant, a module
// switch or a proxy row never becomes an automatic candidate. One in use that
// the owner never changed does, on a new hub as on an old one: its package asks
// for nothing more, and it is saved as it stands first (saveUnchangedBuiltin).
func (h *Manager) builtinHandoffHold(p *extension.Extension) string {
	r, reg := p.Record, h.extensions.reg
	d := h.extensions.handoffDecision(p, nil)
	if d.block != nil {
		if d.fromFile {
			return autohandoff.HubJSON
		}
		return autohandoff.BuiltinOnly
	}
	if len(d.services) > 0 && r.Enabled {
		return upgradeNeedsConsent
	}
	if reg.Orphan(r.ID) != nil { // left by a built-in this build does not have
		_, compiled := builtinext.LookupProgram(r.ID)
		retained, err := reg.SlotRetained(context.Background(), r.StorageKey())
		return autohandoff.HoldOrphan(r.Enabled, compiled || err != nil, retained)
	}
	hold := autohandoff.Hold(autohandoff.Facts{
		OptedIn:        reg.AutoBuiltinHandoffOptedIn(r.ID),
		Saved:          !r.MemoryOnlyBuiltin(), // the first owner edit creates the row
		Enabled:        r.Enabled,
		Finalized:      !r.InstalledAt.IsZero() && !r.UpdatedAt.IsZero(), // an uninstalled shell keeps UpdatedAt zero
		BootstrapOK:    !p.ReadOnly(),
		NoPendingGrant: p.PendingBuiltin == nil,
		NotSuperseded:  !r.SupersedesPackage(),
		ModuleOn:       !reg.ModuleHeld(r.ID),
		NotReadOnly:    !p.ReadOnly(),
	})
	if hold == autohandoff.Manual && !reg.CanHandoffBuiltin(r.ID) {
		return autohandoff.BuiltinOnly
	}
	if hold != "" {
		return hold
	}
	// The live registry state must match the store: a persisted SourceBuiltin
	// row of the same installation, or none for one that was never saved. A row
	// another actor replaced is not an automatic candidate.
	stored, err := reg.PersistedBuiltinRow(context.Background(), r.ID)
	if r.MemoryOnlyBuiltin() {
		retained, slotErr := reg.SlotRetained(context.Background(), r.StorageKey())
		return autohandoff.HoldUnsaved(stored != nil || err != nil || slotErr != nil, retained)
	}
	if err != nil || stored == nil || !stored.Enabled || stored.UpdatedAt.IsZero() || !stored.InstalledAt.Equal(r.InstalledAt) {
		return autohandoff.Blocked
	}
	return ""
}

// saveUnchangedBuiltin saves p, a built-in the owner never changed, as it stands just before its package takes its
// place, and returns it with its row; any other p comes back as it is. Without a row the package would start as a new
// installation (saveConfirmedBuiltin). It is refused when p changed since: a switch turned off meanwhile stays off.
func (h *Manager) saveUnchangedBuiltin(ctx context.Context, p *extension.Extension) (*extension.Extension, error) {
	if !p.Record.MemoryOnlyBuiltin() {
		return p, nil
	}
	reg := h.extensions.reg
	if err := reg.SetBuiltinEnabled(ctx, p.Record, p.Record.Enabled, extensionUpgradeActor); err != nil {
		return p, err
	}
	saved := reg.SnapshotExact(p.Record.ID)
	if saved == nil || !saved.Record.Enabled || saved.Record.Source != extension.SourceBuiltin {
		return p, extension.ErrSettingsMoved
	}
	return saved, nil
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
	return autohandoff.NotOffered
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
