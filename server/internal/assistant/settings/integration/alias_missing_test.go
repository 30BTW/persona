package integration_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/webpublishadapt/integration"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// TestAliasSwitchMissingInstallationAndForeignID restores the two assertions
// the old WeeklyCompat switch copy owned: a missing installation must not
// display as enabled/loaded, and an id outside the host alias table cannot be
// switched through the manager.
func TestAliasSwitchMissingInstallationAndForeignID(t *testing.T) {
	ctx := t.Context()
	store := moduleSettingsStore(t)
	dir := t.TempDir()
	config := &extmgr.Config{Listen: "127.0.0.1:0", Token: "alias-proof-token", PublicURL: "http://hub.example:0"}
	manager := extmgr.New(extmgr.Options{
		Dir: dir, Store: store, Config: config, Logf: integration.Logf(t),
		Lang: func() i18n.Lang { return i18n.En },
		// Hold the weekly program so no provider/record exists for the alias.
		Modules:              moduleswitch.Off("weekly-review"),
		BuiltinBootstraps:    settings.BuiltinBootstraps(map[string]extension.BuiltinBootstrap{}),
		BuiltinModuleAliases: []string{"weekly-review"},
	})
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- manager.Run(runCtx) }()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case <-manager.Started():
	case <-time.After(15 * time.Second):
		t.Fatal("manager did not start")
	}

	// A foreign id is rejected before any installation lookup.
	err := manager.SwitchModuleAlias(ctx, assistantwire.ModuleSwitchUpdate{
		Module: "foreign-plugin", State: assistantwire.ModuleSwitchStateEnabled,
	}, "phone")
	if !errors.Is(err, extension.ErrIdentity) {
		t.Fatalf("foreign module error=%v, want extension.ErrIdentity", err)
	}

	// The alias exists but has no provider/record: switching cannot succeed
	// with the same identity/not-found error, and projection must not show
	// it enabled or process-loaded.
	err = manager.SwitchModuleAlias(ctx, assistantwire.ModuleSwitchUpdate{
		Module: "weekly-review", State: assistantwire.ModuleSwitchStateEnabled,
	}, "phone")
	if !errors.Is(err, extension.ErrIdentity) || !errors.Is(err, extmgr.ErrNoProvider) {
		t.Fatalf("missing installation switch error=%v, want ErrNoProvider wrapping ErrIdentity", err)
	}
	view := assistantwire.ModuleSwitchView{}
	if err := manager.ProjectModuleAliases(ctx, &view); err != nil {
		t.Fatal(err)
	}
	for _, list := range [][]string{view.Enabled, view.Loaded} {
		if slices.Contains(list, "weekly-review") {
			t.Fatalf("missing installation displayed as enabled/loaded: %+v", view)
		}
	}
}
