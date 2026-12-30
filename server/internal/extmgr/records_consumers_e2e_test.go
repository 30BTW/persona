package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/testkit/claimtest"
)

// These are the D2 release gates from the formal top-level Program binaries:
// real stdio, production Manager initialization/storage callbacks, real
// PostgreSQL and a fresh process using the same installation and records.
// They never substitute an in-memory store.

var healthUndoActionPattern = regexp.MustCompile(`"key":"([0-9a-f]{8}-[0-9a-f-]{27,})"`)

type recordConsumerHarness struct {
	t        *testing.T
	manager  *Manager
	database *db.DB
	id       string
	binary   string
	dir      string
	proc     *host.Proc
}

func newRecordConsumerHarness(t *testing.T, id, extensionDir string) *recordConsumerHarness {
	t.Helper()
	database := storagePostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cleanupRecordConsumerRows(ctx, database, id)

	manager := newTestManager(t)
	manager.store, manager.opts.Store = database, database
	startTestExtensions(t, manager)

	dir := shortTempDir(t)
	binary := filepath.Join(dir, id)
	buildCtx, stopBuild := context.WithTimeout(t.Context(), 3*time.Minute)
	defer stopBuild()
	build := exec.CommandContext(buildCtx, "go", "build", "-o", binary, ".")
	build.Dir, build.Env = extensionDir, append(os.Environ(), "GOWORK=off", "GOPROXY=off")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build formal %s Program: %v\n%s", id, err, out)
	}
	manifestRaw, err := exec.CommandContext(ctx, binary, "manifest").Output()
	if err != nil {
		t.Fatalf("read %s manifest: %v", id, err)
	}
	packaged, err := extension.PackagedManifest(manifestRaw, false)
	if err != nil {
		t.Fatalf("package %s manifest: %v", id, err)
	}
	var parsed extension.Manifest
	if err := json.Unmarshal(packaged, &parsed); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	row := extension.Record{
		ID: id, Source: extension.SourceInstalled, Version: parsed.Version, Manifest: packaged,
		Enabled: true, InstalledAt: at, UpdatedAt: at, Granted: parsed.Permissions,
	}
	if err := database.PutExtension(ctx, row); err != nil {
		t.Fatalf("install %s: %v", id, err)
	}
	if err := manager.extensions.reg.Load(ctx); err != nil {
		t.Fatal(err)
	}

	h := &recordConsumerHarness{t: t, manager: manager, database: database, id: id, binary: binary, dir: dir}
	t.Cleanup(func() {
		h.stop()
		cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cleanupRecordConsumerRows(cleanup, database, id)
	})
	h.restart()
	return h
}

func (h *recordConsumerHarness) restart() {
	h.t.Helper()
	h.stop()
	p := h.manager.extensions.reg.SnapshotExact(h.id)
	if p == nil {
		h.t.Fatalf("%s is not registered", h.id)
	}
	hp := &hubExtension{id: h.id}
	spec, err := h.manager.extensions.specOf(tContext(h.t), p, hp)
	if err != nil {
		h.t.Fatal(err)
	}
	spec.Command, spec.Args, spec.Dir = h.binary, nil, h.dir
	spec.CleanEnv, spec.OnCall, spec.Startup = true, true, false
	process := host.Start(tContext(h.t), spec)
	hp.proc = process
	h.manager.extensions.mu.Lock()
	h.manager.extensions.byID[h.id] = hp
	h.manager.extensions.mu.Unlock()
	h.proc = process
}

func (h *recordConsumerHarness) stop() {
	if h.proc != nil {
		h.proc.Stop()
		h.proc = nil
	}
}

func tContext(t *testing.T) context.Context { return t.Context() }

func (h *recordConsumerHarness) call(method string, params any, out any) error {
	ctx, cancel := context.WithTimeout(h.t.Context(), 45*time.Second)
	defer cancel()
	return h.proc.Call(ctx, method, params, out)
}

func (h *recordConsumerHarness) render(contribution, state string) (*wire.View, error) {
	var view wire.View
	err := h.call("ui.render", wire.UIParams{
		Contribution: contribution, Placement: "extension_page", UIVersion: 6, Locale: "en", State: state,
	}, &view)
	return &view, err
}

func (h *recordConsumerHarness) action(contribution, state, action string, values map[string]string) (*wire.ActionResult, error) {
	var result wire.ActionResult
	err := h.call("ui.action", wire.UIParams{
		Contribution: contribution, Placement: "extension_page", UIVersion: 6, Locale: "en",
		State: state, Action: action, Values: values,
	}, &result)
	return &result, err
}

