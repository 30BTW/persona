package assistant

import (
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
)

// What the plan keeps of a start (storedLaunch): the task's own launcher, model, effort, speed and tier, never what the
// try resolved for it; what the try put in place of the resolved launch (a launcher the computer has for a default it
// lacks, what an engine ran instead) unless a policy decided it; the permission the try settled unless a policy's preset
// brought it; and the task's own ultracode and agy_mode where a policy filled them in. CallerPermission separately drives the next start.
func TestStoredLaunchIsTheTasksOwn(t *testing.T) {
	on := true
	boost, none := "boost", ""
	emptyPermission, explicitPermission := "", "acceptEdits"
	for _, c := range []struct {
		name   string
		task   PlanTask // what the try left on the task (resolved, fitted, run)
		own    models.StartPick
		caller *string
		filled models.StartFill
		named  models.StartNamed
		want   models.StartPick
	}{
		{"read back before any try", PlanTask{Launcher: "first", Model: "model-one", Tier: "deep"}, models.StartPick{}, nil, models.StartFill{}, models.StartNamed{},
			models.StartPick{Launcher: "first", Model: "model-one", Tier: "deep"}},
		{"a tier or the default resolved it",
			PlanTask{Launcher: "first", Model: "model-one", Effort: "high", Speed: "fast", Tier: "deep", Permission: "bypassPermissions"},
			models.StartPick{Tier: "deep", Permission: "default"}, nil, models.StartFill{}, models.StartNamed{},
			models.StartPick{Tier: "deep", Permission: "bypassPermissions"}},
		{"generated permission stays settled with empty caller provenance", PlanTask{Permission: "bypassPermissions"},
			models.StartPick{}, &emptyPermission, models.StartFill{}, models.StartNamed{}, models.StartPick{Permission: "bypassPermissions"}},
		{"explicit caller provenance does not replace the settled mode", PlanTask{Permission: "bypassPermissions"},
			models.StartPick{Permission: "acceptEdits"}, &explicitPermission, models.StartFill{}, models.StartNamed{},
			models.StartPick{Permission: "bypassPermissions"}},
		{"policy preset keeps the current settled permission", PlanTask{Permission: "acceptEdits"},
			models.StartPick{}, &emptyPermission, models.StartFill{Preset: true}, models.StartNamed{},
			models.StartPick{Permission: "acceptEdits"}},
		{"policy preset keeps an explicit caller's own permission", PlanTask{Permission: "bypassPermissions"},
			models.StartPick{Permission: "acceptEdits"}, &explicitPermission, models.StartFill{Preset: true}, models.StartNamed{},
			models.StartPick{Permission: "acceptEdits"}},
		{"the computer lacked the default", PlanTask{Launcher: "claude", Effort: "low"},
			models.StartPick{Model: "model-three", Effort: "low"}, nil, models.StartFill{}, models.StartNamed{Launcher: true, NoModel: true},
			models.StartPick{Launcher: "claude", Effort: "low"}},
		{"an engine stood in with the model it offers", PlanTask{Launcher: "second", Model: "model-one", Effort: "high"},
			models.StartPick{Tier: "deep"}, nil, models.StartFill{}, models.StartNamed{Launcher: true},
			models.StartPick{Launcher: "second"}},
		{"an engine ran its own default model", PlanTask{Launcher: "first", Effort: "high"},
			models.StartPick{Model: "model-three"}, nil, models.StartFill{}, models.StartNamed{NoModel: true},
			models.StartPick{}},
		{"an engine ran another effort", PlanTask{Launcher: "first", Model: "model-one", Effort: "low"},
			models.StartPick{Effort: "high"}, nil, models.StartFill{}, models.StartNamed{Effort: true},
			models.StartPick{Effort: "low"}},
		{"an engine lowered the policy's effort", PlanTask{Launcher: "first", Effort: "low"},
			models.StartPick{}, nil, models.StartFill{Effort: true}, models.StartNamed{Effort: true},
			models.StartPick{}},
		{"an engine replaced a policy preset's launcher", PlanTask{Launcher: "second", Model: "model-four", Tier: "", Permission: "bypassPermissions"},
			models.StartPick{Permission: "acceptEdits"}, nil, models.StartFill{Preset: true}, models.StartNamed{Launcher: true},
			models.StartPick{Permission: "acceptEdits"}},
		{"a policy's ultracode", PlanTask{Launcher: "first", Ultracode: &on}, models.StartPick{}, nil, models.StartFill{Ultracode: true}, models.StartNamed{},
			models.StartPick{}},
		{"a policy's agy_mode", PlanTask{Launcher: "agy", AgyMode: &boost}, models.StartPick{}, nil, models.StartFill{AgyMode: true}, models.StartNamed{},
			models.StartPick{}},
		{"a caller's explicit agy_mode opt-out", PlanTask{Launcher: "agy", AgyMode: &none}, models.StartPick{AgyMode: &none}, nil, models.StartFill{}, models.StartNamed{},
			models.StartPick{AgyMode: &none}},
		{"a caller's own agy_mode", PlanTask{Launcher: "agy", AgyMode: &boost}, models.StartPick{AgyMode: &boost}, nil, models.StartFill{}, models.StartNamed{},
			models.StartPick{AgyMode: &boost}},
	} {
		t.Run(c.name, func(t *testing.T) {
			task := c.task
			if c.name != "read back before any try" {
				own := c.own
				task.callerPick = &own
			}
			task.startFilled, task.startNamed, task.CallerPermission = c.filled, c.named, c.caller
			if got := task.storedLaunch(); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("stored %+v, want %+v", got, c.want)
			}
		})
	}
}
