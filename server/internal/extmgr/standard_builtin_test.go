package extmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
	"github.com/nwverse/persona/server/internal/extmgr/testdata/standard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

const standardID = "fixture-standard"
const standardModule = "fixture-module"

func standardFixture() builtinext.StandardExtension {
	return builtinext.StandardExtension{
		Module:           standardModule,
		Subcommand:       "run-fixture",
		Summary:          "Run fixture",
		Manifest:         standard.Manifest,
		Locales:          map[string][]byte{"ja": []byte(`{"name":"Fixture JA","ui":{"home":"Home JA"}}`)},
		Run:              standard.Run,
		EnabledByDefault: true,
	}
}

func TestStandardBuiltinValidation(t *testing.T) {
	manager := newTestManager(t)
	registry := extension.NewRegistry(t.TempDir(), nil, nil, 0)
	for _, invalid := range []struct{ old, replacement string }{
		{`"version"`, `"unknown"`}, {`"string"`, `"invalid-schema"`},
		{`"extension_protocol": 1`, `"extension_protocol": 99`}, {`"command": "fixture"`, `"command": "../fixture"`},
	} {
		desc := standardFixture()
		desc.Manifest = bytes.Replace(desc.Manifest, []byte(invalid.old), []byte(invalid.replacement), 1)
		if err := manager.addStandardBuiltin(registry, desc); err == nil {
			t.Errorf("accepted %s", invalid.replacement)
		}
	}
	desc := standardFixture()
	desc.Locales["ja"] = []byte(`{"name":1}`)
	if err := manager.addStandardBuiltin(registry, desc); err == nil || registry.Get(standardID) != nil {
		t.Fatal("invalid translations left a partial registration")
	}
	desc = standardFixture()
	desc.DisableBuiltinHandoff = true
	if err := manager.addStandardBuiltin(registry, desc); err != nil || registry.CanHandoffBuiltin(standardID) {
		t.Fatalf("handoff opt-out: %v", err)
	}
	if err := manager.addStandardBuiltin(registry, standardFixture()); err == nil || registry.CanHandoffBuiltin(standardID) {
		t.Fatal("duplicate registration changed the original handoff policy")
	}
}

func TestStandardBuiltinDefaults(t *testing.T) {
	manager := newTestManager(t)
	registry := extension.NewRegistry(t.TempDir(), nil, nil, 0)
	desc := builtinext.StandardExtension{Subcommand: "run-fixture", Manifest: standard.Manifest, Run: standard.Run}
	if err := manager.addStandardBuiltin(registry, desc); err != nil {
		t.Fatal(err)
	}
	if installed := registry.Get(standardID); installed == nil || installed.Record.Enabled || !registry.CanHandoffBuiltin(standardID) {
		t.Fatal("a standard built-in should start disabled and allow official handoff")
	}
}

type standardStore struct {
	*marketTestStore
	*storageMemory
}