func (h *recordConsumerHarness) recordCount(collection string) int {
	h.t.Helper()
	var count int
	err := h.database.QueryRow(tContext(h.t), `SELECT count(*) FROM extension_records r
		JOIN extension_storage_spaces s ON s.id=r.space_id
		WHERE s.plugin=$1 AND r.collection=$2`, h.id, collection).Scan(&count)
	if err != nil {
		h.t.Fatal(err)
	}
	return count
}

func (h *recordConsumerHarness) highSeq(collection string) int64 {
	h.t.Helper()
	var high int64
	err := h.database.QueryRow(tContext(h.t), `SELECT coalesce((SELECT h.high_seq FROM extension_record_heads h
		JOIN extension_storage_spaces s ON s.id=h.space_id
		WHERE s.plugin=$1 AND h.collection=$2),0)`, h.id, collection).Scan(&high)
	if err != nil {
		h.t.Fatal(err)
	}
	return high
}

func TestHealthProgramRecordsReadUndoAndRestartPostgres(t *testing.T) {
	h := newRecordConsumerHarness(t, "health", "../../../extensions/health")
	root := `{"page":"intake","kind":"water"}`
	if _, err := h.action(homeUIForRecordsE2E, root, "log", map[string]string{"amount": "250"}); err != nil {
		t.Fatalf("record water through formal Program: %v", err)
	}
	view, err := h.render(homeUIForRecordsE2E, root)
	if err != nil {
		t.Fatalf("read intake after write: %v", err)
	}
	undo := firstHealthUndoAction(t, view)

	h.restart()
	view, err = h.render(homeUIForRecordsE2E, root)
	if err != nil {
		t.Fatalf("read intake after process restart: %v", err)
	}
	if after := firstHealthUndoAction(t, view); after != undo {
		t.Fatalf("restart changed active entry/undo identity: %q != %q", after, undo)
	}
	if _, err := h.action(homeUIForRecordsE2E, root, undo, nil); err != nil {
		t.Fatalf("undo persisted entry: %v", err)
	}
	firstHigh := h.highSeq("entries")
	if firstHigh == 0 {
		t.Fatal("undo did not advance the entries collection")
	}
	if _, err := h.action(homeUIForRecordsE2E, root, undo, nil); err != nil {
		t.Fatalf("repeated undo must be an idempotent success: %v", err)
	}
	if secondHigh := h.highSeq("entries"); secondHigh != firstHigh {
		t.Fatalf("repeated undo advanced high sequence: %d -> %d", firstHigh, secondHigh)
	}
}

func firstHealthUndoAction(t *testing.T, view *wire.View) string {
	t.Helper()
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	match := healthUndoActionPattern.FindSubmatch(raw)
	if len(match) != 2 {
		t.Fatalf("rendered intake has no active-entry undo action: %s", raw)
	}
	return "undo:" + string(match[1])
}

func TestCapturesProgramSaveReplayInboxActiveAndRestartPostgres(t *testing.T) {
	h := newRecordConsumerHarness(t, "captures", "../../../extensions/captures")
	const operation = "e2e-operation-0001"
	const note = "durable capture e2e marker"
	state := `{"operation":"` + operation + `"}`
	values := map[string]string{"note": note}

	for attempt := 0; attempt < 2; attempt++ {
		if _, err := h.action("inbox", state, "save", values); err != nil {
			t.Fatalf("save/replay capture attempt %d: %v", attempt+1, err)
		}
	}
	if got := h.recordCount("captures"); got != 1 {
		t.Fatalf("capture rows after replay = %d, want 1", got)
	}
	if got := h.recordCount("operations"); got != 1 {
		t.Fatalf("operation index rows = %d, want 1", got)
	}
	if got := h.recordCount("active"); got != 1 {
		t.Fatalf("active projection rows = %d, want 1", got)
	}

	h.restart()
	if _, err := h.action("inbox", state, "save", values); err != nil {
		t.Fatalf("save replay after process restart: %v", err)
	}
	view, err := h.render("inbox", "")
	if err != nil {
		t.Fatalf("read inbox after restart: %v", err)
	}
	raw, _ := json.Marshal(view)
	if !strings.Contains(string(raw), `"capture-waiting"`) || !strings.Contains(string(raw), "1 waiting") {
		t.Fatalf("inbox did not read the persisted active projection: %s", raw)
	}
	if _, err := h.render("active", ""); err != nil {
		t.Fatalf("read active projection after restart: %v", err)
	}
	if got := h.recordCount("captures"); got != 1 {
		t.Fatalf("capture rows after restart replay = %d, want 1", got)
	}
}

