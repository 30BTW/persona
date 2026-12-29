package extension

import (
	"context"
	"slices"
)

// ModuleSwitchReader reads one JSON settings row; the host database store
// implements it (db.DB.Setting).
type ModuleSwitchReader interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
}

// ModuleAliasPredicate reports whether id is a module alias the host knows.
// The host owns the alias list (modapi.ExtensionAliases), so the registry
// never hardcodes an extension id.
type ModuleAliasPredicate func(id string) bool

// ModuleOffExpansion adds the modules a switched-off parent also holds off
// (modapi.WithImpliedOff). The saved row lists only what the owner closed.
type ModuleOffExpansion func(disabled []string) []string

// InstallEnabled builds the InitialInstallEnabled decision for a genuinely new
// installation: a package whose id is a known module alias starts disabled
// when the saved modules switch closes it, by itself or through its parent;
// every other package, and an alias
// the owner never closed, starts enabled. The switch row is read while the
// install plan builds its record, so the row is born with the choice and the
// install commits it together with the record. A read error is returned and
// fails the install rather than silently defaulting the module on.
func InstallEnabled(reader ModuleSwitchReader, settingKey string, isAlias ModuleAliasPredicate, expand ModuleOffExpansion) func(context.Context, string) (bool, error) {
	return func(ctx context.Context, id string) (bool, error) {
		if reader == nil || isAlias == nil || !isAlias(id) {
			return true, nil
		}
		var saved struct {
			Disabled []string `json:"disabled"`
		}
		if _, err := reader.Setting(ctx, settingKey, &saved); err != nil {
			return false, err
		}
		return !slices.Contains(expand(saved.Disabled), id), nil
	}
}
