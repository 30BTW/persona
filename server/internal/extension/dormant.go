package extension

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
)

// Dormant rows (#16263, docs/architecture/core-and-modules.md "Modules from extensions"). A module an installed
// extension may supply (modapi.ExtensionModules) leaves rows of its id behind in two cases: a build without its
// built-in finds the built-in's row (an orphan), or the modules setting switched the module off. Load sets those rows
// aside instead of reading them: they are not listed, nothing runs them and nothing in them changes, including their
// sealed secrets and files. Load never fails because of one. An install from the official market adopts an orphan
// in place (adoptDormant), confirmed by the owner or, when it adds no permission, by the hub itself (AutoAdoptPlan). A
// registered built-in can also be held and restored live.

type moduleHold struct {
	off      bool
	compiled bool       // this build has the built-in, though it was held before it registered (HoldBuiltin)
	builtin  *Extension // the registered built-in while held, including its identity and preferences
}

// HoldModule records the module switch for id. It reports whether a registered built-in was withdrawn or restored.
// The host registers built-ins before Load and applies runtime changes after this call releases the registry locks.
func (r *Registry) HoldModule(id string, off bool) bool {
	r.operationMu.Lock() // serialize with extension settings and package commits
	defer r.operationMu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	hold := r.moduleHolds[id]
	hold.off = off
	p := r.extensions[id]
	changed := false
	switch {
	case off && p != nil && p.Record.Source == SourceBuiltin:
		hold.builtin = p
		delete(r.extensions, id)
		changed = true
	case !off && hold.builtin != nil:
		row := r.dormant[id]
		if row.Source == SourceInstalled && r.handoffs[id] {
			r.loadHandoff(context.Background(), hold.builtin, row)
		} else {
			if row.Source == SourceBuiltin {
				r.loadBuiltinRow(hold.builtin, row)
			} else if row.InstalledAt.IsZero() && hold.builtin.Record.InstalledAt.IsZero() {
				// The module was off during Load, so no row was read for this fresh slot and the startup pass
				// could not mark it. It still has no persisted owner when the module is switched back on.
				r.markMemoryOnlyLocked(hold.builtin)
			}
			r.extensions[id] = hold.builtin
		}
		hold.builtin = nil
		delete(r.dormant, id)
		changed = true
	}
	r.moduleHolds[id] = hold
	if changed {
		r.settingsWriteLocked(id).finishLocked()
	}
	return changed
}

// HoldBuiltin holds id's switched-off module as HoldModule does, for a built-in this build has but does not register
// while its module is off.
func (r *Registry) HoldBuiltin(id string) {
	r.HoldModule(id, true)
	r.mu.Lock()
	defer r.mu.Unlock()
	hold := r.moduleHolds[id]
	hold.compiled = true
	r.moduleHolds[id] = hold
}

// HeldBuiltins are the ids of the built-ins a switched-off module withdrew, in order: no list shows them. One whose
// place an installed package already took is not among them.
func (r *Registry) HeldBuiltins() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var ids []string
	for _, id := range slices.Sorted(maps.Keys(r.moduleHolds)) {
		hold := r.moduleHolds[id]
		if hold.off && (hold.compiled || hold.builtin != nil) && r.extensions[id] == nil && r.dormant[id].Source != SourceInstalled {
			ids = append(ids, id)
		}
	}
	return ids
}

// ModuleHeld reports whether the module switch is holding this extension's identity dormant.
func (r *Registry) ModuleHeld(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.moduleHolds[id].off
}

// holdsDormant: Load sets row aside when its module is switched off, or when it is a built-in's row that no
// registered built-in (cur) serves. The second case does not require a moduleHolds entry: retiring a built-in's
// registration must not turn its persisted row into an apparently free slot. Called with r.mu held.
func (r *Registry) holdsDormant(row Record, cur *Extension) bool {
	if r.moduleHolds[row.ID].off {
		return true
	}
	return row.Source == SourceBuiltin && (cur == nil || cur.Record.Source != SourceBuiltin)
}