const homeUIForRecordsE2E = "home"

func cleanupRecordConsumerRows(ctx context.Context, database *db.DB, id string) {
	_ = database.Transaction(ctx, func(tx pgx.Tx) error {
		statements := []string{
			`DELETE FROM extension_record_batches WHERE space_id IN
				(SELECT id FROM extension_storage_spaces WHERE plugin=$1 OR extension_key=$1)`,
			`DELETE FROM extension_record_heads WHERE space_id IN
				(SELECT id FROM extension_storage_spaces WHERE plugin=$1 OR extension_key=$1)`,
			`DELETE FROM extension_storage_spaces WHERE plugin=$1 OR extension_key=$1`,
			`DELETE FROM plugins WHERE id=$1`,
		}
		for _, statement := range statements {
			if _, err := tx.Exec(ctx, statement, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// TestClaimedHealthWithOneFeatureOff drives the real write gate of a claimed Health: a feature that is off stops alone.
func TestClaimedHealthWithOneFeatureOff(t *testing.T) {
	h, ctx, key := newRecordConsumerHarness(t, "health", "../../../extensions/health"), t.Context(), newMarketKey(t)
	useOfficialMarket(t, "github:example/plugins", key.text)
	h.manager.extensions.markets = markets{loaded: true, byID: map[string]*marketState{"official": {rec: extension.MarketRecord{ID: "official", Spec: "github:example/plugins"}}}}
	p := h.manager.extensions.reg.SnapshotExact("health")
	row, root, contract := p.Record, t.TempDir(), healthhost.ClaimedModule(nil).Contract()
	row.Origin, row.MarketKey, row.PackageDigest, row.GrantedDigest = extension.MarketOrigin("official", "health"), key.text, "sha256:package", extension.Digest(p.Full)
	dir, reg := filepath.Join(root, "installed", row.StorageKey(), row.Version), extension.NewRegistry(root, h.database, nil, 0)
	if err := errors.Join(h.database.PutExtension(ctx, row), os.MkdirAll(dir, 0o755), os.WriteFile(filepath.Join(dir, extension.ManifestFile), row.Manifest, 0o644), reg.Load(ctx)); err != nil {
		t.Fatal(err)
	}
	h.manager.extensions.reg = reg
	run := func() { // the program as the registry has it now
		h.restart()
		if _, err := h.render("home", ""); err != nil {
			t.Fatal(err)
		}
		p = reg.SnapshotExact("health")
		rt := h.manager.extensions.runtimeAt("health")
		rt.recallNotBefore, rt.recordUpdatedAt = p.Record.InstalledAt, p.Record.UpdatedAt
	}
	run()
	space, _, err := h.database.ExtensionStorageSpaceID(ctx, row.StorageKey(), row.InstalledAt)
	if err != nil {
		t.Fatal(err)
	}
	target := claimtest.Target(p, contract)
	target.SpaceID = modapi.StorageSpaceID(space)
	h.manager.opts.ClaimedModule = &testClaimedPolicy{contract: contract, ownership: modapi.ModuleOwnership{State: modapi.ModuleOwnershipClaimed, Epoch: 3,
		Target: target, Evidence: modapi.PackageEvidence{PackageDigest: row.PackageDigest}}}
	module := func(set moduleswitch.Set) { h.manager.moduleSwitch.Store(&set) }
	write := func(action string) bool { // whether the archive's switch was stored
		view, before := &wire.View{}, h.highSeq("archive_settings")
		if view, err = h.render("home", `{"page":"archive"}`); err == nil {
			_, err = h.action("home", view.State, action, nil)
		}
		return err == nil && h.highSeq("archive_settings") > before
	}
	press := func(id string, request wire.QuickRequest) (*wire.QuickResult, error) {
		quick := withPrincipal(ctx, principal{ID: "watch-1", Hub: "hub-1", Role: roleAnswer})
		answer, err := h.manager.shortcutCall(quick, "health", id, wire.ShortcutRequest{Quick: &request})
		return answer.Quick, err
	}

	module(moduleswitch.Off("health"))
	if write("settings.enable") {
		t.Fatal("Health wrote while its own switch is off")
	}
	module(moduleswitch.Set{})
	if !write("settings.enable") {
		t.Fatalf("everything on: %v", err)
	}
	if !h.manager.moduleCallAllowed(ctx, p, false) || h.manager.moduleCallAllowed(ctx, p, true) {
		t.Fatal("a call that is not the running program's must be refused, and only that")
	}
	if err := reg.SetContribution(ctx, "health", "shortcuts", "water_today", false, "test"); err != nil {
		t.Fatal(err)
	}
	run()
	if _, err := press("water_today", wire.QuickRequest{Mode: wire.QuickModeSnapshot}); !errors.Is(err, errNoShortcut) {
		t.Fatalf("the feature that is off answered: %v", err)
	}
	drink := wire.QuickRequest{Mode: wire.QuickModePrepare, OperationID: "operation-drink", Input: &wire.QuickInput{OptionID: "cup"}}
	ready, err := press("water_drink", drink)
	if err == nil {
		_, err = press("water_drink", wire.QuickRequest{Mode: wire.QuickModeExecute, OperationID: drink.OperationID, Ticket: ready.Ticket.Token})
	}
	if err != nil || h.recordCount("entries") != 1 {
		t.Fatalf("water_drink stopped with water_today: %v", err)
	}
	if !write("settings.disable") {
		t.Fatalf("the archive stopped with water_today: %v", err)
	}
	if err := reg.SetContribution(ctx, "health", "shortcuts", "water_today", true, "test"); err != nil {
		t.Fatal(err)
	}
	run()
	if _, err := press("water_today", wire.QuickRequest{Mode: wire.QuickModeSnapshot}); err != nil {
		t.Fatalf("water_today after it is switched on again: %v", err)
	}

	for _, feature := range contract.RequiredContributions { // all eight: the program is told that nothing is on
		point, item, _ := strings.Cut(feature, "/")
		if err := reg.SetContribution(ctx, "health", point, item, false, "test"); err != nil {
			t.Fatal(err)
		}
	}
	run()
	for _, older := range [][3]string{{"intake/ui", `{}`, "503"}, {"tell", `{"client_id":"client-all-off","text":"hello"}`, "503"},
		{"water/reminder", `{"reminder":"r-1","action":"drink"}`, "503"}, {"water/reminder", `{"reminder":"r-1","action":"log","amount":"200"}`, "503"},
		{"water/reminder", `{"reminder":"r-1","action":"snooze"}`, "503"}, {"intake", "", "200"}} {
		method := http.MethodPost
		if older[1] == "" {
			method = http.MethodGet
		}
		req, err := http.NewRequestWithContext(ctx, method, "http://health.invalid/__health_compat/v1/assistant/health/"+older[0], strings.NewReader(older[1]))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Persona-Health-Compat", "1")
		answer, err := h.proc.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(answer.Body)
		_ = answer.Body.Close()
		if fmt.Sprint(answer.StatusCode) != older[2] || older[2] == "503" && !strings.Contains(string(body), `"unavailable"`) {
			t.Errorf("everything off: %s %s = %d %s", older[0], older[1], answer.StatusCode, body)
		}
	}
	if !write("settings.enable") {
		t.Fatalf("the archive stopped with everything off: %v", err)
	}
}

// A real on-startup program must see the selected space on its first run.
func TestCapturesReconnectOnInstallPostgres(t *testing.T) {
	ctx, store, m := t.Context(), isolatedExtensionStore(t), newTestManager(t)
	m.store, m.opts.Store = store, store
	m.build.Number = 202612310000
	startTestExtensions(t, m)
	dir := t.TempDir()
	build := exec.CommandContext(ctx, "go", "build", "-o", filepath.Join(dir, "bin", "captures-"+extension.Platform()), ".")
	build.Dir, build.Env = "../../../extensions/captures", append(os.Environ(), "GOWORK=off", "GOPROXY=off")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build captures: %v %s", err, out)
	}
	raw, err := os.ReadFile(filepath.Join(build.Dir, extension.ManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := extension.PackagedManifest(raw, false)
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(dir, extension.ManifestFile), string(manifest))
	installForTest(t, m, dir)
	h := &recordConsumerHarness{t: t, database: store, id: "captures", proc: m.extensions.get("captures").proc}
	save := func(op string) {
		t.Helper()
		if _, err := h.action("inbox", `{"operation":"`+op+`"}`, "save", map[string]string{"note": op}); err != nil {
			t.Fatal(err)
		}
	}
	save("first-capture-before-reinstall")
	reg := m.extensions.reg
	if err := reg.Uninstall(ctx, h.id, true, "test"); err != nil {
		t.Fatal(err)
	}
	retry := previewJob{kind: opInstall, id: h.id, run: func(ctx context.Context) (*extension.Preview, error) {
		return reg.Preview(ctx, "dir:"+dir, "")
	}}
	if op, _, err := m.launch(ctx, retry, &extOp{}, false); !errors.Is(err, extension.ErrStorageChoiceRequired) || op.v.ErrorCode != "storage_choice_required" || op.v.Retryable {
		t.Fatal("retry did not direct the owner to the admin console", err)
	}
	admin := adminRoutes(m)
	code, pv := adminCall(t, admin, "POST", "/api/v1/admin/extensions/preview", `{"source":"dir:`+dir+`"}`)
	if code != 200 {
		t.Fatal(code, pv)
	}
	const install = "/api/v1/admin/extensions/install"
	legacy := fmt.Sprintf(`{"preview_id":%q,"permissions_digest":%q}`, pv["preview_id"], pv["permissions_digest"])
	if code, reply := adminCall(t, admin, "POST", install, legacy); code != 409 || reply["code"] != "storage_choice_required" || reg.SnapshotExact(h.id) != nil {
		t.Fatalf("missing decision: %d %v", code, reply["code"])
	}
	offer, _ := pv["reconnect"].(map[string]any)
	items, _ := offer["items"].([]any)
	if len(items) != 1 || offer["empty_request_id"] == nil {
		t.Fatal("missing owner choices", offer)
	}
	item := items[0].(map[string]any)
	consent := fmt.Sprintf(`{"permissions_digest":%q,"storage_confirmation":{"preview_id":%q,"choices":{%q:%q}}}`,
		pv["permissions_digest"], pv["preview_id"], pv["preview_id"], item["request_id"])
	if code, _ := call(t, admin, "POST", "/api/v1/extensions/-/install", deviceToken("ordinary", roleFull), consent); code != 403 {
		t.Fatalf("ordinary install accepted a private confirmation: %d", code)
	}
	if code, out := adminCall(t, admin, "POST", install, consent); code != 200 {
		t.Fatal(code, out)
	}
	h.proc = m.extensions.get(h.id).proc
	view, err := h.render("inbox", "")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(view)
	if !strings.Contains(string(body), "1 waiting") || h.recordCount("captures") != 1 {
		t.Fatalf("empty first render: %s", body)
	}
	save("another-capture-after-reinstall")
	if h.recordCount("captures") != 2 {
		t.Fatal("new capture did not join old capture")
	}
	if code, _ := adminCall(t, admin, "POST", install, consent); code == 200 || h.recordCount("captures") != 2 {
		t.Fatal("consumed preview ran again")
	}

	// Simulate an older client that reinstalled before this feature shipped.
	if err := reg.Uninstall(ctx, h.id, true, "test"); err != nil {
		t.Fatal(err)
	}
	code, pv = adminCall(t, admin, "POST", "/api/v1/admin/extensions/preview", `{"source":"dir:`+dir+`"}`)
	if code != 200 {
		t.Fatal(code)
	}
	empty := pv["reconnect"].(map[string]any)["empty_request_id"]
	blank := fmt.Sprintf(`{"permissions_digest":%q,"storage_confirmation":{"preview_id":%q,"choices":{%q:%q}}}`,
		pv["permissions_digest"], pv["preview_id"], pv["preview_id"], empty)
	code, detail := adminCall(t, admin, "POST", install, blank)
	if code != 200 || detail["reconnect"] == nil {
		t.Fatal("missing detail", code, detail["code"])
	}
	item = detail["reconnect"].(map[string]any)["items"].([]any)[0].(map[string]any)
	const reconnect = "/api/v1/admin/extensions/captures/reconnect"
	if code, _ := adminCall(t, admin, "POST", reconnect, fmt.Sprintf(`{"source":%q,"request_id":"stale"}`, item["source"])); code != 409 {
		t.Fatal("accepted stale review", code)
	}
	for range 2 {
		code, reply := adminCall(t, admin, "POST", reconnect, fmt.Sprintf(`{"source":%q,"request_id":%q}`, item["source"], item["request_id"]))
		if code != 200 || h.recordCount("captures") != 2 {
			t.Fatal("detail or replay failed", code, reply["code"])
		}
	}
}
