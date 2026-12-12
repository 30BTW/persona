package extmgr

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/proto"
)

func lifecyclePackage(t *testing.T) string {
	t.Helper()
	dir, calls := schedulePackageDir(t, "lifecycle", "1.0.0", `[]`)
	mustWrite(t, filepath.Join(dir, extension.ManifestFile), fmt.Sprintf(`{
		"manifest_version":1,"id":"lifecycle","name":"Lifecycle","version":"1.0.0",
		"engines":{"extension_protocol":1},"activation_events":["on_startup","on_call"],
		"runtime":{"command":{%q:"schedule"},"env":{"SCHEDULE_FIXTURE_ID":"lifecycle","SCHEDULE_FIXTURE_CALLS":%q}},
		"node":{"command":{"linux-amd64":"schedule"},"machines":"computers","secrets":["api_key"]},
		"configuration":{"type":"object","properties":{"label":{"type":"string"},
			"computers":{"type":"array","items":{"type":"string","format":"machine","x-os":["linux"]}}}},
		"secrets":[{"name":"api_key","title":"Key"}],
		"contributes":{
			"ui":[{"id":"home","title":"Home","placement":"nav_page"},
				{"id":"today","title":"Today","placement":"widget","families":["small"],"opens":"home"}],
			"mcp_tools":[{"id":"lifecycle_read","description":"Read notes.","access":"read","input_schema":{"type":"object","properties":{}}}],
			"prompt_sections":[{"id":"notes","files":{"en":"notes.md"},"tools":["lifecycle_read"]}],
			"schedules":[{"id":"daily","title":"Daily","every_minutes":15}]
		}}`, runtime.GOOS+"-"+runtime.GOARCH, calls))
	mustWrite(t, filepath.Join(dir, "notes.md"), "Lifecycle instructions.\n")
	return dir
}

func TestZeroResidualLifecycle(t *testing.T) {
	t.Run("uninstall", func(t *testing.T) { checkZeroResidualLifecycle(t, false) })
	t.Run("purge", func(t *testing.T) { checkZeroResidualLifecycle(t, true) })
}