func TestStandardBuiltinStorageBoundary(t *testing.T) {
	manifest, err := extension.Parse(standard.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	registry := extension.NewRegistry(t.TempDir(), nil, nil, 0)
	if err := registry.AddBuiltin(manifest, "", true); err != nil {
		t.Fatal(err)
	}
	legacy := registry.SnapshotExact(standardID)
	legacy.Record.InstalledAt, legacy.Record.UpdatedAt = time.Now(), time.Now()
	if _, err := (&extensions{}).storageScope(legacy, "legacy-run"); !errors.Is(err, storage.ErrDenied) {
		t.Fatalf("legacy built-in obtained business storage: %v", err)
	}
}

func checkStandardInstallation(t *testing.T, manager *Manager, current *extension.Extension) {
	t.Helper()
	rows, err := manager.store.(extension.Store).Extensions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(rows, func(row extension.Record) bool { return row.ID == standardID })
	if index < 0 {
		t.Fatal("missing plugins row before business storage access")
	}
	row := rows[index]
	if !row.Enabled || row.Source != current.Record.Source || row.StorageKey() != standardID || row.UpdatedAt.IsZero() ||
		row.InstalledAt.UnixMicro() != current.Record.InstalledAt.UnixMicro() || row.UpdatedAt.UnixMicro() != current.Record.UpdatedAt.UnixMicro() {
		t.Fatalf("persisted %s installation does not match the active runtime", current.Record.Source)
	}
	if row.GrantedDigest != extension.Digest(current.Full) || row.Granted.Storage == nil || !slices.Equal(row.Granted.Storage.Keys, []string{"state"}) {
		t.Fatal("persisted grants do not match the standard package")
	}
}

func renderStandard(t *testing.T, manager *Manager, key, state string) (wire.View, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	runtime := manager.extensions.get(standardID)
	if runtime == nil || runtime.proc == nil {
		t.Fatalf("missing process: %+v", runtime)
	}
	var view wire.View
	err := runtime.proc.Call(ctx, "ui.render", wire.UIParams{Contribution: "home", UIVersion: 6, State: state, Values: map[string]string{"key": key}}, &view)
	return view, err
}

func TestStandardBuiltinLifecycle(t *testing.T) {
	if os.Getenv("PERSONA_TEST_STANDARD_HOST") == "" {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestStandardBuiltinLifecycle$", "-test.v")
		cmd.Env = append(os.Environ(), "PERSONA_TEST_STANDARD_HOST=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("isolated host: %v\n%s", err, out)
		}
		t.Logf("%s", out)
		return
	}
	desc := standardFixture()
	builtinext.RegisterStandard(desc)
	t.Setenv("STANDARD_FIXTURE_PRIVATE", "manager-only")
	manager := newTestManager(t)
	if base := os.Getenv(dbtest.Env); base != "" {
		own, drop, err := dbtest.Own(t.Context(), base)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(drop)
		t.Setenv(dbtest.Env, own)
		database := storagePostgres(t)
		manager.store, manager.opts.Store = database, database
	} else {
		initial, err := json.Marshal(storage.NewState())
		if err != nil {
			t.Fatal(err)
		}
		store := &standardStore{&marketTestStore{newExtensionStore()}, &storageMemory{data: initial}}
		manager.store, manager.opts.Store = store, store
	}
	startTestExtensions(t, manager)
	registry := manager.extensions.reg
	compiled := registry.SnapshotExact(standardID)
	if compiled == nil || !registry.CanHandoffBuiltin(standardID) || compiled.Record.InstalledAt.IsZero() ||
		compiled.L10n.UITitle(i18n.Ja, "home", "") != "Home JA" || !slices.Equal(compiled.Manifest.Items("ui"), []string{"home"}) {
		t.Fatalf("standard built-in not mounted with its defaults: %+v", compiled)
	}
	dataDir := registry.DataDir(standardID)
	check := func(source, title, write, want string) {
		t.Helper()
		current := registry.SnapshotExact(standardID)
		if current == nil || current.Record.Source != source || current.Record.StorageKey() != standardID || current.Record.InstalledAt.UnixMicro() != compiled.Record.InstalledAt.UnixMicro() {
			t.Fatalf("installation changed: %+v", current)
		}
		checkStandardInstallation(t, manager, current)
		view, err := renderStandard(t, manager, "state", write)
		if err != nil || view.Title != title || view.State != want || view.Fallback != dataDir {
			t.Fatalf("%s: got %+v, %v", source, view, err)
		}
		_, err = renderStandard(t, manager, "private", "")
		storageExpectCode(t, err, extension.CodePermissionDenied)
	}
	check(extension.SourceBuiltin, "1.0.0:fresh", "before", "before")
	if os.Getenv(dbtest.Env) != "" {
		t.Run("PostgresRunFence", func(t *testing.T) {
			replacement := newTestManager(t)
			other := storagePostgres(t)
			replacement.store, replacement.opts.Store = other, other
			startTestExtensions(t, replacement)
			checkStandardInstallation(t, replacement, compiled)
			if view, err := renderStandard(t, replacement, "state", ""); err != nil || view.State != "before" {
				t.Fatalf("replacement lost committed state: %+v, %v", view, err)
			}
			_, err := renderStandard(t, manager, "state", "stale")
			storageExpectCode(t, err, "storage_retired")
		})
	}
	if err := registry.SetEnabled(t.Context(), standardID, false, "test"); err != nil {
		t.Fatal(err)
	}
	if runtime := manager.extensions.get(standardID); runtime != nil && runtime.proc != nil {
		t.Fatal("disabled extension retained its process")
	}
	if err := registry.SetEnabled(t.Context(), standardID, true, "test"); err != nil {
		t.Fatal(err)
	}
	check(extension.SourceBuiltin, "1.0.0:fresh", "", "before")
	if err := registry.SetConfig(t.Context(), standardID, []byte(`{"label":"saved"}`), "test"); err != nil {
		t.Fatal(err)
	}
	cycleModule := func() {
		t.Helper()
		manager.SyncModules(moduleswitch.Off(standardModule))
		registry = restartExtensions(manager)
		manager.startExtensions(t.Context())
		if registry.Get(standardID) != nil || manager.extensions.get(standardID) != nil || !slices.Contains(registry.DormantKeys(), standardID) {
			t.Fatal("disabled module exposed or lost the installation")
		}
		manager.SyncModules(moduleswitch.Set{})
		registry = restartExtensions(manager)
		manager.startExtensions(t.Context())
	}
	cycleModule()
	check(extension.SourceBuiltin, "1.0.0:saved", "", "before")
	dir := t.TempDir()
	manifest := bytes.Replace(standard.Manifest, []byte("1.0.0"), []byte("2.0.0"), 1)
	if err := os.WriteFile(filepath.Join(dir, extension.ManifestFile), manifest, 0644); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf("#!/bin/sh\nexec %q run-fixture 2.0.0\n", selfExecutable())
	if err := os.WriteFile(filepath.Join(dir, "fixture"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Preview(t.Context(), "dir:"+dir, standardID); err == nil {
		t.Fatal("unsigned package could take the built-in slot")
	}
	marketID := stageOfficialVoice(t, manager, deviceToken("dev_phone", roleFull), dir)
	record, entry, err := manager.marketEntry(marketID, standardID)
	if err != nil || !manager.builtinMarketUpgrade(record, entry) {
		t.Fatalf("official stdio upgrade not offered: %v", err)
	}
	market, err := manager.market(record)
	if err != nil {
		t.Fatal(err)
	}
	handoff := func() {
		t.Helper()
		if err := manager.marketsLoad(t.Context()); err != nil {
			t.Fatal(err)
		}
		preview, err := registry.PreviewMarket(t.Context(), market, marketID, entry, standardID)
		if err != nil {
			t.Fatal(err)
		}
		installed, err := registry.UpgradePlan(t.Context(), standardID, preview.ID, preview.Digest, nil, "test")
		if err != nil || !installed.Record.VerifiedBuiltinPredecessor() {
			t.Fatalf("official handoff failed: %v", err)
		}
	}
	handoff()
	check(extension.SourceInstalled, "2.0.0:saved", "", "before")
	check(extension.SourceInstalled, "2.0.0:saved", "after", "after")
	cycleModule()
	if _, err := registry.Rollback(t.Context(), standardID, "test"); err != nil {
		t.Fatal(err)
	}
	check(extension.SourceBuiltin, "1.0.0:saved", "", "after")
	if os.Getenv(dbtest.Env) != "" {
		handoff()
		if err := registry.Uninstall(t.Context(), standardID, true, "test"); err != nil {
			t.Fatal(err)
		}
		registry = restartExtensions(manager)
		manager.startExtensions(t.Context())
		fresh := registry.SnapshotExact(standardID)
		if fresh == nil || fresh.Record.InstalledAt.Equal(compiled.Record.InstalledAt) {
			t.Fatal("expected a fresh built-in after keep-data uninstall")
		}
		if fresh.Problem != "" || fresh.Record.InstalledAt.IsZero() {
			t.Fatalf("built-in failed to load after keep-data uninstall: %s", fresh.Problem)
		}
		compiled = fresh
		_, err := renderStandard(t, manager, "state", "")
		storageExpectCode(t, err, "not_found")
		check(extension.SourceBuiltin, "1.0.0:fresh", "new", "new")
		handoff()
		check(extension.SourceInstalled, "2.0.0:saved", "", "new")
		if err := registry.Uninstall(t.Context(), standardID, true, "test"); err != nil {
			t.Fatalf("verified handoff left the old retention unclaimed: %v", err)
		}
		if err := registry.SetConfig(t.Context(), standardID, []byte(`{"label":"recent"}`), "test"); err != nil {
			t.Fatal(err)
		}
		compiled = registry.SnapshotExact(standardID)
		handoff()
		check(extension.SourceInstalled, "2.0.0:recent", "latest", "latest")
	}
}
