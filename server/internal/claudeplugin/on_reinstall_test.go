package claudeplugin

import (
	"context"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/proto"
)

// TestOpOnReinstallsAfterExternalRemovalWithoutPriorCheck verifies that running
// OpOn ("persona-link plugin on") forgets stale Installed markers for config
// directories where the plugin was removed outside Persona, even when no
// intervening OpCheck had yet observed the removal, after a disable+uninstall,
// after OpOff+uninstall, or when installation must defer while a session is open.
func TestOpOnReinstallsAfterExternalRemovalWithoutPriorCheck(t *testing.T) {
	t.Run("removed outside Persona before next OpCheck", func(t *testing.T) {
		fx := newFixture(t, "0.1.0")
		fx.do(t, OpCheck)
		if fx.f.plugin(fx.dir, id) == nil {
			t.Fatal("expected initial install")
		}

		// User removes the plugin in Claude Code and runs `persona-link plugin on`
		// before the next hourly OpCheck runs.
		delete(fx.f.dir(fx.dir).plugins, id)
		st := fx.do(t, OpOn)
		if st.State != proto.ClaudePluginInstalled || !st.Changed || st.ConfigDirs[0].OptedOut != "" {
			t.Fatalf("OpOn after external removal = %+v, want installed with no opt-out", st)
		}
		if p := fx.f.plugin(fx.dir, id); p == nil || !p.enabled {
			t.Fatalf("plugin after OpOn = %+v, want installed and enabled", p)
		}
	})

	t.Run("disabled then removed outside Persona before OpOn", func(t *testing.T) {
		fx := newFixture(t, "0.1.0")
		fx.do(t, OpCheck)

		// User disables in Claude Code, OpCheck records {Installed: true, OptedOut: disabled}.
		fx.f.dir(fx.dir).plugins[id].enabled = false
		st := fx.do(t, OpCheck)
		if st.State != proto.ClaudePluginDisabled || st.ConfigDirs[0].OptedOut != proto.ClaudePluginOptedOutDisabled {
			t.Fatalf("after disable OpCheck = %+v, want disabled opt-out", st)
		}

		// User later uninstalls in Claude Code and runs OpOn.
		delete(fx.f.dir(fx.dir).plugins, id)
		st = fx.do(t, OpOn)
		if st.State != proto.ClaudePluginInstalled || !st.Changed || st.ConfigDirs[0].OptedOut != "" {
			t.Fatalf("OpOn after disable+uninstall = %+v, want installed with no opt-out", st)
		}
	})

	t.Run("OpOff then removed outside Persona before OpOn", func(t *testing.T) {
		fx := newFixture(t, "0.1.0")
		fx.do(t, OpCheck)
		fx.do(t, OpOff)

		delete(fx.f.dir(fx.dir).plugins, id)
		st := fx.do(t, OpOn)
		if st.State != proto.ClaudePluginInstalled || !st.Changed || st.ConfigDirs[0].OptedOut != "" {
			t.Fatalf("OpOn after OpOff+uninstall = %+v, want installed with no opt-out", st)
		}
	})

	t.Run("OpOn deferred by InUse installs on next OpCheck instead of opting out", func(t *testing.T) {
		fx := newFixture(t, "0.1.0")
		inUse := false
		fx.m.InUse = func(string) bool { return inUse }

		fx.do(t, OpCheck)
		delete(fx.f.dir(fx.dir).plugins, id)

		// Session is open during OpOn: install must defer without re-recording an opt-out.
		inUse = true
		st := fx.do(t, OpOn)
		if st.State != proto.ClaudePluginNotInstalled || st.ConfigDirs[0].OptedOut != "" {
			t.Fatalf("OpOn while InUse = %+v, want not_installed with empty OptedOut", st)
		}
		if fx.f.plugin(fx.dir, id) != nil {
			t.Fatal("OpOn installed while session was open")
		}

		// Session closes: the following OpCheck must install instead of opting out.
		inUse = false
		st = fx.do(t, OpCheck)
		if st.State != proto.ClaudePluginInstalled || !st.Changed || st.ConfigDirs[0].OptedOut != "" {
			t.Fatalf("OpCheck after deferred OpOn = %+v, want installed with empty OptedOut", st)
		}
	})

	t.Run("OpOn still leaves a disabled plugin turned off", func(t *testing.T) {
		fx := newFixture(t, "0.1.0")
		fx.do(t, OpCheck)
		fx.f.dir(fx.dir).plugins[id].enabled = false

		st := fx.do(t, OpOn)
		if st.State != proto.ClaudePluginDisabled || st.ConfigDirs[0].OptedOut != proto.ClaudePluginOptedOutDisabled {
			t.Fatalf("OpOn with disabled plugin = %+v, want disabled", st)
		}
		if p := fx.f.plugin(fx.dir, id); p == nil || p.enabled {
			t.Fatalf("OpOn re-enabled disabled plugin: %+v", p)
		}
	})
}

