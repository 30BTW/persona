package settings

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"pgregory.net/rapid"
)

func TestOptInUpgradeFreshInstallStaysDefaultOff(t *testing.T) {
	ctx := t.Context()
	memory := &platformtest.MemStore{}

	got := SeedModuleSwitch(ctx, memory, db.ModuleSwitch{}, true, false, nothingSaved, t.Logf)
	assertSeedModules(t, got)
	if found, err := memory.Setting(ctx, db.ModulesSettingKey, &db.ModuleSwitch{}); err != nil || found {
		t.Fatalf("fresh install persisted modules switch: found=%v err=%v", found, err)
	}
	assertOptInMigrationsSettled(t, memory, modapi.OptInUpgradePreserveModules())

	// Simulate post-boot sandbox seeding and prior-manager freeze on a fresh install, then restart.
	if err := memory.PutSetting(ctx, extensionSandboxKey, map[string]any{"seeded": true}); err != nil {
		t.Fatal(err)
	}
	if err := memory.PutSetting(ctx, db.BuiltinPriorManagerKey, false); err != nil {
		t.Fatal(err)
	}
	putsBefore := memory.Puts()
	got = SeedModuleSwitch(ctx, memory, db.ModuleSwitch{}, true, false, nothingSaved, t.Logf)
	assertSeedModules(t, got)
	if memory.Puts() != putsBefore {
		t.Fatalf("restarted fresh install performed %d writes, want 0", memory.Puts()-putsBefore)
	}

	// A fresh store where BuiltinPriorManagerKey was explicitly frozen to false is still a fresh install.
	frozenFresh := &platformtest.MemStore{}
	if err := frozenFresh.PutSetting(ctx, db.BuiltinPriorManagerKey, false); err != nil {
		t.Fatal(err)
	}
	got = SeedModuleSwitch(ctx, frozenFresh, db.ModuleSwitch{}, true, false, nothingSaved, t.Logf)
	assertSeedModules(t, got)
	assertOptInMigrationsSettled(t, frozenFresh, modapi.OptInUpgradePreserveModules())
}

func TestOptInUpgradePostOptInFreshInstallStaysDefaultOff(t *testing.T) {
	ctx := t.Context()

	t.Run("parent commit full fresh install upgraded to this release stays off", func(t *testing.T) {
		// Exact state persisted by a fresh Full install on parent commit 327b6cc5b5 (post-#38778):
		// StartupSwitch wrote tasks_kernel_seeded=true, then extmgr froze builtin_prior_manager=false
		// before seeding extension_sandbox={"seeded":true}, with no modules.opt_in_migrations key.
		memory := &platformtest.MemStore{}
		if err := memory.PutSetting(ctx, tasksKernelSeededKey, true); err != nil {
			t.Fatal(err)
		}
		if err := memory.PutSetting(ctx, db.BuiltinPriorManagerKey, false); err != nil {
			t.Fatal(err)
		}
		if err := memory.PutSetting(ctx, extensionSandboxKey, json.RawMessage(`{"seeded":true}`)); err != nil {
			t.Fatal(err)
		}

		got := SeedModuleSwitch(ctx, memory, db.ModuleSwitch{}, true, false, nothingSaved, t.Logf)
		assertSeedModules(t, got)
		if found, err := memory.Setting(ctx, db.ModulesSettingKey, &db.ModuleSwitch{}); err != nil || found {
			t.Fatalf("post-opt-in fresh install wrote modules row: found=%v err=%v", found, err)
		}
		assertOptInMigrationsSettled(t, memory, modapi.OptInUpgradePreserveModules())
	})

	t.Run("parent commit core-only fresh install switched to full stays off", func(t *testing.T) {
		// A Core-only first start on parent commit 327b6cc5b5 writes the same frozen false
		// prior-manager marker before seeding its sandbox; switching to a Full binary must keep
		// opt-in modules off.
		memory := &platformtest.MemStore{}
		if err := memory.PutSetting(ctx, tasksKernelSeededKey, true); err != nil {
			t.Fatal(err)
		}
		if err := memory.PutSetting(ctx, db.BuiltinPriorManagerKey, false); err != nil {
			t.Fatal(err)
		}
		if err := memory.PutSetting(ctx, extensionSandboxKey, json.RawMessage(`{"seeded":true,"on":{}}`)); err != nil {
			t.Fatal(err)
		}

		got := SeedModuleSwitch(ctx, memory, db.ModuleSwitch{}, true, false, nothingSaved, t.Logf)
		assertSeedModules(t, got)
		if found, err := memory.Setting(ctx, db.ModulesSettingKey, &db.ModuleSwitch{}); err != nil || found {
			t.Fatalf("core-only to full switch wrote modules row: found=%v err=%v", found, err)
		}
		assertOptInMigrationsSettled(t, memory, modapi.OptInUpgradePreserveModules())
	})

	t.Run("interrupted first start with only tasks_kernel_seeded stays off", func(t *testing.T) {
		// Mirrors TestWeeklyUpgradeInterruptedFirstStart: a fresh install crashed after StartupSwitch
		// committed tasks_kernel_seeded=true but before extmgr froze builtin_prior_manager or seeded
		// extension_sandbox.
		memory := &platformtest.MemStore{}
		if err := memory.PutSetting(ctx, tasksKernelSeededKey, true); err != nil {
			t.Fatal(err)
		}

		got := SeedModuleSwitch(ctx, memory, db.ModuleSwitch{}, true, false, nothingSaved, t.Logf)
		assertSeedModules(t, got)
		if found, err := memory.Setting(ctx, db.ModulesSettingKey, &db.ModuleSwitch{}); err != nil || found {
			t.Fatalf("interrupted fresh install wrote modules row: found=%v err=%v", found, err)
		}
		assertOptInMigrationsSettled(t, memory, modapi.OptInUpgradePreserveModules())
	})

	t.Run("frozen false without saved data stays off while future settled transitions remain unambiguous", func(t *testing.T) {
		// A v0.19.0-v0.26.0 fresh install and a v0.27.0 one have identical settings rows
		// (builtin_prior_manager=false, tasks_kernel_seeded=true, extension_sandbox.seeded=true, no
		// opt_in_migrations). Without saved data both stay off, and once opt_in_migrations is settled
		// here, any future default-on -> opt-in transition is unambiguously preserved on upgrade.
		memory := &platformtest.MemStore{}
		if err := memory.PutSetting(ctx, tasksKernelSeededKey, true); err != nil {
			t.Fatal(err)
		}
		if err := memory.PutSetting(ctx, db.BuiltinPriorManagerKey, false); err != nil {
			t.Fatal(err)
		}
		if err := memory.PutSetting(ctx, extensionSandboxKey, json.RawMessage(`{"seeded":true}`)); err != nil {
			t.Fatal(err)
		}

		got := SeedModuleSwitch(ctx, memory, db.ModuleSwitch{}, true, false, nothingSaved, t.Logf)
		assertSeedModules(t, got)
		assertOptInMigrationsSettled(t, memory, modapi.OptInUpgradePreserveModules())

		// Future release adds another opt-in transition: because opt_in_migrations is now settled,
		// this deployment is unambiguously recognized as existing for the new transition only.
		futureList := []string{"future-builtin", "health", "recording"}
		got = seedModuleSwitch(ctx, memory, got, true, false, futureList, nothingSaved, t.Logf)
		assertSeedModules(t, got, "future-builtin")
		assertOptInMigrationsSettled(t, memory, futureList)
	})
}