func checkZeroResidualLifecycle(t *testing.T, purge bool) {
	t.Helper()
	ctx := t.Context()
	manager, store := extensionTestHub(t)
	var refresh atomic.Int32
	manager.opts.MCPToolsChanged = func() { refresh.Add(1) }
	scheduler, schedules, clock := newTestScheduleScheduler(t, manager)
	key := scheduleKey("lifecycle", "daily")
	_, seen := extensionNodeMachine(t, manager, "box", "linux", "amd64", false)
	plugins := manager.extensions
	reg := plugins.reg
	const id = "lifecycle"
	dir := lifecyclePackage(t)
	installForTest(t, manager, dir)
	if err := plugins.allowHost(ctx, reg.Snapshot(id), "feeds.example.org", "test"); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetSecret(ctx, id, "api_key", "fixture", "test"); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetConfig(ctx, id, []byte(`{"label":"Notes","computers":["box"]}`), "test"); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(reg.DataDir(id), "notes")
	mustWrite(t, file, "saved")
	before := reg.Snapshot(id).Record
	check := func(active, installed bool, offset int) {
		t.Helper()
		if active {
			if err := plugins.get(id).proc.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			scheduler.reconcile(ctx)
		} else {
			if current := plugins.get(id); current != nil && current.proc != nil {
				t.Fatal("program still published")
			}
			clock.advance(time.Hour)
			scheduler.runDue(ctx)
			scheduler.waitRuns()
			if _, err := os.Stat(filepath.Join(dir, "schedule-calls")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("inactive schedule dispatched: %v", err)
			}
		}
		row, exists := scheduleRowMap(t, schedules)[key]
		if exists != installed || (exists && row.PausedAt.IsZero()) != active {
			t.Fatalf("schedule: active=%v installed=%v row=%+v", active, installed, row)
		}
		nav := slices.ContainsFunc(plugins.uiPlaces("nav_page", "", ""), func(place UIPlace) bool { return place.Extension == id })
		widget := slices.ContainsFunc(plugins.widgetPlaces(""), func(place WidgetPlace) bool { return place.Extension == id })
		tool := manager.ExtensionAssistantTool("lifecycle_read")
		prompt := strings.Contains(plugins.extensionInstructions(ctx, ""), "Lifecycle instructions.")
		if nav != active || widget != active || tool != active || prompt != active || refresh.Swap(0) == 0 {
			t.Fatalf("active=%v navigation=%v widget=%v tool=%v prompt=%v", active, nav, widget, tool, prompt)
		}
		waitLong(t, "registry-triggered node sync", func() bool {
			for _, call := range seen()[offset:] {
				if call.Method != "plugin.node.sync" {
					continue
				}
				var sync proto.PluginNodeSync
				if err := json.Unmarshal(must(json.Marshal(call.Params)), &sync); err != nil {
					t.Fatal(err)
				}
				runs := slices.ContainsFunc(sync.Programs, func(program proto.PluginNodeProgram) bool { return program.ID == id })
				if runs == active && slices.Contains(sync.Installed, id) == installed {
					return true
				}
			}
			return false
		})
		if active {
			waitLong(t, "node program started", func() bool {
				states := plugins.nodes.views(id)
				return len(states) == 1 && states[0].State == "running"
			})
		} else {
			manager.NodeEvent("box", "plugin.node.state", json.RawMessage(`{"id":"lifecycle","version":"1.0.0","state":"running"}`))
			if got := plugins.nodes.views(id); len(got) != 0 {
				t.Fatalf("inactive node states=%+v", got)
			}
		}
		data, err := os.ReadFile(file)
		if purge && !installed {
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("business data after purge: %v", err)
			}
		} else if err != nil || string(data) != "saved" {
			t.Fatalf("business data: %q %v", data, err)
		}
		secrets, err := store.ExtensionSecrets(ctx, id)
		if (len(plugins.ownerHosts(id)) != 0) != installed {
			t.Fatalf("installed=%v owner-approved destinations=%v", installed, plugins.ownerHosts(id))
		}
		if err != nil || (len(secrets) != 0) != installed {
			t.Fatalf("installed=%v secret count=%d err=%v", installed, len(secrets), err)
		}
	}
	check(true, true, 0)
	for _, enabled := range []bool{false, true} {
		offset := len(seen())
		withNodeSyncsHeld(manager, "box", func() {
			previous := plugins.get(id).proc
			if err := reg.SetEnabled(ctx, id, enabled, "test"); err != nil {
				t.Fatal(err)
			}
			if !enabled && (previous.Ready() || len(plugins.nodes.views(id)) != 0) {
				t.Fatal("runtime or node state still active before sync")
			}
		})
		check(enabled, true, offset)
		if current := reg.Snapshot(id).Record; current.GrantedDigest != before.GrantedDigest || !sameValue(current.Config, before.Config) {
			t.Fatal("switch changed consent or preferences")
		}
	}
	offset := len(seen())
	path := "/api/v1/extensions/lifecycle/-/"
	if purge {
		path += "?keep_data=0"
	}
	previous := plugins.get(id).proc
	if code, out := call(t, manager.routes(), "DELETE", path, manager.cfg.Token, ""); code != 200 {
		t.Fatal(code, out)
	}
	if previous.Ready() || len(plugins.nodes.views(id)) != 0 {
		t.Fatal("runtime or node state still active after uninstall")
	}
	check(false, false, offset)
	if reg.Get(id) != nil || len(store.rows) != 0 {
		t.Fatal("installation grants survived removal")
	}
}

func TestUninstallDataIntent(t *testing.T) {
	for _, test := range []struct {
		name, query, adminBody string
		status                 int
		purge                  bool
	}{
		{"default", "", "", 200, false},
		{"keep", "?keep_data=true", "", 200, false},
		{"purge", "?keep_data=0", "", 200, true},
		{"invalid", "?keep_data=no", "", 400, false},
		{"ambiguous", "?keep_data=0&keep_data=1", "", 400, false},
		{"admin-default", "", `{}`, 200, false},
		{"admin-null", "", `{"keep_data":null}`, 200, false},
		{"admin-purge", "", `{"keep_data":false}`, 200, true},
		{"admin-invalid", "", `{"keep_data":"false"}`, 400, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			manager, _ := extensionTestHub(t)
			installForTest(t, manager, bundleGraphPackage(t, "intent", "1.0.0"))
			reg := manager.extensions.reg
			file := filepath.Join(reg.DataDir("intent"), "notes")
			mustWrite(t, file, "saved")
			var code int
			if test.adminBody != "" {
				code, _ = adminCall(t, adminRoutes(manager), "DELETE", "/api/v1/admin/extensions/intent", test.adminBody)
			} else {
				code, _ = call(t, manager.routes(), "DELETE", "/api/v1/extensions/intent/-/"+test.query, manager.cfg.Token, "")
			}
			if code != test.status || (reg.Get("intent") == nil) != (code == 200) {
				t.Fatalf("HTTP %d, expected %d and matching installation state", code, test.status)
			}
			if _, err := os.Stat(file); test.purge && !errors.Is(err, os.ErrNotExist) || !test.purge && err != nil {
				t.Fatalf("purge=%v, file stat: %v", test.purge, err)
			}
		})
	}
}

