package settings

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/nwverse/persona/server/internal/db"
)

const (
	// optInMigrationsKey records the built-in module IDs whose default-on to opt-in upgrade transition
	// has been evaluated for this manager store. Recording settled IDs on both fresh installs and upgrades
	// keeps subsequent restarts idempotent and allows future built-in modules transitioning from default-on
	// to opt-in to inherit cleanly on existing deployments without re-enabling previously settled modules.
	optInMigrationsKey = "modules.opt_in_migrations"

	// extensionSandboxKey is written by extmgr on every completed manager boot since #3630. It serves
	// as fallback prior-deployment evidence only when migrations.builtin_prior_manager has not yet been
	// frozen by db.FreezeBuiltinPriorManager (i.e. direct upgrades from pre-#31865 builds).
	extensionSandboxKey = "extension_sandbox"
)

type optInUpgradeResult struct {
	add     []string
	settled []string // non-nil when optInMigrationsKey should be persisted
	err     error
}

// optInUpgradeSeed evaluates one-time default-on -> opt-in transitions for built-in modules listed in transitions.
//
// Fresh installations, and interrupted first starts that only wrote modules.tasks_kernel_seeded, have no
// prior-manager evidence, so all transitions are marked settled without writing a modules row or enabling any opt-in
// module.
//
// Existing deployments upgrading from a version prior to a module's transition have committed manager lifecycle
// evidence:
//   - previously settled opt-in migrations (covers all future built-in transitions added after this release,
//     since every install from this release forward records an exact settlement list on first start);
//   - an explicit migrations.builtin_prior_manager == true freeze; or
//   - for direct upgrades from pre-#31865 builds where migrations.builtin_prior_manager is absent, a seeded
//     extension_sandbox.
//
// A frozen builtin_prior_manager=false does not settle the question. Hubs first installed on v0.19.0 to v0.26.0
// (#31865 to #38778), where these modules were on by default, saved the same settings keys as new v0.27.0 installs,
// where they are off. There used decides, module by module: one that holds data its owner saved is preserved, the
// others stay off. used is asked for nothing else.
//
// Each unsettled transition without an explicit owner choice is preserved in modules.enabled once. Explicit
// disabled or enabled choices are never overwritten.
//
// On any read error, the unsettled modules it leaves undecided, unless explicitly chosen, stay enabled for this start
// and no settled marker is written so the next start retries cleanly.
func optInUpgradeSeed(
	ctx context.Context,
	st moduleSeedStore,
	sw db.ModuleSwitch,
	transitions []string,
	used ModuleUsed,
) optInUpgradeResult {
	normalized := canonicalSortedIDs(transitions)
	if len(normalized) == 0 {
		return optInUpgradeResult{}
	}
	var settled []string
	settledFound, err := st.Setting(ctx, optInMigrationsKey, &settled)
	if err != nil {
		return optInUpgradeResult{
			add: unselectedModules(sw, normalized),
			err: fmt.Errorf("reading %s: %w", optInMigrationsKey, err),
		}
	}
	settled = canonicalSortedIDs(settled)
	pending := unsettledModules(normalized, settled)
	if len(pending) == 0 {
		return optInUpgradeResult{}
	}
	unselected := unselectedModules(sw, pending)
	prior, frozen, err := priorManagerEvidence(ctx, st, settledFound && len(settled) > 0)
	if err != nil {
		return optInUpgradeResult{add: unselected, err: err}
	}
	var add []string
	switch {
	case prior:
		add = unselected
	case frozen:
		if add, err = usedModules(ctx, unselected, used); err != nil {
			return optInUpgradeResult{add: add, err: err}
		}
	}
	nextSettled := canonicalSortedIDs(slices.Concat(settled, pending))
	return optInUpgradeResult{add: add, settled: nextSettled}
}

// usedModules returns the modules that hold saved data, and those whose data cannot be read with the error.
func usedModules(ctx context.Context, modules []string, used ModuleUsed) ([]string, error) {
	var out []string
	var failed error
	for _, id := range modules {
		has, err := used(ctx, id)
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("checking saved %s data: %w", id, err))
		}
		if has || err != nil {
			out = append(out, id)
		}
	}
	return out, failed
}

// priorManagerEvidence reports what the settings alone say: prior, an existing deployment; or frozen, a manager first
// installed after the freeze was introduced (builtin_prior_manager=false). Neither is a new install.
func priorManagerEvidence(ctx context.Context, st moduleSeedStore, hasSettledOptIn bool) (prior, frozen bool, err error) {
	if hasSettledOptIn {
		return true, false, nil
	}
	// Honor the frozen prior-manager decision from db.FreezeBuiltinPriorManager first: a fresh Full or
	// Core-only install freezes false before seeding extension_sandbox and writing
	// modules.tasks_kernel_seeded, so an explicit false must never be overridden by those keys.
	var priorManager bool
	found, err := st.Setting(ctx, db.BuiltinPriorManagerKey, &priorManager)
	if err != nil {
		return false, false, fmt.Errorf("reading %s: %w", db.BuiltinPriorManagerKey, err)
	}
	if found {
		return priorManager, !priorManager, nil
	}
	// Direct upgrade from a pre-#31865 deployment where BuiltinPriorManagerKey does not exist yet:
	// rely on extension_sandbox.seeded (not modules.tasks_kernel_seeded, which can be committed on an
	// interrupted fresh first start before extmgr runs).
	var sandbox struct {
		Seeded bool `json:"seeded"`
	}
	if _, err := st.Setting(ctx, extensionSandboxKey, &sandbox); err != nil {
		return false, false, fmt.Errorf("reading %s: %w", extensionSandboxKey, err)
	}
	return sandbox.Seeded, false, nil
}

func unsettledModules(transitions, settled []string) []string {
	var pending []string
	for _, id := range transitions {
		if id != "" && !slices.Contains(settled, id) {
			pending = append(pending, id)
		}
	}
	return pending
}

func unselectedModules(sw db.ModuleSwitch, ids []string) []string {
	var out []string
	for _, id := range ids {
		if id != "" && !hasModuleChoice(sw, id) {
			out = append(out, id)
		}
	}
	return out
}

func canonicalSortedIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id != "" {
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		return nil
	}
	slices.Sort(out)
	return slices.Compact(out)
}