func TestOptInUpgradeExistingDeploymentPreservesEnabled(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, *platformtest.MemStore)
	}{
		{
			name: "prior builtin_prior_manager true with complete markers",
			setup: func(t *testing.T, st *platformtest.MemStore) {
				if err := st.PutSetting(t.Context(), tasksKernelSeededKey, true); err != nil {
					t.Fatal(err)
				}
				if err := st.PutSetting(t.Context(), extensionSandboxKey, json.RawMessage(`{"seeded":true}`)); err != nil {
					t.Fatal(err)
				}
				if err := st.PutSetting(t.Context(), db.BuiltinPriorManagerKey, true); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "prior builtin_prior_manager true alone",
			setup: func(t *testing.T, st *platformtest.MemStore) {
				if err := st.PutSetting(t.Context(), db.BuiltinPriorManagerKey, true); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "pre-freeze extension_sandbox seeded without builtin_prior_manager",
			setup: func(t *testing.T, st *platformtest.MemStore) {
				if err := st.PutSetting(t.Context(), extensionSandboxKey, json.RawMessage(`{"seeded":true}`)); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			memory := &platformtest.MemStore{}
			tc.setup(t, memory)
			initial := db.ModuleSwitch{Disabled: []string{"lark"}}
			if err := memory.PutSetting(ctx, db.ModulesSettingKey, initial); err != nil {
				t.Fatal(err)
			}

			got := SeedModuleSwitch(ctx, memory, initial, true, false, nothingSaved, t.Logf)
			assertSeedModules(t, got, "health", "recording")
			if !slices.Equal(got.Disabled, []string{"lark"}) {
				t.Fatalf("disabled modules = %v, want [lark]", got.Disabled)
			}

			var persisted db.ModuleSwitch
			if found, err := memory.Setting(ctx, db.ModulesSettingKey, &persisted); err != nil || !found {
				t.Fatalf("persisted modules switch: found=%v err=%v", found, err)
			}
			assertSeedModules(t, persisted, "health", "recording")
			assertOptInMigrationsSettled(t, memory, []string{"health", "recording"})

			// Subsequent restart is strictly idempotent with zero writes.
			putsBefore := memory.Puts()
			got = SeedModuleSwitch(ctx, memory, persisted, true, false, nothingSaved, t.Logf)
			assertSeedModules(t, got, "health", "recording")
			if memory.Puts() != putsBefore {
				t.Fatalf("idempotent restart wrote %d settings, want 0", memory.Puts()-putsBefore)
			}

			// Owner later disables recording (both by adding to disabled and by clearing enabled); never re-enabled.
			disabledRec := db.ModuleSwitch{Disabled: []string{"lark", "recording"}, Enabled: []string{"health"}}
			got = SeedModuleSwitch(ctx, memory, disabledRec, true, false, nothingSaved, t.Logf)
			assertSeedModules(t, got, "health")
			clearedBoth := db.ModuleSwitch{Disabled: []string{"lark"}}
			got = SeedModuleSwitch(ctx, memory, clearedBoth, true, false, nothingSaved, t.Logf)
			assertSeedModules(t, got)
		})
	}
}

func TestOptInUpgradeRespectsExplicitChoices(t *testing.T) {
	ctx := t.Context()

	t.Run("explicitly disabled recording stays disabled while health is preserved", func(t *testing.T) {
		memory := &platformtest.MemStore{}
		if err := memory.PutSetting(ctx, extensionSandboxKey, json.RawMessage(`{"seeded":true}`)); err != nil {
			t.Fatal(err)
		}
		initial := db.ModuleSwitch{Disabled: []string{"recording"}}
		if err := memory.PutSetting(ctx, db.ModulesSettingKey, initial); err != nil {
			t.Fatal(err)
		}
		got := SeedModuleSwitch(ctx, memory, initial, true, false, nothingSaved, t.Logf)
		assertSeedModules(t, got, "health")
		if !slices.Equal(got.Disabled, []string{"recording"}) {
			t.Fatalf("disabled = %v, want [recording]", got.Disabled)
		}
		assertOptInMigrationsSettled(t, memory, []string{"health", "recording"})
	})

	t.Run("all explicitly disabled writes only settlement marker", func(t *testing.T) {
		memory := &platformtest.MemStore{}
		if err := memory.PutSetting(ctx, tasksKernelSeededKey, true); err != nil {
			t.Fatal(err)
		}
		if err := memory.PutSetting(ctx, db.BuiltinPriorManagerKey, true); err != nil {
			t.Fatal(err)
		}
		initial := db.ModuleSwitch{Disabled: []string{"health", "recording"}}
		if err := memory.PutSetting(ctx, db.ModulesSettingKey, initial); err != nil {
			t.Fatal(err)
		}
		putsBefore := memory.Puts()
		got := SeedModuleSwitch(ctx, memory, initial, true, false, nothingSaved, t.Logf)
		assertSeedModules(t, got)
		if !slices.Equal(got.Disabled, []string{"health", "recording"}) {
			t.Fatalf("disabled = %v, want [health recording]", got.Disabled)
		}
		if memory.Puts() != putsBefore+1 {
			t.Fatalf("writes = %d, want 1 (only %s)", memory.Puts()-putsBefore, optInMigrationsKey)
		}
		assertOptInMigrationsSettled(t, memory, []string{"health", "recording"})
	})

	t.Run("already enabled module is not duplicated", func(t *testing.T) {
		memory := &platformtest.MemStore{}
		if err := memory.PutSetting(ctx, db.BuiltinPriorManagerKey, true); err != nil {
			t.Fatal(err)
		}
		initial := db.ModuleSwitch{Enabled: []string{"health"}}
		got := SeedModuleSwitch(ctx, memory, initial, true, false, nothingSaved, t.Logf)
		assertSeedModules(t, got, "health", "recording")
	})
}

func TestOptInUpgradeGeneralizesToFutureTransitions(t *testing.T) {
	ctx := t.Context()
	futureList := []string{"future-builtin", "health", "recording"}

	t.Run("existing deployment preserves only newly added opt-in transition", func(t *testing.T) {
		memory := &platformtest.MemStore{}
		// Previously fresh-installed on this release (builtin_prior_manager=false, settled=[health, recording]);
		// when a later release moves future-builtin to opt-in, this deployment is existing for future-builtin.
		if err := memory.PutSetting(ctx, db.BuiltinPriorManagerKey, false); err != nil {
			t.Fatal(err)
		}
		if err := memory.PutSetting(ctx, optInMigrationsKey, []string{"health", "recording"}); err != nil {
			t.Fatal(err)
		}
		initial := db.ModuleSwitch{Disabled: []string{"recording"}}
		got := seedModuleSwitch(ctx, memory, initial, true, false, futureList, nothingSaved, t.Logf)
		assertSeedModules(t, got, "future-builtin")
		if !slices.Equal(got.Disabled, []string{"recording"}) {
			t.Fatalf("disabled = %v, want [recording]", got.Disabled)
		}
		assertOptInMigrationsSettled(t, memory, futureList)

		// Restart is idempotent.
		putsBefore := memory.Puts()
		got = seedModuleSwitch(ctx, memory, got, true, false, futureList, nothingSaved, t.Logf)
		assertSeedModules(t, got, "future-builtin")
		if memory.Puts() != putsBefore {
			t.Fatalf("restart wrote %d settings, want 0", memory.Puts()-putsBefore)
		}
	})

	t.Run("existing deployment respects explicit disable of future transition", func(t *testing.T) {
		memory := &platformtest.MemStore{}
		if err := memory.PutSetting(ctx, optInMigrationsKey, []string{"health", "recording"}); err != nil {
			t.Fatal(err)
		}
		initial := db.ModuleSwitch{Disabled: []string{"future-builtin"}}
		got := seedModuleSwitch(ctx, memory, initial, true, false, futureList, nothingSaved, t.Logf)
		assertSeedModules(t, got)
		assertOptInMigrationsSettled(t, memory, futureList)
	})

	t.Run("fresh install on future release keeps all opt-in transitions off", func(t *testing.T) {
		memory := &platformtest.MemStore{}
		got := seedModuleSwitch(ctx, memory, db.ModuleSwitch{}, true, false, futureList, nothingSaved, t.Logf)
		assertSeedModules(t, got)
		if found, err := memory.Setting(ctx, db.ModulesSettingKey, &db.ModuleSwitch{}); err != nil || found {
			t.Fatalf("fresh install persisted modules switch: found=%v err=%v", found, err)
		}
		assertOptInMigrationsSettled(t, memory, futureList)
	})
}

func TestOptInUpgradeHandlesReadAndWriteFailures(t *testing.T) {
	ctx := t.Context()

	t.Run("read failure on migration key keeps unsettled non-disabled modules on and retries", func(t *testing.T) {
		memory := &platformtest.MemStore{}
		memory.FailKey(optInMigrationsKey, errors.New("read failed"))
		initial := db.ModuleSwitch{Disabled: []string{"recording"}}
		got := SeedModuleSwitch(ctx, memory, initial, true, false, nothingSaved, t.Logf)
		assertSeedModules(t, got, "health")
		if memory.Puts() != 0 {
			t.Fatalf("read failure wrote %d settings, want 0", memory.Puts())
		}
		assertTaskModuleSeeded(t, memory, false)

		memory.FailKey(optInMigrationsKey, nil)
		got = SeedModuleSwitch(ctx, memory, initial, true, false, nothingSaved, t.Logf)
		assertSeedModules(t, got)
		assertOptInMigrationsSettled(t, memory, []string{"health", "recording"})
	})

	t.Run("read failure on prior-manager marker skips persistence so next boot retries cleanly", func(t *testing.T) {
		memory := &platformtest.MemStore{}
		memory.FailKey(db.BuiltinPriorManagerKey, errors.New("prior manager read failed"))
		got := SeedModuleSwitch(ctx, memory, db.ModuleSwitch{}, true, false, nothingSaved, t.Logf)
		assertSeedModules(t, got, "health", "recording")
		if memory.Puts() != 0 {
			t.Fatalf("prior-manager read failure wrote %d settings, want 0", memory.Puts())
		}
		assertTaskModuleSeeded(t, memory, false)

		memory.FailKey(db.BuiltinPriorManagerKey, nil)
		got = SeedModuleSwitch(ctx, memory, db.ModuleSwitch{}, true, false, nothingSaved, t.Logf)
		assertSeedModules(t, got)
		assertOptInMigrationsSettled(t, memory, []string{"health", "recording"})
		assertTaskModuleSeeded(t, memory, true)
	})

	t.Run("read failure on sandbox evidence skips persistence so next boot retries cleanly", func(t *testing.T) {
		memory := &platformtest.MemStore{}
		memory.FailKey(extensionSandboxKey, errors.New("sandbox read failed"))
		got := SeedModuleSwitch(ctx, memory, db.ModuleSwitch{}, true, false, nothingSaved, t.Logf)
		assertSeedModules(t, got, "health", "recording")
		if memory.Puts() != 0 {
			t.Fatalf("evidence read failure wrote %d settings, want 0", memory.Puts())
		}
		assertTaskModuleSeeded(t, memory, false)

		memory.FailKey(extensionSandboxKey, nil)
		got = SeedModuleSwitch(ctx, memory, db.ModuleSwitch{}, true, false, nothingSaved, t.Logf)
		assertSeedModules(t, got)
		assertOptInMigrationsSettled(t, memory, []string{"health", "recording"})
		assertTaskModuleSeeded(t, memory, true)
	})

	t.Run("write failure leaves upgrade unsettled for retry", func(t *testing.T) {
		memory := &platformtest.MemStore{}
		if err := memory.PutSetting(ctx, db.BuiltinPriorManagerKey, true); err != nil {
			t.Fatal(err)
		}
		memory.FailPuts(errors.New("write failed"))
		got := SeedModuleSwitch(ctx, memory, db.ModuleSwitch{}, true, false, nothingSaved, t.Logf)
		assertSeedModules(t, got, "health", "recording")
		if found, err := memory.Setting(ctx, optInMigrationsKey, &[]string{}); err != nil || found {
			t.Fatalf("failed write persisted marker: found=%v err=%v", found, err)
		}

		memory.FailPuts(nil)
		got = SeedModuleSwitch(ctx, memory, db.ModuleSwitch{}, true, false, nothingSaved, t.Logf)
		assertSeedModules(t, got, "health", "recording")
		assertOptInMigrationsSettled(t, memory, []string{"health", "recording"})
	})
}

// narrowSeedStore exposes only moduleSeedStore (Setting + PutSetting) and hides MemStore.PutSettings
// so tests exercise persistModuleSeed's sequential fallback and partial-write crash recovery.
type narrowSeedStore struct {
	backing   *platformtest.MemStore
	failAtPut int
	putCount  int
	putKeys   []string
	putErr    error
}

var _ moduleSeedStore = (*narrowSeedStore)(nil)

func (s *narrowSeedStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	return s.backing.Setting(ctx, key, out)
}

func (s *narrowSeedStore) PutSetting(ctx context.Context, key string, value any) error {
	s.putCount++
	s.putKeys = append(s.putKeys, key)
	if s.failAtPut > 0 && s.putCount == s.failAtPut {
		if s.putErr != nil {
			return s.putErr
		}
		return errors.New("injected partial write failure")
	}
	return s.backing.PutSetting(ctx, key, value)
}

func TestOptInUpgradeSequentialFallbackPartialWriteCrashRecovery(t *testing.T) {
	ctx := t.Context()

	// Verify narrowSeedStore does not implement the atomic batch PutSettings seam.
	var check moduleSeedStore = &narrowSeedStore{backing: &platformtest.MemStore{}}
	if _, ok := check.(interface {
		PutSettings(context.Context, map[string]any) error
	}); ok {
		t.Fatal("narrowSeedStore unexpectedly implements PutSettings")
	}

	readSwitch := func(t *testing.T, st moduleSeedStore) db.ModuleSwitch {
		t.Helper()
		var sw db.ModuleSwitch
		if _, err := st.Setting(ctx, db.ModulesSettingKey, &sw); err != nil {
			t.Fatal(err)
		}
		return sw
	}

	t.Run("upgrade crash before 2nd write keeps preserved enable and explicit disable on restart", func(t *testing.T) {
		backing := &platformtest.MemStore{}
		if err := backing.PutSetting(ctx, db.BuiltinPriorManagerKey, true); err != nil {
			t.Fatal(err)
		}
		initial := db.ModuleSwitch{Disabled: []string{"recording"}}
		if err := backing.PutSetting(ctx, db.ModulesSettingKey, initial); err != nil {
			t.Fatal(err)
		}

		// Crash right before the 2nd sequential write (opt_in_migrations), after modules is written.
		narrow := &narrowSeedStore{backing: backing, failAtPut: 2}
		got := SeedModuleSwitch(ctx, narrow, initial, true, false, nothingSaved, t.Logf)
		assertSeedModules(t, got, "health")
		if !slices.Equal(narrow.putKeys, []string{db.ModulesSettingKey, optInMigrationsKey}) {
			t.Fatalf("boot 1 writes = %v, want [%s %s]", narrow.putKeys, db.ModulesSettingKey, optInMigrationsKey)
		}
		if found, err := backing.Setting(ctx, optInMigrationsKey, &[]string{}); err != nil || found {
			t.Fatalf("opt_in_migrations committed despite write 2 failure: found=%v err=%v", found, err)
		}
		assertTaskModuleSeeded(t, backing, false)
		persistedAfterCrash := readSwitch(t, backing)
		assertSeedModules(t, persistedAfterCrash, "health")
		if !slices.Equal(persistedAfterCrash.Disabled, []string{"recording"}) {
			t.Fatalf("disabled after crash = %v, want [recording]", persistedAfterCrash.Disabled)
		}

		// Restart with writes restored: health stays enabled, recording stays disabled, both markers commit.
		narrow.failAtPut = 0
		narrow.putKeys = nil
		got = SeedModuleSwitch(ctx, narrow, readSwitch(t, backing), true, false, nothingSaved, t.Logf)
		assertSeedModules(t, got, "health")
		if !slices.Equal(got.Disabled, []string{"recording"}) {
			t.Fatalf("disabled after restart = %v, want [recording]", got.Disabled)
		}
		assertOptInMigrationsSettled(t, backing, []string{"health", "recording"})
		assertTaskModuleSeeded(t, backing, true)

		// Subsequent restart is strictly idempotent (zero writes).
		narrow.putKeys = nil
		got = SeedModuleSwitch(ctx, narrow, readSwitch(t, backing), true, false, nothingSaved, t.Logf)
		assertSeedModules(t, got, "health")
		if len(narrow.putKeys) != 0 {
			t.Fatalf("idempotent restart wrote %v, want none", narrow.putKeys)
		}
	})

	t.Run("upgrade crash before 3rd write settles opt_in_migrations and preserves choices on restart", func(t *testing.T) {
		backing := &platformtest.MemStore{}
		if err := backing.PutSetting(ctx, db.BuiltinPriorManagerKey, true); err != nil {
			t.Fatal(err)
		}
		initial := db.ModuleSwitch{Disabled: []string{"recording"}}
		if err := backing.PutSetting(ctx, db.ModulesSettingKey, initial); err != nil {
			t.Fatal(err)
		}

		// Crash right before the 3rd sequential write (tasks_kernel_seeded), after modules and opt_in_migrations commit.
		narrow := &narrowSeedStore{backing: backing, failAtPut: 3}
		got := SeedModuleSwitch(ctx, narrow, initial, true, false, nothingSaved, t.Logf)
		assertSeedModules(t, got, "health")
		if !slices.Equal(narrow.putKeys, []string{db.ModulesSettingKey, optInMigrationsKey, tasksKernelSeededKey}) {
			t.Fatalf("boot 1 writes = %v, want [%s %s %s]", narrow.putKeys, db.ModulesSettingKey, optInMigrationsKey, tasksKernelSeededKey)
		}
		assertOptInMigrationsSettled(t, backing, []string{"health", "recording"})
		assertTaskModuleSeeded(t, backing, false)

		// Restart with writes restored: health stays enabled, recording stays disabled, tasks_kernel_seeded commits.
		narrow.failAtPut = 0
		narrow.putKeys = nil
		got = SeedModuleSwitch(ctx, narrow, readSwitch(t, backing), true, false, nothingSaved, t.Logf)
		assertSeedModules(t, got, "health")
		if !slices.Equal(got.Disabled, []string{"recording"}) {
			t.Fatalf("disabled after restart = %v, want [recording]", got.Disabled)
		}
		if !slices.Equal(narrow.putKeys, []string{tasksKernelSeededKey}) {
			t.Fatalf("boot 2 writes = %v, want [%s]", narrow.putKeys, tasksKernelSeededKey)
		}
		assertTaskModuleSeeded(t, backing, true)

		// If the owner explicitly disables health later, neither recording nor health is re-enabled.
		disabledAll := db.ModuleSwitch{Disabled: []string{"health", "recording"}}
		got = SeedModuleSwitch(ctx, narrow, disabledAll, true, false, nothingSaved, t.Logf)
		assertSeedModules(t, got)
	})

	t.Run("fresh install crash before 2nd write is never misclassified as existing deployment", func(t *testing.T) {
		backing := &platformtest.MemStore{}
		// Default fresh install performs 2 sequential writes: opt_in_migrations, then tasks_kernel_seeded.
		narrow := &narrowSeedStore{backing: backing, failAtPut: 2}
		got := SeedModuleSwitch(ctx, narrow, db.ModuleSwitch{}, true, false, nothingSaved, t.Logf)
		assertSeedModules(t, got)
		if !slices.Equal(narrow.putKeys, []string{optInMigrationsKey, tasksKernelSeededKey}) {
			t.Fatalf("boot 1 writes = %v, want [%s %s]", narrow.putKeys, optInMigrationsKey, tasksKernelSeededKey)
		}
		if found, err := backing.Setting(ctx, db.ModulesSettingKey, &db.ModuleSwitch{}); err != nil || found {
			t.Fatalf("fresh install wrote modules row: found=%v err=%v", found, err)
		}
		assertOptInMigrationsSettled(t, backing, []string{"health", "recording"})
		assertTaskModuleSeeded(t, backing, false)

		// Even if sandbox seeding ran before restart, opt_in_migrations is already settled so restart stays off.
		if err := backing.PutSetting(ctx, db.BuiltinPriorManagerKey, false); err != nil {
			t.Fatal(err)
		}
		if err := backing.PutSetting(ctx, extensionSandboxKey, json.RawMessage(`{"seeded":true}`)); err != nil {
			t.Fatal(err)
		}
		narrow.failAtPut = 0
		narrow.putKeys = nil
		got = SeedModuleSwitch(ctx, narrow, readSwitch(t, backing), true, false, nothingSaved, t.Logf)
		assertSeedModules(t, got)
		if found, err := backing.Setting(ctx, db.ModulesSettingKey, &db.ModuleSwitch{}); err != nil || found {
			t.Fatalf("fresh install restart wrote modules row: found=%v err=%v", found, err)
		}
		assertTaskModuleSeeded(t, backing, true)
	})

	t.Run("fresh install with workspace config crash before 1st 2nd or 3rd write stays opt-in off even if sandbox initializes before restart", func(t *testing.T) {
		for _, tc := range []struct {
			failAt    int
			wantWrite []string
		}{
			{failAt: 1, wantWrite: []string{optInMigrationsKey}},
			{failAt: 2, wantWrite: []string{optInMigrationsKey, db.ModulesSettingKey}},
			{failAt: 3, wantWrite: []string{optInMigrationsKey, db.ModulesSettingKey, tasksKernelSeededKey}},
		} {
			backing := &platformtest.MemStore{}
			// workspaceConfigured=true triggers 3 sequential writes. On a fresh install (!optInAdded),
			// opt_in_migrations is written first before modules so a crash at any write cannot leave
			// modules.enabled populated without opt_in_migrations when extmgr subsequently freezes
			// BuiltinPriorManagerKey and seeds extension_sandbox.
			narrow := &narrowSeedStore{backing: backing, failAtPut: tc.failAt}
			got := SeedModuleSwitch(ctx, narrow, db.ModuleSwitch{}, true, true, nothingSaved, t.Logf)
			assertSeedModules(t, got, taskWorkspaceModule)
			if !slices.Equal(narrow.putKeys, tc.wantWrite) {
				t.Fatalf("failAt=%d boot 1 writes = %v, want %v", tc.failAt, narrow.putKeys, tc.wantWrite)
			}

			// Simulate extmgr.loadSandboxes running before restart using db/module_switch.go's exact
			// builtinPriorEvidenceSQL rule: non-empty modules.enabled freezes builtin_prior_manager=true.
			var persisted db.ModuleSwitch
			foundModules, err := backing.Setting(ctx, db.ModulesSettingKey, &persisted)
			if err != nil {
				t.Fatal(err)
			}
			priorEvidence := foundModules && len(persisted.Enabled) > 0
			if err := backing.PutSetting(ctx, db.BuiltinPriorManagerKey, priorEvidence); err != nil {
				t.Fatal(err)
			}
			if err := backing.PutSetting(ctx, extensionSandboxKey, json.RawMessage(`{"seeded":true}`)); err != nil {
				t.Fatal(err)
			}

			narrow.failAtPut = 0
			narrow.putKeys = nil
			got = SeedModuleSwitch(ctx, narrow, readSwitch(t, backing), true, true, nothingSaved, t.Logf)
			assertSeedModules(t, got, taskWorkspaceModule)
			assertOptInMigrationsSettled(t, backing, []string{"health", "recording"})
			assertTaskModuleSeeded(t, backing, true)
		}
	})
}

func assertOptInMigrationsSettled(t *testing.T, st moduleSeedStore, want []string) {
	t.Helper()
	var got []string
	found, err := st.Setting(t.Context(), optInMigrationsKey, &got)
	if err != nil || !found || !slices.Equal(got, want) {
		t.Fatalf("%s = %v (found %v, error %v), want %v", optInMigrationsKey, got, found, err, want)
	}
}

// TestOptInUpgradeSeedGateInvariantsRapid checks the single-step optInUpgradeSeed gate against an
// independent oracle across generated combinations of transition lists, persisted settlement state,
// prior-manager markers, explicit enabled/disabled choices, saved module data, and read errors.
func TestOptInUpgradeSeedGateInvariantsRapid(t *testing.T) {
	universe := []string{"alpha", "beta", "gamma", "health", "recording"}
	withEmpty := append(slices.Clone(universe), "")
	readErrKeys := []string{"", optInMigrationsKey, db.BuiltinPriorManagerKey, extensionSandboxKey}

	rapid.Check(t, func(rt *rapid.T) {
		ctx := t.Context()
		st := &platformtest.MemStore{}

		transitions := rapid.SliceOfN(rapid.SampledFrom(withEmpty), 0, 8).Draw(rt, "transitions")
		settledMode := rapid.IntRange(0, 2).Draw(rt, "settledMode")
		var rawSettled []string
		switch settledMode {
		case 1:
			rawSettled = []string{}
			if err := st.PutSetting(ctx, optInMigrationsKey, rawSettled); err != nil {
				rt.Fatal(err)
			}
		case 2:
			rawSettled = rapid.SliceOfN(rapid.SampledFrom(withEmpty), 1, 6).Draw(rt, "settled")
			if err := st.PutSetting(ctx, optInMigrationsKey, rawSettled); err != nil {
				rt.Fatal(err)
			}
		}

		priorMode := rapid.IntRange(0, 2).Draw(rt, "priorMode")
		switch priorMode {
		case 1:
			if err := st.PutSetting(ctx, db.BuiltinPriorManagerKey, false); err != nil {
				rt.Fatal(err)
			}
		case 2:
			if err := st.PutSetting(ctx, db.BuiltinPriorManagerKey, true); err != nil {
				rt.Fatal(err)
			}
		}

		sandboxMode := rapid.IntRange(0, 2).Draw(rt, "sandboxMode")
		switch sandboxMode {
		case 1:
			if err := st.PutSetting(ctx, extensionSandboxKey, json.RawMessage(`{"seeded":false}`)); err != nil {
				rt.Fatal(err)
			}
		case 2:
			if err := st.PutSetting(ctx, extensionSandboxKey, json.RawMessage(`{"seeded":true}`)); err != nil {
				rt.Fatal(err)
			}
		}

		tasksSeeded := rapid.Bool().Draw(rt, "tasksSeeded")
		if tasksSeeded {
			if err := st.PutSetting(ctx, tasksKernelSeededKey, true); err != nil {
				rt.Fatal(err)
			}
		}

		sw := db.ModuleSwitch{
			Enabled:  rapid.SliceOfN(rapid.SampledFrom(universe), 0, 5).Draw(rt, "enabled"),
			Disabled: rapid.SliceOfN(rapid.SampledFrom(universe), 0, 5).Draw(rt, "disabled"),
		}

		failKey := rapid.SampledFrom(readErrKeys).Draw(rt, "failKey")
		if failKey != "" {
			st.FailKey(failKey, errors.New("injected read failure"))
		}

		data := &savedData{
			used:       rapid.SliceOfDistinct(rapid.SampledFrom(universe), rapid.ID).Draw(rt, "used"),
			unreadable: rapid.SliceOfNDistinct(rapid.SampledFrom(universe), 0, 2, rapid.ID).Draw(rt, "unreadable"),
		}
		got := optInUpgradeSeed(ctx, st, sw, transitions, data.has)

		// Independent oracle for canonicalized transition IDs.
		normTrans := canonicalSortedIDs(transitions)
		if len(normTrans) == 0 {
			if got.err != nil || len(got.add) != 0 || got.settled != nil {
				rt.Fatalf("empty transitions returned %+v, want zero result", got)
			}
			return
		}

		expectedUnselected := func(ids []string) []string {
			var out []string
			for _, id := range ids {
				if !slices.Contains(sw.Enabled, id) && !slices.Contains(sw.Disabled, id) {
					out = append(out, id)
				}
			}
			return out
		}

		if failKey == optInMigrationsKey {
			if got.err == nil || got.settled != nil {
				rt.Fatalf("opt_in_migrations read error returned err=%v settled=%v, want error and nil settled", got.err, got.settled)
			}
			if wantAdd := expectedUnselected(normTrans); !slices.Equal(got.add, wantAdd) {
				rt.Fatalf("opt_in_migrations read error add=%v, want %v", got.add, wantAdd)
			}
			return
		}

		normSettled := canonicalSortedIDs(rawSettled)
		var pending []string
		for _, id := range normTrans {
			if !slices.Contains(normSettled, id) {
				pending = append(pending, id)
			}
		}
		if len(pending) == 0 {
			if got.err != nil || len(got.add) != 0 || got.settled != nil {
				rt.Fatalf("already settled transitions returned %+v, want zero result", got)
			}
			return
		}

		hasSettledPrior := settledMode == 2 && len(normSettled) > 0
		// Saved data decides only for a frozen false, and only for modules without an explicit choice.
		askData := !hasSettledPrior && failKey != db.BuiltinPriorManagerKey && priorMode == 1
		var wantAsked []string
		if askData {
			wantAsked = expectedUnselected(pending)
		}
		if !slices.Equal(data.asked, wantAsked) {
			rt.Fatalf("asked for saved data of %v, want %v", data.asked, wantAsked)
		}
		var wantErr bool
		var wantPrior bool
		switch {
		case hasSettledPrior:
			wantPrior = true
		case failKey == db.BuiltinPriorManagerKey:
			wantErr = true
		case priorMode == 1:
			// Explicit false takes strict precedence over extension_sandbox and tasks_kernel_seeded.
			wantPrior = false
		case priorMode == 2:
			wantPrior = true
		case failKey == extensionSandboxKey:
			wantErr = true
		default:
			wantPrior = sandboxMode == 2
		}

		if wantErr {
			if got.err == nil || got.settled != nil {
				rt.Fatalf("prior evidence read error returned err=%v settled=%v, want error and nil settled", got.err, got.settled)
			}
			if wantAdd := expectedUnselected(pending); !slices.Equal(got.add, wantAdd) {
				rt.Fatalf("prior evidence read error add=%v, want %v", got.add, wantAdd)
			}
			return
		}

		var wantAdd []string
		if wantPrior {
			wantAdd = expectedUnselected(pending)
		}
		wantUnreadable := false
		for _, id := range wantAsked {
			unreadable := slices.Contains(data.unreadable, id)
			wantUnreadable = wantUnreadable || unreadable
			if unreadable || slices.Contains(data.used, id) {
				wantAdd = append(wantAdd, id)
			}
		}
		if wantUnreadable {
			if got.err == nil || got.settled != nil || !slices.Equal(got.add, wantAdd) {
				rt.Fatalf("unreadable saved data returned %+v, want an error, nil settled and add=%v", got, wantAdd)
			}
			return
		}
		if got.err != nil {
			rt.Fatalf("unexpected error: %v", got.err)
		}
		if !slices.Equal(got.add, wantAdd) {
			rt.Fatalf("add=%v, want %v (prior=%v settled=%v pending=%v sw=%+v)", got.add, wantAdd, wantPrior, normSettled, pending, sw)
		}
		wantSettled := canonicalSortedIDs(slices.Concat(normSettled, pending))
		if !slices.Equal(got.settled, wantSettled) {
			rt.Fatalf("settled=%v, want %v", got.settled, wantSettled)
		}

		// Explicit choices are never overwritten or duplicated, and outputs are strictly canonical.
		for _, id := range got.add {
			if slices.Contains(sw.Enabled, id) || slices.Contains(sw.Disabled, id) {
				rt.Fatalf("added module %q already has explicit choice in %+v", id, sw)
			}
		}
		if !slices.Equal(got.add, canonicalSortedIDs(got.add)) {
			rt.Fatalf("add=%v is not strictly sorted and unique", got.add)
		}
		if !slices.Equal(got.settled, canonicalSortedIDs(got.settled)) {
			rt.Fatalf("settled=%v is not strictly sorted and unique", got.settled)
		}
		if priorMode == 1 && !hasSettledPrior && len(data.used) == 0 && len(got.add) != 0 {
			rt.Fatalf("frozen builtin_prior_manager=false without saved data added %v (sandbox=%d tasksSeeded=%v)", got.add, sandboxMode, tasksSeeded)
		}
		if priorMode == 0 && sandboxMode != 2 && !hasSettledPrior && len(got.add) != 0 {
			rt.Fatalf("fresh store without sandbox evidence added %v (tasksSeeded=%v)", got.add, tasksSeeded)
		}
	})
}

// TestOptInUpgradeLifecycleSequenceRapid generates multi-step startup, partial-write crash,
// sandbox freeze, owner toggle, release upgrade, and idempotent restart sequences to verify
// end-to-end state-machine invariants across both atomic and sequential narrow stores.
func TestOptInUpgradeLifecycleSequenceRapid(t *testing.T) {
	universe := []string{"alpha", "beta", "gamma", "health", "recording"}

	rapid.Check(t, func(rt *rapid.T) {
		ctx := t.Context()
		backing := &platformtest.MemStore{}
		useNarrow := rapid.Bool().Draw(rt, "useNarrowStore")
		workspaceConfigured := rapid.Bool().Draw(rt, "workspaceConfigured")
		data := &savedData{used: rapid.SliceOfDistinct(rapid.SampledFrom(universe), rapid.ID).Draw(rt, "used")}

		// 0: fresh empty, 1: post-opt-in fresh (frozen false + seeded sandbox), 2: interrupted fresh
		// (tasks_kernel_seeded only), 3: existing builtin_prior_manager=true, 4: pre-freeze sandbox.
		originKind := rapid.IntRange(0, 4).Draw(rt, "originKind")
		isFreshOrigin := originKind <= 2

		switch originKind {
		case 1:
			if err := backing.PutSetting(ctx, tasksKernelSeededKey, true); err != nil {
				rt.Fatal(err)
			}
			if err := backing.PutSetting(ctx, db.BuiltinPriorManagerKey, false); err != nil {
				rt.Fatal(err)
			}
			if err := backing.PutSetting(ctx, extensionSandboxKey, json.RawMessage(`{"seeded":true}`)); err != nil {
				rt.Fatal(err)
			}
		case 2:
			if err := backing.PutSetting(ctx, tasksKernelSeededKey, true); err != nil {
				rt.Fatal(err)
			}
		case 3:
			if err := backing.PutSetting(ctx, db.BuiltinPriorManagerKey, true); err != nil {
				rt.Fatal(err)
			}
			if rapid.Bool().Draw(rt, "existingTasksSeeded") {
				if err := backing.PutSetting(ctx, tasksKernelSeededKey, true); err != nil {
					rt.Fatal(err)
				}
			}
			if rapid.Bool().Draw(rt, "existingSandboxSeeded") {
				if err := backing.PutSetting(ctx, extensionSandboxKey, json.RawMessage(`{"seeded":true}`)); err != nil {
					rt.Fatal(err)
				}
			}
		case 4:
			if err := backing.PutSetting(ctx, extensionSandboxKey, json.RawMessage(`{"seeded":true}`)); err != nil {
				rt.Fatal(err)
			}
		}

		// Initial transition list (1..3 modules from universe).
		initCount := rapid.IntRange(1, 3).Draw(rt, "initTransCount")
		perm := rapid.Permutation(universe).Draw(rt, "transOrder")
		initialTransitions := canonicalSortedIDs(perm[:initCount])
		activeTransitions := slices.Clone(initialTransitions)

		// Existing deployments may start with explicit enabled/disabled choices.
		if !isFreshOrigin {
			var initEnabled, initDisabled []string
			for _, id := range universe {
				switch rapid.IntRange(0, 2).Draw(rt, "initChoice_"+id) {
				case 1:
					initEnabled = append(initEnabled, id)
				case 2:
					initDisabled = append(initDisabled, id)
				}
			}
			if len(initEnabled) > 0 || len(initDisabled) > 0 {
				initSw := CanonicalModuleSwitch(db.ModuleSwitch{Enabled: initEnabled, Disabled: initDisabled})
				if err := backing.PutSetting(ctx, db.ModulesSettingKey, initSw); err != nil {
					rt.Fatal(err)
				}
			}
		}

		readSwitch := func() db.ModuleSwitch {
			var sw db.ModuleSwitch
			if _, err := backing.Setting(ctx, db.ModulesSettingKey, &sw); err != nil {
				rt.Fatal(err)
			}
			return sw
		}
		readSettled := func() []string {
			var settled []string
			if _, err := backing.Setting(ctx, optInMigrationsKey, &settled); err != nil {
				rt.Fatal(err)
			}
			return settled
		}
		storeHasPriorEvidence := func() bool {
			if len(canonicalSortedIDs(readSettled())) > 0 {
				return true
			}
			var prior bool
			if found, err := backing.Setting(ctx, db.BuiltinPriorManagerKey, &prior); err != nil {
				rt.Fatal(err)
			} else if found {
				return prior
			}
			var sandbox struct {
				Seeded bool `json:"seeded"`
			}
			if _, err := backing.Setting(ctx, extensionSandboxKey, &sandbox); err != nil {
				rt.Fatal(err)
			}
			return sandbox.Seeded
		}

		frozenFalse := func() bool {
			var prior bool
			found, err := backing.Setting(ctx, db.BuiltinPriorManagerKey, &prior)
			if err != nil {
				rt.Fatal(err)
			}
			return found && !prior
		}

		// Track owner actions to assert fresh-install safety and post-settlement disable permanence.
		ownerMutatedBeforeSettle := false
		ownerEnabled := map[string]bool{}
		ownerClearedAfterSettled := map[string]bool{}

		steps := rapid.IntRange(2, 12).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			action := rapid.IntRange(0, 6).Draw(rt, "action")
			switch action {
			case 0: // Boot (clean or with injected atomic/partial write failure)
				profileReadable := rapid.Bool().Draw(rt, "profileReadable")
				failWrite := rapid.IntRange(0, 4).Draw(rt, "failWrite")
				swBefore := readSwitch()
				settledBefore := readSettled()
				priorBefore, frozenFalseBefore := storeHasPriorEvidence(), frozenFalse()

				var st moduleSeedStore = backing
				if useNarrow {
					st = &narrowSeedStore{backing: backing, failAtPut: failWrite}
				} else if failWrite > 0 {
					backing.FailPuts(errors.New("injected batch write failure"))
				}

				got := seedModuleSwitch(ctx, st, swBefore, profileReadable, workspaceConfigured, activeTransitions, data.has, nil)
				backing.FailPuts(nil)

				swAfter := readSwitch()
				settledAfter := readSettled()

				// Invariant 1: Explicit disabled choices are never moved to enabled or dropped.
				for _, id := range swBefore.Disabled {
					if !slices.Contains(got.Disabled, id) || slices.Contains(got.Enabled, id) {
						rt.Fatalf("step %d: disabled module %q corrupted in returned switch %+v", step, id, got)
					}
					if slices.Contains(swAfter.Enabled, id) {
						rt.Fatalf("step %d: disabled module %q enabled in persisted switch %+v", step, id, swAfter)
					}
				}

				// Invariant 2: Persisted opt_in_migrations is canonical and strictly monotonic.
				if !slices.Equal(settledAfter, canonicalSortedIDs(settledAfter)) {
					rt.Fatalf("step %d: persisted settled %v is not canonical", step, settledAfter)
				}
				for _, id := range settledBefore {
					if !slices.Contains(settledAfter, id) {
						rt.Fatalf("step %d: settled lost previously committed %q (%v -> %v)", step, id, settledBefore, settledAfter)
					}
				}

				// Invariant 3: An untouched fresh install never auto-enables initial transitions without
				// saved data across partial writes, sandbox freezes, or restarts.
				if isFreshOrigin && !ownerMutatedBeforeSettle {
					for _, id := range initialTransitions {
						if ownerEnabled[id] || slices.Contains(data.used, id) {
							continue
						}
						if slices.Contains(got.Enabled, id) || slices.Contains(swAfter.Enabled, id) {
							rt.Fatalf("step %d: fresh install (origin=%d narrow=%v ws=%v) wrongly enabled initial opt-in %q (got=%+v persisted=%+v)",
								step, originKind, useNarrow, workspaceConfigured, id, got, swAfter)
						}
					}
				}

				// Invariant 4: Once settled and explicitly disabled/cleared by the owner, a module is never re-enabled.
				for id, cleared := range ownerClearedAfterSettled {
					if !cleared {
						continue
					}
					if slices.Contains(got.Enabled, id) || slices.Contains(swAfter.Enabled, id) {
						rt.Fatalf("step %d: settled module %q was re-enabled after owner disable/clear (got=%+v persisted=%+v)",
							step, id, got, swAfter)
					}
				}

				// Invariant 5: Clean boot settles all active transitions and preserves unsettled transitions iff priorBefore,
				// or the store froze false and the module holds saved data.
				if failWrite == 0 {
					for _, id := range activeTransitions {
						if !slices.Contains(settledAfter, id) {
							rt.Fatalf("step %d: clean boot did not settle %q (settled=%v)", step, id, settledAfter)
						}
						wasPending := !slices.Contains(settledBefore, id)
						hadChoice := hasModuleChoice(swBefore, id)
						if wasPending && !hadChoice {
							if priorBefore || frozenFalseBefore && slices.Contains(data.used, id) {
								if !slices.Contains(got.Enabled, id) || !slices.Contains(swAfter.Enabled, id) {
									rt.Fatalf("step %d: existing deployment failed to preserve %q (got=%+v persisted=%+v)", step, id, got, swAfter)
								}
							} else {
								if slices.Contains(got.Enabled, id) || slices.Contains(swAfter.Enabled, id) {
									rt.Fatalf("step %d: non-prior deployment wrongly enabled %q (got=%+v persisted=%+v)", step, id, got, swAfter)
								}
							}
						}
					}
				}

			case 1: // Simulate extmgr.loadSandboxes: db.FreezeBuiltinPriorManager + extension_sandbox.seeded=true
				var existingPrior bool
				foundPrior, err := backing.Setting(ctx, db.BuiltinPriorManagerKey, &existingPrior)
				if err != nil {
					rt.Fatal(err)
				}
				if !foundPrior {
					var sandbox struct {
						Seeded bool `json:"seeded"`
					}
					if _, err := backing.Setting(ctx, extensionSandboxKey, &sandbox); err != nil {
						rt.Fatal(err)
					}
					sw := readSwitch()
					// Matches db/module_switch.go builtinPriorEvidenceSQL.
					prior := sandbox.Seeded || len(sw.Enabled) > 0 || len(sw.Disabled) > 0
					if err := backing.PutSetting(ctx, db.BuiltinPriorManagerKey, prior); err != nil {
						rt.Fatal(err)
					}
				}
				if err := backing.PutSetting(ctx, extensionSandboxKey, json.RawMessage(`{"seeded":true}`)); err != nil {
					rt.Fatal(err)
				}

			case 2: // Owner explicitly disables a module
				id := rapid.SampledFrom(universe).Draw(rt, "disableID")
				sw := readSwitch()
				sw.Enabled = slices.DeleteFunc(sw.Enabled, func(s string) bool { return s == id })
				if !slices.Contains(sw.Disabled, id) {
					sw.Disabled = append(sw.Disabled, id)
				}
				sw = CanonicalModuleSwitch(sw)
				if err := backing.PutSetting(ctx, db.ModulesSettingKey, sw); err != nil {
					rt.Fatal(err)
				}
				delete(ownerEnabled, id)
				if slices.Contains(readSettled(), id) {
					ownerClearedAfterSettled[id] = true
				} else if isFreshOrigin {
					ownerMutatedBeforeSettle = true
				}

			case 3: // Owner explicitly enables a module
				id := rapid.SampledFrom(universe).Draw(rt, "enableID")
				sw := readSwitch()
				sw.Disabled = slices.DeleteFunc(sw.Disabled, func(s string) bool { return s == id })
				if !slices.Contains(sw.Enabled, id) {
					sw.Enabled = append(sw.Enabled, id)
				}
				sw = CanonicalModuleSwitch(sw)
				if err := backing.PutSetting(ctx, db.ModulesSettingKey, sw); err != nil {
					rt.Fatal(err)
				}
				ownerEnabled[id] = true
				delete(ownerClearedAfterSettled, id)
				if len(readSettled()) == 0 && isFreshOrigin {
					ownerMutatedBeforeSettle = true
				}

			case 4: // Owner clears an enabled module back to unselected
				id := rapid.SampledFrom(universe).Draw(rt, "clearID")
				sw := readSwitch()
				if slices.Contains(sw.Enabled, id) {
					sw.Enabled = slices.DeleteFunc(sw.Enabled, func(s string) bool { return s == id })
					sw = CanonicalModuleSwitch(sw)
					if err := backing.PutSetting(ctx, db.ModulesSettingKey, sw); err != nil {
						rt.Fatal(err)
					}
					delete(ownerEnabled, id)
					if slices.Contains(readSettled(), id) {
						ownerClearedAfterSettled[id] = true
					}
				}

			case 5: // Future release converts another built-in module to opt-in
				var remaining []string
				for _, id := range universe {
					if !slices.Contains(activeTransitions, id) {
						remaining = append(remaining, id)
					}
				}
				if len(remaining) > 0 {
					nextID := rapid.SampledFrom(remaining).Draw(rt, "futureTransition")
					activeTransitions = canonicalSortedIDs(append(activeTransitions, nextID))
				}

			case 6: // Clean restart idempotency check
				var st moduleSeedStore = backing
				if useNarrow {
					st = &narrowSeedStore{backing: backing}
				}
				first := seedModuleSwitch(ctx, st, readSwitch(), true, workspaceConfigured, activeTransitions, data.has, nil)
				putsBefore := backing.Puts()
				second := seedModuleSwitch(ctx, st, readSwitch(), true, workspaceConfigured, activeTransitions, data.has, nil)
				if backing.Puts() != putsBefore {
					rt.Fatalf("step %d: idempotent restart performed %d writes, want 0", step, backing.Puts()-putsBefore)
				}
				if !slices.Equal(first.Enabled, second.Enabled) || !slices.Equal(first.Disabled, second.Disabled) {
					rt.Fatalf("step %d: restart switch drifted: first=%+v second=%+v", step, first, second)
				}
			}
		}
	})
}

