package extension

import (
	"context"
	"maps"
	"slices"
	"time"
)

// BuiltinBootstrap runs a slot's one-time migration. Only a compiled program
// has an in-memory default to initialize when the migration writes no row.
type BuiltinBootstrap func(ctx context.Context, store Store, row Record, compiled bool, checkEnable func() error) (inserted, enabled bool, err error)

func (registry *Registry) bootstrapBuiltins(ctx context.Context) {
	for _, id := range slices.Sorted(maps.Keys(registry.Bootstraps)) {
		bootstrap := registry.Bootstraps[id]
		compiled, _ := registry.builtinPresence(id)
		var row Record
		var manifest *Manifest
		if compiled {
			provider := registry.SnapshotExact(id)
			if provider == nil || !provider.Record.standardBuiltin {
				continue
			}
			row, manifest = provider.Record, provider.Manifest
		} else {
			entry, _ := retiredBuiltin(id)
			if !entry.importLegacy {
				continue
			}
			m, err := Parse(entry.manifest)
			if err != nil {
				registry.logf("bootstrap %s: %v", id, err)
				continue
			}
			if m.ID != id || m.Runtime == nil {
				registry.logf("bootstrap %s: %v", id, ErrIdentity)
				continue
			}
			// Preserve the compiled manifest's runtime identity without registering a program.
			m.Runtime.Command, m.Runtime.Args = Command{Path: "personad"}, []string{id}
			row = builtinRecord(m, true)
			manifest = m.Without(row.DisabledContributions)
		}
		row.NewInstallation = true
		row.InstalledAt = registry.now().UTC().Truncate(time.Microsecond)
		row.UpdatedAt = row.InstalledAt
		row.Enabled = true
		inserted, enabled, err := bootstrap(ctx, registry.store, row, compiled, func() error { return registry.canEnable(ctx, row, manifest) })
		if compiled {
			registry.mu.Lock()
			current := registry.extensions[id]
			current.Record.Enabled = enabled
			current.bootstrapFailed = err != nil
			current.problemErr, current.Problem = err, ""
			if err != nil {
				current.Problem = err.Error()
			} else if inserted {
				current.Record.InstalledAt = row.InstalledAt
				current.Record.UpdatedAt = row.UpdatedAt
				current.Record.memoryOnlyBuiltin = false
			}
			registry.mu.Unlock()
		}
		if err != nil {
			registry.logf("bootstrap %s: %v", id, err)
		}
	}
}

// ContributionProvider resolves one exact registry snapshot. Built-in state
// follows a verified handoff even if the catalog is offline. A fresh provider
// can serve the alias without acquiring the built-in's installation identity.
func (r *Registry) ContributionProvider(ctx context.Context, p *Extension) bool {
	if p == nil || p.Problem != "" || p.Full == nil || p.Full.ID != p.Record.ID {
		return false
	}
	row := p.Record
	if row.TrustedBuiltin() {
		return true
	}
	return row.freshPackage() && p.Full.Version == row.Version && r.VerifyContribution != nil &&
		r.VerifyContribution(ctx, p) == OfficialSigned()
}

// TrustedBuiltin is authority over built-in state. A fresh official provider
// may serve a contribution but can never gain this authority by doing so. The
// memory-only standard built-in keeps its compiled identity and nonzero runtime
// generation; this says nothing about a persisted row, which storage paths that
// require one check separately.
func (row Record) TrustedBuiltin() bool {
	return row.ID == row.StorageKey() && !row.InstalledAt.IsZero() &&
		(row.Source == SourceBuiltin && row.standardBuiltin || row.VerifiedBuiltinPredecessor())
}

// MemoryOnlyBuiltin reports whether the slot is served by a compiled standard
// built-in that has no persisted installation yet. It is deliberately read-only
// outside this package and never part of the record's serialized form.
func (row Record) MemoryOnlyBuiltin() bool { return row.memoryOnlyBuiltin }
