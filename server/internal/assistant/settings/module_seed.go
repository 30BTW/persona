package settings

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/execpoolhost"
	"github.com/nwverse/persona/server/internal/modapi"
)

// DirectionsKey holds the saved direction book, including directions with no current leader.
const DirectionsKey = "assistant.directions"

const (
	tasksKernelSeededKey = "modules.tasks_kernel_seeded"
	personalTodosModule  = "personal-todos"
	taskWorkspaceModule  = "task-workspace"
)

type moduleSeedStore interface {
	Setting(context.Context, string, any) (bool, error)
	PutSetting(context.Context, string, any) error
}

type tasksKernelUsageStore interface {
	TasksKernelModuleUsage(context.Context) (db.TasksKernelModuleUsage, error)
}

// ModuleUsed reports whether the module holds data its owner saved. The code that owns the data answers it, read-only,
// before the knowledge base and the modules start; a module nobody answers for has none.
type ModuleUsed func(ctx context.Context, module string) (bool, error)

func StartupSwitch(ctx context.Context, store moduleSeedStore, workspaceConfigured func(context.Context) (bool, error), used ModuleUsed, logf func(string, ...any)) ModuleSwitch {
	if store == nil {
		return ModuleSwitch{}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var saved ModuleSwitch
	if _, err := store.Setting(ctx, db.ModulesSettingKey, &saved); err != nil {
		if logf != nil {
			logf("modules: reading the %s setting: %v; loading every built-in module but the opt-in ones", db.ModulesSettingKey, err)
		}
		return ModuleSwitch{}
	}
	configured, err := workspaceConfigured(ctx)
	if err != nil && logf != nil {
		logf("modules: reading assistant settings for inheritance: %v", err)
	}
	return ModuleSwitch(SeedModuleSwitch(ctx, store, db.ModuleSwitch(saved), err == nil, configured, used, logf))
}

// SeedModuleSwitch retains opt-in modules with saved usage or pre-opt-in deployment evidence at startup.
// The caller holds the manager's writer lease and passes the workspace preferences. Task module inheritance
// waits for a readable assistant profile.
func SeedModuleSwitch(ctx context.Context, st moduleSeedStore, sw db.ModuleSwitch, profileReadable, workspaceConfigured bool, used ModuleUsed, logf func(string, ...any)) db.ModuleSwitch {
	return seedModuleSwitch(ctx, st, sw, profileReadable, workspaceConfigured, modapi.OptInUpgradePreserveModules(), used, logf)
}

func seedModuleSwitch(ctx context.Context, st moduleSeedStore, sw db.ModuleSwitch, profileReadable, workspaceConfigured bool, optInTransitions []string, used ModuleUsed, logf func(string, ...any)) db.ModuleSwitch {
	var add []string
	var markSeeded bool
	var taskErr error
	if profileReadable {
		add, markSeeded, taskErr = tasksKernelSeed(ctx, st, sw, workspaceConfigured)
	}
	optIn := optInUpgradeSeed(ctx, st, sw, optInTransitions, used)
	add = append(add, optIn.add...)
	savedPools, poolErr := savedExecutionPools(ctx, st, sw)
	if savedPools {
		add = append(add, execpoolhost.ModuleID)
	}
	next := withModulesEnabled(sw, add...)
	if taskErr != nil || optIn.err != nil {
		if logf != nil {
			if taskErr != nil {
				logf("modules: %v; keeping affected modules on for this start", taskErr)
			}
			if optIn.err != nil {
				logf("modules: %v; keeping affected modules on for this start", optIn.err)
			}
		}
	} else if err := persistModuleSeed(ctx, st, next, len(add) > 0, markSeeded, optIn.settled, len(optIn.add) > 0); err != nil && logf != nil {
		logf("modules: saving inherited module choices: %v", err)
	}
	if poolErr != nil {
		if logf != nil {
			logf("modules: reading %s: %v; keeping %s on for this start", execpoolhost.PoolsSettingKey, poolErr, execpoolhost.ModuleID)
		}
		return withModulesEnabled(next, execpoolhost.ModuleID)
	}
	return next
}

func tasksKernelSeed(ctx context.Context, st moduleSeedStore, sw db.ModuleSwitch, workspaceConfigured bool) (add []string, complete bool, err error) {
	var seeded bool
	_, err = st.Setting(ctx, tasksKernelSeededKey, &seeded)
	if err == nil && seeded {
		return nil, false, nil
	}
	personalPending := !hasModuleChoice(sw, personalTodosModule)
	workspacePending := !hasModuleChoice(sw, taskWorkspaceModule)
	var usage db.TasksKernelModuleUsage
	if err != nil {
		err = fmt.Errorf("reading %s: %w", tasksKernelSeededKey, err)
	} else if probe, ok := st.(tasksKernelUsageStore); ok && (personalPending || (workspacePending && !workspaceConfigured)) {
		usage, err = probe.TasksKernelModuleUsage(ctx)
		if err != nil {
			err = fmt.Errorf("checking saved Tasks Kernel data: %w", err)
		}
	}
	if personalPending && (usage.HasPersonalTodos || err != nil) {
		add = append(add, personalTodosModule)
	}
	if workspacePending {
		workspaceUsed := workspaceConfigured || usage.HasTaskWorkspace
		if !workspaceUsed && err == nil {
			workspaceUsed, err = hasSavedDirections(ctx, st)
		}
		if workspaceUsed || err != nil {
			add = append(add, taskWorkspaceModule)
		}
	}
	return add, err == nil, err
}

func hasSavedDirections(ctx context.Context, st moduleSeedStore) (bool, error) {
	var directions map[string]struct{}
	if _, err := st.Setting(ctx, DirectionsKey, &directions); err != nil {
		return false, fmt.Errorf("reading %s: %w", DirectionsKey, err)
	}
	return len(directions) > 0, nil
}

// savedExecutionPools retains the pre-existing execution pools inheritance policy (#18707).
func savedExecutionPools(ctx context.Context, st moduleSeedStore, sw db.ModuleSwitch) (bool, error) {
	if hasModuleChoice(sw, execpoolhost.ModuleID) {
		return false, nil
	}
	var pools []json.RawMessage
	found, err := st.Setting(ctx, execpoolhost.PoolsSettingKey, &pools)
	return err == nil && found && len(pools) > 0, err
}

func persistModuleSeed(ctx context.Context, st moduleSeedStore, sw db.ModuleSwitch, changed, markSeeded bool, optInSettled []string, optInAdded bool) error {
	writes := make(map[string]any, 3)
	if changed {
		writes[db.ModulesSettingKey] = sw
	}
	if markSeeded {
		writes[tasksKernelSeededKey] = true
	}
	if optInSettled != nil {
		writes[optInMigrationsKey] = optInSettled
	}
	if len(writes) == 0 {
		return nil
	}
	if len(writes) > 1 {
		if batch, ok := st.(interface {
			PutSettings(context.Context, map[string]any) error
		}); ok {
			return batch.PutSettings(ctx, writes)
		}
	}
	// Fallback for narrow stores without PutSettings:
	// - When optInAdded is false (fresh install or upgrade adding no opt-in modules), settle
	//   optInMigrationsKey BEFORE writing modules so a crash before modules commits cannot leave
	//   modules.enabled populated without optInMigrationsKey (which would cause a subsequent
	//   FreezeBuiltinPriorManager / extension_sandbox seed to misclassify a fresh install as legacy).
	// - When optInAdded is true (existing deployment preserving opt-in modules), write modules before
	//   optInMigrationsKey so a crash before markers commit retries without losing preserved enables.
	// tasksKernelSeededKey is always written last so task-kernel seeding retries if modules fails.
	if !optInAdded && optInSettled != nil {
		if err := st.PutSetting(ctx, optInMigrationsKey, optInSettled); err != nil {
			return err
		}
	}
	if changed {
		if err := st.PutSetting(ctx, db.ModulesSettingKey, sw); err != nil {
			return err
		}
	}
	if optInAdded && optInSettled != nil {
		if err := st.PutSetting(ctx, optInMigrationsKey, optInSettled); err != nil {
			return err
		}
	}
	if markSeeded {
		return st.PutSetting(ctx, tasksKernelSeededKey, true)
	}
	return nil
}

func hasModuleChoice(sw db.ModuleSwitch, id string) bool {
	return slices.Contains(sw.Enabled, id) || slices.Contains(sw.Disabled, id)
}

func withModulesEnabled(sw db.ModuleSwitch, ids ...string) db.ModuleSwitch {
	if len(ids) == 0 {
		return sw
	}
	sw.Enabled = slices.Concat(sw.Enabled, ids)
	sw = CanonicalModuleSwitch(sw)
	if len(sw.Enabled) > 1 {
		sw.Enabled = slices.Compact(sw.Enabled)
	}
	return sw
}

// CanonicalModuleSwitch returns the switch with sorted lists and its default JSON shape.
func CanonicalModuleSwitch(sw db.ModuleSwitch) db.ModuleSwitch {
	sw.Disabled = slices.Clone(sw.Disabled)
	if sw.Disabled == nil {
		sw.Disabled = []string{}
	}
	slices.Sort(sw.Disabled)
	sw.Enabled = slices.Clone(sw.Enabled)
	slices.Sort(sw.Enabled)
	if len(sw.Enabled) == 0 {
		sw.Enabled = nil
	}
	return sw
}
