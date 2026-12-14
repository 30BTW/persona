package extension

import (
	"context"
	"maps"
	"slices"
	"time"
)

type BuiltinBootstrap func(context.Context, Store, Record, func() error) error

func (registry *Registry) bootstrapBuiltins(ctx context.Context) {
	for _, id := range slices.Sorted(maps.Keys(registry.Bootstraps)) {
		bootstrap := registry.Bootstraps[id]
		provider := registry.SnapshotExact(id)
		if provider == nil || !provider.Record.standardBuiltin {
			continue
		}
		row := provider.Record
		row.NewInstallation = true
		row.InstalledAt = registry.now().UTC().Truncate(time.Microsecond)
		row.UpdatedAt = row.InstalledAt
		row.Enabled = true
		err := bootstrap(ctx, registry.store, row, func() error { return registry.canEnable(ctx, row, provider.Manifest) })
		registry.mu.Lock()
		current := registry.extensions[id]
		current.Record.Enabled = false
		current.bootstrapFailed = err != nil
		current.problemErr, current.Problem = err, ""
		if err != nil {
			current.Problem = err.Error()
		}
		registry.mu.Unlock()
		if err != nil {
			registry.logf("bootstrap %s: %v", id, err)
		}
	}
}

func (row Record) TrustedBuiltin() bool {
	return row.ID == row.StorageKey() && !row.InstalledAt.IsZero() &&
		(row.Source == SourceBuiltin && row.standardBuiltin || row.VerifiedBuiltinPredecessor())
}