// TestManagerOpOnOptOutStateMachineProperty exercises randomized sequences of
// Manager operations and external Claude Code changes, verifying that OpOn
// always forgets prior uninstall history (whether or not OpCheck ran in
// between) while preserving disabled-in-Claude-Code opt-out and normal
// OpCheck uninstall opt-out semantics.
func TestManagerOpOnOptOutStateMachineProperty(t *testing.T) {
	var sawOpOnReinstallAfterUnseenRemoval int
	var sawOpOnDeferredInstall int
	var sawOpCheckRespectedRemoval int

	rapid.Check(t, func(rt *rapid.T) {
		fx := newFixture(t, "0.1.0")
		inUse := false
		fx.m.InUse = func(string) bool { return inUse }

		// Track whether Persona currently believes this dir is installed (so an
		// external removal followed directly by OpCheck should opt out).
		installedKnown := false
		removedUnseenByCheck := false

		steps := rapid.IntRange(4, 16).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			op := rapid.IntRange(0, 7).Draw(rt, "op")
			switch op {
			case 0: // OpCheck
				wasPresent := fx.f.plugin(fx.dir, id) != nil
				st, err := fx.m.Do(context.Background(), OpCheck)
				if err != nil {
					rt.Fatalf("step %d OpCheck: %v", step, err)
				}
				if !wasPresent && installedKnown {
					if st.State != proto.ClaudePluginNotInstalled || st.ConfigDirs[0].OptedOut != proto.ClaudePluginOptedOutUninstalled {
						rt.Fatalf("step %d: OpCheck did not respect external removal: %+v", step, st)
					}
					sawOpCheckRespectedRemoval++
					installedKnown = false
				}
				if fx.f.plugin(fx.dir, id) != nil {
					installedKnown = true
				}
				removedUnseenByCheck = false
			case 1: // OpOn
				before := fx.f.plugin(fx.dir, id)
				wasAbsent := before == nil
				wasDisabled := before != nil && !before.enabled
				wasUnseenRemoval := wasAbsent && removedUnseenByCheck

				st, err := fx.m.Do(context.Background(), OpOn)
				if err != nil {
					rt.Fatalf("step %d OpOn: %v", step, err)
				}
				if wasAbsent {
					if !inUse {
						if st.State != proto.ClaudePluginInstalled || st.ConfigDirs[0].OptedOut != "" {
							rt.Fatalf("step %d: OpOn with absent plugin & !inUse = %+v, want installed", step, st)
						}
						if wasUnseenRemoval {
							sawOpOnReinstallAfterUnseenRemoval++
						}
						installedKnown = true
					} else {
						if st.State != proto.ClaudePluginNotInstalled || st.ConfigDirs[0].OptedOut != "" {
							rt.Fatalf("step %d: OpOn while inUse = %+v, want deferred without opt-out", step, st)
						}
						installedKnown = false
						// Immediately verify closing the session lets the next OpCheck install.
						inUse = false
						st2, err := fx.m.Do(context.Background(), OpCheck)
						if err != nil {
							rt.Fatalf("step %d deferred OpCheck: %v", step, err)
						}
						if st2.State != proto.ClaudePluginInstalled || st2.ConfigDirs[0].OptedOut != "" {
							rt.Fatalf("step %d: OpCheck after deferred OpOn = %+v, want installed", step, st2)
						}
						sawOpOnDeferredInstall++
						installedKnown = true
					}
				} else if wasDisabled {
					if st.State != proto.ClaudePluginDisabled || st.ConfigDirs[0].OptedOut != proto.ClaudePluginOptedOutDisabled {
						rt.Fatalf("step %d: OpOn re-enabled disabled plugin: %+v", step, st)
					}
					installedKnown = true
				} else {
					if st.State != proto.ClaudePluginInstalled || st.ConfigDirs[0].OptedOut != "" {
						rt.Fatalf("step %d: OpOn with enabled plugin = %+v, want installed", step, st)
					}
					installedKnown = true
				}
				removedUnseenByCheck = false
			case 2: // OpOff
				if _, err := fx.m.Do(context.Background(), OpOff); err != nil {
					rt.Fatalf("step %d OpOff: %v", step, err)
				}
			case 3: // OpInstall
				st, err := fx.m.Do(context.Background(), OpInstall)
				if err != nil {
					rt.Fatalf("step %d OpInstall: %v", step, err)
				}
				if st.State != proto.ClaudePluginInstalled || st.ConfigDirs[0].OptedOut != "" {
					rt.Fatalf("step %d: OpInstall = %+v, want installed", step, st)
				}
				installedKnown = true
				removedUnseenByCheck = false
			case 4: // OpUninstall
				if _, err := fx.m.Do(context.Background(), OpUninstall); err != nil {
					rt.Fatalf("step %d OpUninstall: %v", step, err)
				}
				installedKnown = false
				removedUnseenByCheck = false
			case 5: // External uninstall in Claude Code
				if fx.f.plugin(fx.dir, id) != nil {
					delete(fx.f.dir(fx.dir).plugins, id)
					if installedKnown {
						removedUnseenByCheck = true
					}
				}
			case 6: // External disable/enable toggle in Claude Code
				if p := fx.f.plugin(fx.dir, id); p != nil {
					p.enabled = !p.enabled
				}
			case 7: // Toggle InUse
				inUse = !inUse
			}
		}
	})

	if sawOpOnReinstallAfterUnseenRemoval == 0 || sawOpOnDeferredInstall == 0 || sawOpCheckRespectedRemoval == 0 {
		t.Fatalf("anti-vacuity: unseenRemoval=%d deferredInstall=%d checkRespectedRemoval=%d",
			sawOpOnReinstallAfterUnseenRemoval, sawOpOnDeferredInstall, sawOpCheckRespectedRemoval)
	}
}