// dormantFor finds a held row by its public id, stable storage key or one of its aliases. Called with r.mu held.
func (r *Registry) dormantFor(id string) (Record, bool) {
	if row, ok := r.dormant[id]; ok {
		return row, true
	}
	for _, row := range r.dormant {
		if row.ID == id || row.StorageKey() == id || slices.Contains(row.Aliases, id) {
			return row, true
		}
	}
	return Record{}, false
}

// adoptDormant lets the new install row of preview pv take over the dormant row held of the same id, or refuses it
// with ErrIdentity and writes nothing. Only an orphaned built-in row of a module left on is taken over, and only by
// a package of that id from the official market, verified with its current signing key, that provides every
// contribution the built-in's manifest names. The row keeps the owner's settings, switch and contribution choices and
// is marked as the built-in's verified successor, so its storage key, sealed secrets, data and the transcription
// pinned to it stay the built-in's. guardHandoff pins the stored row, so the write fails when it changed since Load.
// Called with r.mu held, from validatePlan: every install entry point (market, bundle, upload, command line) commits
// through it. auto: nobody confirmed the package (AutoAdoptPlan), so the row must also be on, the package must ask for
// nothing more than the row was granted, and no uninstalled generation may have left settings in the slot.
func (r *Registry) adoptDormant(ctx context.Context, held Record, pv *Preview, m *Manifest, requested string, row *Record, auto bool) error {
	if r.moduleHolds[held.ID].off || held.Source != SourceBuiltin || held.StorageKey() != m.ID || pv.replaces != "" {
		return ErrIdentity
	}
	orphan := &Extension{Record: held}
	if err := r.checkHandoffPreview(orphan, pv, requested); err != nil {
		return err
	}
	var builtin Manifest
	if err := json.Unmarshal(held.Manifest, &builtin); err != nil {
		return ErrIdentity
	}
	needed := builtin.Contributions()
	if len(needed) == 0 || !OffersEvery(needed, m) { // none: what the built-in served is unknown, nothing can stand in for it
		return ErrIdentity
	}
	if auto {
		orphan.Full = &builtin
		if !held.Enabled || AutoUpgradeNeedsConsent(orphan, m) {
			return ErrIdentity
		}
		if err := r.checkRetainedSlotCollision(ctx, &held); err != nil {
			return err
		}
	}
	row.Config = compactConfig(held.Config)
	row.Enabled = held.Enabled
	row.DisabledContributions = m.StartsOff(&builtin, held.DisabledContributions)
	row.PackOff = slices.Clone(held.PackOff)
	row.BuiltinPredecessor = true
	row.PreviousOrigin, row.PreviousVersion = builtinOrigin(m.ID), held.Version
	row.NewInstallation = false
	return r.guardHandoff(ctx, orphan, row)
}

// Orphan is the row that built-in id, which this registry does not have, left behind: its record and the manifest it
// was saved with. It is nil when there is none, when its module is switched off, or when that manifest cannot be read.
func (r *Registry) Orphan(id string) *Extension {
	r.mu.Lock()
	defer r.mu.Unlock()
	row, ok := r.dormant[id]
	if !ok || row.Source != SourceBuiltin || r.moduleHolds[id].off || r.extensions[id] != nil {
		return nil
	}
	var m Manifest
	if json.Unmarshal(row.Manifest, &m) != nil || m.ID != id {
		return nil
	}
	return snapshotExtension(&Extension{Record: row, Full: &m, Manifest: &m})
}

// Orphans are the rows Orphan finds, by id. No list shows them.
func (r *Registry) Orphans() []*Extension {
	r.mu.Lock()
	ids := slices.Sorted(maps.Keys(r.dormant))
	r.mu.Unlock()
	var out []*Extension
	for _, id := range ids {
		if p := r.Orphan(id); p != nil {
			out = append(out, p)
		}
	}
	return out
}

// DormantKeys are the storage keys of the rows Load set aside: still installed, though not listed.
func (r *Registry) DormantKeys() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.dormant))
	for _, row := range r.dormant {
		out = append(out, row.StorageKey())
	}
	slices.Sort(out)
	return out
}