func TestLifecycleReinstallPostgres(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := t.Context()
	address, cleanup, err := dbtest.Own(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	store, err := db.Open(ctx, address, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	manager := newTestManager(t)
	manager.store = store
	startTestExtensions(t, manager)
	reg := manager.extensions.reg
	const id = "lifecycle"
	dir := lifecyclePackage(t)
	manifest, err := os.ReadFile(filepath.Join(dir, extension.ManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	installForTest(t, manager, dir)
	if err := reg.SetConfig(ctx, id, []byte(`{"label":"Notes","computers":["box"]}`), "test"); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetSecret(ctx, id, "api_key", "fixture", "test"); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(reg.DataDir(id), "notes")
	mustWrite(t, file, "saved")
	backup, _, err := reg.BackupData(id, "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	revision := db.DefaultExtensionTrustRevision
	if _, err := store.ReplaceExtensionTrust(ctx, id, "owner", []string{"health"}, "user", &revision); err != nil {
		t.Fatal(err)
	}
	checkTrust := func(granted bool) {
		t.Helper()
		all, err := store.ExtensionTrusts(ctx)
		if err != nil {
			t.Fatal(err)
		}
		trust, exists := all[id]
		if exists != granted || granted && (trust.Trust != "owner" || !slices.Contains(trust.Categories, "health")) {
			t.Fatalf("granted=%v, trust=%+v", granted, trust)
		}
	}
	if err := reg.SetEnabled(ctx, id, false, "test"); err != nil {
		t.Fatal(err)
	}
	checkTrust(true)
	if code, out := adminCall(t, adminRoutes(manager), "DELETE", "/api/v1/admin/extensions/lifecycle", `{}`); code != 200 {
		t.Fatal(code, out)
	}
	checkTrust(false)
	if secrets, err := store.ExtensionSecrets(ctx, id); err != nil || len(secrets) != 0 {
		t.Fatalf("secrets after removal: %d, %v", len(secrets), err)
	}
	reinstall := func(source string, consent bool) error {
		preview, err := reg.Preview(ctx, "dir:"+source, "")
		if err != nil {
			return err
		}
		digest := preview.Digest
		if !consent {
			digest = ""
		}
		_, err = reg.Install(ctx, preview.ID, digest, "test")
		return err
	}
	if err := reinstall(lifecyclePackage(t), true); !errors.Is(err, extension.ErrIdentity) {
		t.Fatalf("changed origin: %v", err)
	}
	setVersion(t, dir, "2.0.0")
	if err := reinstall(dir, true); !errors.Is(err, extension.ErrIdentity) {
		t.Fatalf("incompatible version: %v", err)
	}
	mustWrite(t, filepath.Join(dir, extension.ManifestFile), string(manifest))
	mustWrite(t, filepath.Join(dir, "notes.md"), "Different package.")
	if err := reinstall(dir, true); !errors.Is(err, extension.ErrIdentity) {
		t.Fatalf("replaced unsigned package: %v", err)
	}
	mustWrite(t, filepath.Join(dir, "notes.md"), "Lifecycle instructions.\n")
	if err := reinstall(dir, false); err == nil {
		t.Fatal("reused consent")
	}
	if err := reinstall(dir, true); err != nil {
		t.Fatal(err)
	}
	checkTrust(false)
	if data, err := os.ReadFile(file); err != nil || string(data) != "saved" {
		t.Fatalf("business data: %q %v", data, err)
	}
	if got := reg.Snapshot(id).Record.Config; !sameValue(got, []byte(`{"label":"Notes"}`)) {
		t.Fatalf("restored unsafe choices or lost preference: %s", got)
	}
	if secrets, err := store.ExtensionSecrets(ctx, id); err != nil || len(secrets) != 0 {
		t.Fatalf("secrets after reinstall: %d, %v", len(secrets), err)
	}
	if code, out := call(t, manager.routes(), "DELETE", "/api/v1/extensions/lifecycle/-/?keep_data=false", manager.cfg.Token, ""); code != 200 {
		t.Fatal(code, out)
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("purged file: %v", err)
	}
	if _, err := os.Stat(backup); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("purged backup: %v", err)
	}
	if err := reinstall(lifecyclePackage(t), true); err != nil {
		t.Fatal(err)
	}
	if got := reg.Snapshot(id).Record.Config; !sameValue(got, []byte(`{}`)) {
		t.Fatalf("purged preferences: %s", got)
	}
}