// TestOptInUpgradeRecordedCounterexamples pins minimal counterexamples captured during state-machine
// verification so each invariant boundary stays covered deterministically alongside the rapid checks.
func TestOptInUpgradeRecordedCounterexamples(t *testing.T) {
	ctx := t.Context()

	t.Run("frozen false prior marker beats seeded sandbox and tasks marker", func(t *testing.T) {
		// Counterexample: post-#38778 fresh install has tasks_kernel_seeded=true,
		// builtin_prior_manager=false, extension_sandbox.seeded=true, and no opt_in_migrations.
		// Checking extension_sandbox before builtin_prior_manager misclassified it as legacy.
		st := &platformtest.MemStore{}
		if err := st.PutSetting(ctx, tasksKernelSeededKey, true); err != nil {
			t.Fatal(err)
		}
		if err := st.PutSetting(ctx, db.BuiltinPriorManagerKey, false); err != nil {
			t.Fatal(err)
		}
		if err := st.PutSetting(ctx, extensionSandboxKey, json.RawMessage(`{"seeded":true}`)); err != nil {
			t.Fatal(err)
		}

		res := optInUpgradeSeed(ctx, st, db.ModuleSwitch{}, []string{"health", "recording"}, nothingSaved)
		if res.err != nil || len(res.add) != 0 || !slices.Equal(res.settled, []string{"health", "recording"}) {
			t.Fatalf("got %+v, want err=nil add=[] settled=[health recording]", res)
		}
	})

	t.Run("fresh workspace narrow store crash at write 2 before sandbox freeze stays opt-in off", func(t *testing.T) {
		// Counterexample: fresh install with workspaceConfigured=true on a sequential store crashing
		// at put #2 before extmgr freezes builtin_prior_manager. Writing modules before opt_in_migrations
		// left modules.enabled=[task-workspace] without opt_in_migrations, causing FreezeBuiltinPriorManager
		// to freeze true and restart to enable health and recording.
		backing := &platformtest.MemStore{}
		narrow := &narrowSeedStore{backing: backing, failAtPut: 2}
		got := seedModuleSwitch(ctx, narrow, db.ModuleSwitch{}, true, true, []string{"health", "recording"}, nothingSaved, t.Logf)
		assertSeedModules(t, got, taskWorkspaceModule)

		// Simulate FreezeBuiltinPriorManager + extension_sandbox seed before restart.
		var persisted db.ModuleSwitch
		if _, err := backing.Setting(ctx, db.ModulesSettingKey, &persisted); err != nil {
			t.Fatal(err)
		}
		prior := len(persisted.Enabled) > 0 || len(persisted.Disabled) > 0
		if err := backing.PutSetting(ctx, db.BuiltinPriorManagerKey, prior); err != nil {
			t.Fatal(err)
		}
		if err := backing.PutSetting(ctx, extensionSandboxKey, json.RawMessage(`{"seeded":true}`)); err != nil {
			t.Fatal(err)
		}

		narrow.failAtPut = 0
		got = seedModuleSwitch(ctx, narrow, persisted, true, true, []string{"health", "recording"}, nothingSaved, t.Logf)
		assertSeedModules(t, got, taskWorkspaceModule)
		assertOptInMigrationsSettled(t, backing, []string{"health", "recording"})
	})

	t.Run("blank-only settled slice does not fabricate prior-manager evidence", func(t *testing.T) {
		// Counterexample: a corrupt opt_in_migrations=[""] row has len==1 before canonicalization.
		// Treating raw len(settled)>0 as prior-manager evidence would wrongly enable unsettled opt-in modules.
		st := &platformtest.MemStore{}
		if err := st.PutSetting(ctx, optInMigrationsKey, []string{""}); err != nil {
			t.Fatal(err)
		}

		res := optInUpgradeSeed(ctx, st, db.ModuleSwitch{}, []string{"health", "recording"}, nothingSaved)
		if res.err != nil || len(res.add) != 0 || !slices.Equal(res.settled, []string{"health", "recording"}) {
			t.Fatalf("got %+v, want err=nil add=[] settled=[health recording]", res)
		}
	})
}
