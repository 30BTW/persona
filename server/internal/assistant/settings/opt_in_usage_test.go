package settings

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/db"
)

// savedData is a ModuleUsed for tests: the modules that hold data, the ones whose data cannot be read, and what was asked.
type savedData struct {
	used, unreadable []string
	asked            []string
}

func (s *savedData) has(_ context.Context, module string) (bool, error) {
	s.asked = append(s.asked, module)
	if slices.Contains(s.unreadable, module) {
		return false, errors.New(module + " data cannot be read")
	}
	return slices.Contains(s.used, module), nil
}

// frozenFalseStore is what a manager first installed on v0.19.0 to v0.26.0 leaves in settings, and a new v0.27.0
// install too: builtin_prior_manager=false and no opt_in_migrations.
func frozenFalseStore(t *testing.T, sw *db.ModuleSwitch) *platformtest.MemStore {
	t.Helper()
	memory := &platformtest.MemStore{}
	values := map[string]any{
		tasksKernelSeededKey:      true,
		db.BuiltinPriorManagerKey: false,
		extensionSandboxKey:       json.RawMessage(`{"seeded":true}`),
	}
	if sw != nil {
		values[db.ModulesSettingKey] = *sw
	}
	for key, value := range values {
		if err := memory.PutSetting(t.Context(), key, value); err != nil {
			t.Fatal(err)
		}
	}
	return memory
}

func savedSwitch(t *testing.T, st moduleSeedStore) db.ModuleSwitch {
	t.Helper()
	var sw db.ModuleSwitch
	if _, err := st.Setting(t.Context(), db.ModulesSettingKey, &sw); err != nil {
		t.Fatal(err)
	}
	return sw
}

func TestOptInUpgradeKeepsUsedModules(t *testing.T) {
	for _, tc := range []struct {
		name         string
		used         []string
		choice       *db.ModuleSwitch
		want         []string
		wantDisabled []string
		wantAsked    []string
	}{
		{name: "both used", used: []string{"health", "recording"}, want: []string{"health", "recording"}, wantAsked: []string{"health", "recording"}},
		{name: "only recording used", used: []string{"recording"}, want: []string{"recording"}, wantAsked: []string{"health", "recording"}},
		{name: "only health used", used: []string{"health"}, want: []string{"health"}, wantAsked: []string{"health", "recording"}},
		{name: "neither used", wantAsked: []string{"health", "recording"}},
		{name: "used but switched off", used: []string{"health", "recording"}, choice: &db.ModuleSwitch{Disabled: []string{"health", "recording"}},
			wantDisabled: []string{"health", "recording"}},
		{name: "one switched off, the other used", used: []string{"health", "recording"}, choice: &db.ModuleSwitch{Disabled: []string{"health"}},
			want: []string{"recording"}, wantDisabled: []string{"health"}, wantAsked: []string{"recording"}},
		{name: "switched on without data", choice: &db.ModuleSwitch{Enabled: []string{"health", "recording"}}, want: []string{"health", "recording"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			memory := frozenFalseStore(t, tc.choice)
			data := &savedData{used: tc.used}
			got := SeedModuleSwitch(t.Context(), memory, savedSwitch(t, memory), true, false, data.has, t.Logf)
			assertSeedModules(t, got, tc.want...)
			assertSeedModules(t, savedSwitch(t, memory), tc.want...)
			if !slices.Equal(got.Disabled, tc.wantDisabled) {
				t.Fatalf("disabled modules = %v, want %v", got.Disabled, tc.wantDisabled)
			}
			if !slices.Equal(data.asked, tc.wantAsked) {
				t.Fatalf("asked about %v, want %v", data.asked, tc.wantAsked)
			}
			assertOptInMigrationsSettled(t, memory, []string{"health", "recording"})

			// The second start asks nothing and writes nothing, whatever was saved meanwhile.
			later, writes := &savedData{used: []string{"health", "recording"}}, memory.Puts()
			again := SeedModuleSwitch(t.Context(), memory, savedSwitch(t, memory), true, false, later.has, t.Logf)
			assertSeedModules(t, again, tc.want...)
			if len(later.asked) != 0 || memory.Puts() != writes {
				t.Fatalf("second start asked about %v and wrote %d settings, want neither", later.asked, memory.Puts()-writes)
			}
		})
	}
}

func TestOptInUpgradeRetriesUnreadableUsage(t *testing.T) {
	memory := frozenFalseStore(t, nil)
	writes := memory.Puts()

	// Recording cannot be read: it stays on for this start. Health can, and holds nothing.
	got := SeedModuleSwitch(t.Context(), memory, db.ModuleSwitch{}, true, false, (&savedData{unreadable: []string{"recording"}}).has, t.Logf)
	assertSeedModules(t, got, "recording")
	if memory.Puts() != writes {
		t.Fatalf("unreadable usage wrote %d settings, want 0", memory.Puts()-writes)
	}

	got = SeedModuleSwitch(t.Context(), memory, savedSwitch(t, memory), true, false, nothingSaved, t.Logf)
	assertSeedModules(t, got)
	assertOptInMigrationsSettled(t, memory, []string{"health", "recording"})
}

// Only a frozen builtin_prior_manager=false leaves the question open: the other stores are decided by settings alone.
func TestOptInUpgradeAsksOnlyWhenSettingsCannotTell(t *testing.T) {
	for name, values := range map[string]map[string]any{
		"new install":       {},
		"interrupted start": {tasksKernelSeededKey: true},
		"older manager":     {db.BuiltinPriorManagerKey: true},
		"before the freeze": {extensionSandboxKey: json.RawMessage(`{"seeded":true}`)},
	} {
		t.Run(name, func(t *testing.T) {
			memory := &platformtest.MemStore{}
			for key, value := range values {
				if err := memory.PutSetting(t.Context(), key, value); err != nil {
					t.Fatal(err)
				}
			}
			data := &savedData{used: []string{"health", "recording"}}
			SeedModuleSwitch(t.Context(), memory, db.ModuleSwitch{}, true, false, data.has, t.Logf)
			if len(data.asked) != 0 {
				t.Fatalf("asked about %v, want nothing", data.asked)
			}
		})
	}
}
