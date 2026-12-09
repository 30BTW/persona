package taskapp_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
)

func TestTasksGAUnseededLegacyDatabase(t *testing.T) {
	store := taskModulePostgresStore(t)
	ctx := t.Context()
	const personal, workspace = "personal-todos", "task-workspace"
	mustSeedSetting(t, store.TruncateForTest(ctx))
	mustSeedSetting(t, store.PutSetting(ctx, "assistant", json.RawMessage(`{"todos_v2":false,"tasks_kernel":false}`)))
	explicit := assistant.ModuleSwitch{Disabled: []string{workspace}}
	mustSeedSetting(t, store.PutSetting(ctx, "modules", explicit))
	seedTaskModuleRows(t, store, `INSERT INTO todos (id, title, due_date) VALUES ('legacy-reminder', 'Pay rent', '2026-09-01');
		INSERT INTO assistant_outside_directions (direction_id) VALUES ('legacy-direction')`)

	// An opted-out installation reaches the cutover with legacy usage and no completion marker.
	off := assistant.ReadModuleSwitch(ctx, store, t.Logf)
	if !slices.Contains(off, personal) || !slices.Contains(off, workspace) {
		t.Fatalf("disabled modules = %v, want both task modules off", off)
	}
	var seeded bool
	found, err := store.Setting(ctx, tasksKernelSeededKey, &seeded)
	mustSeedSetting(t, err)
	if found {
		t.Fatalf("opted-out boot wrote the seed marker = %v", seeded)
	}
	var profile map[string]json.RawMessage
	found, err = store.Setting(ctx, "assistant", &profile)
	mustSeedSetting(t, err)
	if !found || string(profile["todos_v2"]) != "false" || string(profile["tasks_kernel"]) != "false" {
		t.Fatalf("legacy Labs fields after boot were todos_v2=%s tasks_kernel=%s, want both stored as false", profile["todos_v2"], profile["tasks_kernel"])
	}

	// Before GA, turning on the Kernel lets the pending seed adopt a used module and honor the explicit choice.
	mustSeedSetting(t, store.PutSetting(ctx, "assistant", json.RawMessage(`{"todos_v2":false,"tasks_kernel":true}`)))
	inherited := assistant.ModuleSwitch{Disabled: []string{workspace}, Enabled: []string{personal}}
	checkTaskModuleBoot(t, store, inherited.Enabled, &inherited, true)
}
