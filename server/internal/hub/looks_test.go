package hub

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
)

func exampleLooksDir(t *testing.T) string {
	t.Helper()
	to := t.TempDir()
	if err := os.CopyFS(to, os.DirFS(filepath.Join("..", "..", "..", "schema", "extension", "examples", "example-looks"))); err != nil {
		t.Fatal(err)
	}
	return to
}

func lookByID(t *testing.T, out map[string]any, id string) map[string]any {
	t.Helper()
	for _, l := range out["looks"].([]any) {
		if m := l.(map[string]any); m["id"] == compat.LegacyLook(id) {
			return m
		}
	}
	return nil
}

func customLooksDir() string { return filepath.Join("..", "..", "..", "extensions", "custom-looks") }

func lookReport(t *testing.T, dir string, ids ...string) []extwire.LookPackage {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, extension.ManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	m, err := extension.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	var out []extwire.LookPackage
	for _, l := range m.Looks() {
		if len(ids) > 0 && !slices.Contains(ids, l.ID) {
			continue
		}
		files, err := extension.ReadLookPackageFiles(l, dir)
		if err != nil {
			t.Fatal(err)
		}
		item, _ := json.Marshal(l)
		out = append(out, extwire.LookPackage{Extension: m.ID, ExtensionName: m.Name, Version: m.Version, Item: item, Files: files})
	}
	return out
}

// reportLooks is the manager's report of the extensions' looks as the hub takes it (extensions.report).
func reportLooks(h *Hub, looks []extwire.LookPackage) {
	r := extwire.Report{Looks: looks}
	var was extwire.Report
	if old := h.ext.report.Swap(&r); old != nil {
		was = *old
	}
	h.looksReported(was, r)
}

// The extensions' looks the manager reports: listed with the built-in ones, served as persona packages (only the
// files they name), chosen for every device, the default again when no longer reported (switched off), for good when
// removed (extmgr TestExtensionLooksReported has the manager's side).
func TestExtensionLooks(t *testing.T) {
	h := newTestHub(t)
	h.store = &settingsStore{vals: map[string][]byte{}}
	mux := h.routes()
	master := h.cfg.Token
	app := appClient(h)

	_, out := call(t, mux, "GET", "/api/v1/looks", master, "")
	if len(out["looks"].([]any)) != 1 || lookByID(t, out, "persona")["source"] != "builtin" || lookByID(t, out, "persona")["app_icon"] != "persona" {
		t.Fatalf("before: the built-in look only: %v", out)
	}
	if lookByID(t, out, "persona")["name"] != "团子" {
		t.Fatalf("Mochi must retain its identity: %v", out)
	}
	if cur := out["current"].(map[string]any); cur["id"] != nil || cur["effective"] != "persona" {
		t.Fatalf("never chosen: %v", cur)
	}

	dir := exampleLooksDir(t)
	both := lookReport(t, dir)
	reportLooks(h, both)
	if n := broadcasts(app, "personas"); n == 0 {
		t.Fatal("reported: the apps are not told the list changed")
	}

	_, out = call(t, mux, "GET", "/api/v1/looks", master, "")
	aurora := lookByID(t, out, "aurora")
	if aurora == nil || aurora["source"] != "extension" || aurora["extension"] != "example-looks" || aurora["app_icon"] != "persona" ||
		aurora["names"].(map[string]any)["en"] != "Aurora" || aurora["rev"] == "" {
		t.Fatalf("%v", aurora)
	}
	if p := lookByID(t, out, "pebble"); p == nil || p["app_icon"] != "persona" {
		t.Fatalf("%v", p)
	}
	var m struct {
		Format int    `json:"format"`
		ID     string `json:"id"`
		Avatar struct {
			SVG  string            `json:"svg"`
			Dark map[string]any    `json:"dark"`
			Size map[string]string `json:"sizes"`
		} `json:"avatar"`
		Dot struct {
			States map[string]struct{ File string } `json:"states"`
		} `json:"dot"`
		Source map[string]string `json:"source"`
	}
	raw, _ := json.Marshal(lookByID(t, out, "pebble")["manifest"])
	if err := json.Unmarshal(raw, &m); err != nil || m.Format != 1 || m.Dot.States["idle"].File != "looks/pebble/avatar-256.png" || m.Source["extension"] != "example-looks" {
		t.Fatalf("pebble without a dot gets its avatar as idle: %s", raw)
	}

	// The old list has them too: apps that know only packages show them.
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ids := []string{}
	for _, p := range getPersonas(t, srv, master) {
		ids = append(ids, p.ID)
	}
	if strings.Join(ids, ",") != "aurora,pebble" {
		t.Fatalf("%v", ids)
	}
	code, body := getPersonaFile(t, srv, master, "aurora/looks/aurora/avatar.svg")
	if code != 200 || strings.Contains(body, "script") || !strings.Contains(body, "<svg") {
		t.Fatalf("%d %s", code, body)
	}
	req, _ := http.NewRequest("GET", srv.URL+"/api/v1/personas/aurora/looks/aurora/avatar.svg?rev="+aurora["rev"].(string), nil)
	req.Header = http.Header{"Authorization": {"Bearer " + master}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "default-src 'none'") || !strings.Contains(resp.Header.Get("Cache-Control"), "immutable") {
		t.Fatalf("%v", resp.Header)
	}
	if code, _ := getPersonaFile(t, srv, master, "aurora/persona-extension.json"); code != 404 {
		t.Fatalf("the manifest: %d", code)
	}
	if code, _ := getPersonaFile(t, srv, master, "aurora/persona.json"); code != 200 {
		t.Fatalf("its made persona.json: %d", code)
	}

	// Chosen: stored, every app told.
	if code, out := call(t, mux, "PUT", "/api/v1/looks/current", master, `{"id": "nope"}`); code != 404 {
		t.Fatalf("%d %v", code, out)
	}
	code, cur := call(t, mux, "PUT", "/api/v1/looks/current", master, `{"id": "aurora"}`)
	if code != 200 || cur["id"] != "aurora" || cur["effective"] != "aurora" || cur["updated_at"] == nil {
		t.Fatalf("%d %v", code, cur)
	}
	if n := broadcasts(app, "look"); n != 1 {
		t.Fatalf("%d look broadcasts", n)
	}
	// A device moving its old choice up does not overwrite one already on the hub.
	if _, cur := call(t, mux, "PUT", "/api/v1/looks/current", master, `{"id": "persona", "if_unset": true}`); cur["id"] != "aurora" {
		t.Fatalf("%v", cur)
	}
	if n := broadcasts(app, "look"); n != 0 {
		t.Fatal("nothing changed: no broadcast")
	}

	// Switched off: the choice stays, the default shows; on again, back.
	reportLooks(h, lookReport(t, dir, "pebble"))
	_, out = call(t, mux, "GET", "/api/v1/looks", master, "")
	if c := out["current"].(map[string]any); c["id"] != "aurora" || c["effective"] != "persona" || lookByID(t, out, "aurora") != nil {
		t.Fatalf("%v", out)
	}
	reportLooks(h, both)
	_, out = call(t, mux, "GET", "/api/v1/looks", master, "")
	if c := out["current"].(map[string]any); c["effective"] != "aurora" {
		t.Fatalf("%v", c)
	}

	// Removed: back to the default for good.
	_ = broadcasts(app, "look")
	reportLooks(h, nil)
	h.looksGone(context.Background(), []string{"aurora", "pebble"}) // extensions.looks_gone
	_, out = call(t, mux, "GET", "/api/v1/looks", master, "")
	if c := out["current"].(map[string]any); c["id"] != "persona" || c["effective"] != "persona" || len(out["looks"].([]any)) != 1 {
		t.Fatalf("%v", out)
	}
	if n := broadcasts(app, "look"); n != 1 {
		t.Fatalf("%d look broadcasts after the removal", n)
	}
}

func lookRefsAndBundles(t *testing.T, dir string, ids ...string) ([]extwire.LookRef, map[string]extwire.LookBundle) {
	t.Helper()
	pkgs := lookReport(t, dir, ids...)
	refs := make([]extwire.LookRef, 0, len(pkgs))
	bundles := make(map[string]extwire.LookBundle, len(pkgs))
	for _, lp := range pkgs {
		var l extension.LookItem
		if err := json.Unmarshal(lp.Item, &l); err != nil {
			t.Fatal(err)
		}
		digest := extension.LookPackageDigest(lp.Files)
		refs = append(refs, extwire.LookRef{Extension: lp.Extension, ExtensionName: lp.ExtensionName, Version: lp.Version, Item: lp.Item, Digest: digest, Tiered: lp.Files["persona.json"] != nil})
		bundles[lp.Extension+"/"+l.ID] = extwire.LookBundle{Extension: lp.Extension, ExtensionName: lp.ExtensionName, Version: lp.Version, Item: lp.Item, Digest: digest, Files: lp.Files}
	}
	return refs, bundles
}

func reportLookRefs(h *Hub, refs []extwire.LookRef) {
	r := extwire.Report{LookRefs: refs}
	var was extwire.Report
	if old := h.ext.report.Swap(&r); old != nil {
		was = *old
	}
	h.looksReported(was, r)
}

func TestHubHelloAdvertisesLookBundles(t *testing.T) {
	h := newTestHub(t)
	hl := assistantLink{h: h}.helloBase()
	if !hl.LookBundles {
		t.Fatal("helloBase().LookBundles = false, want true")
	}
	raw, err := json.Marshal(hl)
	if err != nil || !strings.Contains(string(raw), `"look_bundles":true`) {
		t.Fatalf("serialized Hello missing look_bundles:true: %s (%v)", raw, err)
	}
}

func TestExtensionLookRefsOnDemandPullAndDigestCache(t *testing.T) {
	h := newTestHub(t)
	h.store = &settingsStore{vals: map[string][]byte{}}
	app := appClient(h)
	refs, bundles := lookRefsAndBundles(t, exampleLooksDir(t))

	var mu sync.Mutex
	fetches := map[string]int{}
	current := map[string]extwire.LookBundle{}
	for k, b := range bundles {
		current[k] = b
	}
	extTokensOf(t, h).on(extwire.HubLookBundle, func(raw json.RawMessage) (any, error) {
		var p struct{ Extension, ID string }
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		key := p.Extension + "/" + p.ID
		mu.Lock()
		fetches[key]++
		b := current[key]
		mu.Unlock()
		return b, nil
	})

	reportLookRefs(h, refs)
	if n := broadcasts(app, "personas"); n != 1 {
		t.Fatalf("expected 1 personas broadcast on LookRefs report, got %d", n)
	}
	mux := h.routes()
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Single-look fetch pulls only aurora, not pebble.
	if code, body := getPersonaFile(t, srv, h.cfg.Token, "aurora/looks/aurora/avatar.svg"); code != 200 || !strings.Contains(body, "<svg") {
		t.Fatalf("GET aurora svg: %d %q", code, body)
	}
	mu.Lock()
	if fetches["example-looks/aurora"] != 1 || fetches["example-looks/pebble"] != 0 {
		t.Fatalf("single-look fetch counts: %v", fetches)
	}
	mu.Unlock()

	// Listing looks/personas reuses cached aurora and pulls pebble once; repeat reads incur zero RPCs.
	_, out := call(t, mux, "GET", "/api/v1/looks", h.cfg.Token, "")
	if lookByID(t, out, "aurora") == nil || lookByID(t, out, "pebble") == nil || len(getPersonas(t, srv, h.cfg.Token)) != 2 {
		t.Fatalf("looks/personas mismatch: %v", out)
	}
	if code, _ := getPersonaFile(t, srv, h.cfg.Token, "aurora/looks/aurora/avatar.svg"); code != 200 {
		t.Fatalf("cached aurora read: %d", code)
	}
	mu.Lock()
	if fetches["example-looks/aurora"] != 1 || fetches["example-looks/pebble"] != 1 {
		t.Fatalf("after cache reuse: %v", fetches)
	}
	mu.Unlock()

	// Digest change invalidates cache, broadcasts personas, and pulls the updated bundle.
	bAurora := bundles["example-looks/aurora"]
	updatedFiles := make(map[string][]byte, len(bAurora.Files))
	for k, v := range bAurora.Files {
		updatedFiles[k] = v
	}
	updatedFiles["looks/aurora/avatar.svg"] = []byte(strings.Replace(string(updatedFiles["looks/aurora/avatar.svg"]), "</svg>", `<circle cx="2" cy="2" r="2"/></svg>`, 1))
	newDigest := extension.LookPackageDigest(updatedFiles)
	bAurora.Files, bAurora.Digest = updatedFiles, newDigest
	mu.Lock()
	current["example-looks/aurora"] = bAurora
	mu.Unlock()
	updatedRefs := append([]extwire.LookRef(nil), refs...)
	for i := range updatedRefs {
		if strings.Contains(string(updatedRefs[i].Item), `"aurora"`) {
			updatedRefs[i].Digest = newDigest
		}
	}
	reportLookRefs(h, updatedRefs)
	if n := broadcasts(app, "personas"); n != 1 {
		t.Fatalf("expected personas broadcast on digest change, got %d", n)
	}
	if code, body := getPersonaFile(t, srv, h.cfg.Token, "aurora/looks/aurora/avatar.svg"); code != 200 || !strings.Contains(body, `<circle cx="2" cy="2" r="2"`) {
		t.Fatalf("updated aurora svg: %d %q", code, body)
	}
	mu.Lock()
	if fetches["example-looks/aurora"] != 2 || fetches["example-looks/pebble"] != 1 {
		t.Fatalf("after digest update: %v", fetches)
	}
	mu.Unlock()

	// Digest mismatch is rejected and not served.
	badRefs := append([]extwire.LookRef(nil), updatedRefs...)
	for i := range badRefs {
		if strings.Contains(string(badRefs[i].Item), `"aurora"`) {
			badRefs[i].Digest = strings.Repeat("0", 64)
		}
	}
	reportLookRefs(h, badRefs)
	if code, _ := getPersonaFile(t, srv, h.cfg.Token, "aurora/looks/aurora/avatar.svg"); code != 404 {
		t.Fatalf("digest mismatch should not serve aurora, got HTTP %d", code)
	}
}

func TestExtensionLookRefsTieredAndLightweightPersistence(t *testing.T) {
	ctx := context.Background()
	store := &settingsStore{vals: map[string][]byte{}}
	h := newTestHub(t)
	h.store = store
	board := newTestBoard(t)
	h.tiers.http, h.cfg.Personas.GitHubLogin = board.srv.Client(), "me"
	wake := make(chan struct{}, 1)
	h.tiers.wake = wake

	// 1. Tiered LookRef wakes personaTiersLoop without eager bundle pull, then serves tiers + pet on demand.
	refs, bundles := lookRefsAndBundles(t, customLooksDir(), "nwverse")
	b := bundles["custom-looks/nwverse"]
	b.Files["persona.json"] = []byte(strings.Replace(string(b.Files["persona.json"]), "https://nwverse.github.io/contribution/data/board.json", board.url(), 1))
	b.Digest = extension.LookPackageDigest(b.Files)
	refs[0].Digest = b.Digest
	var calls atomic.Int32
	extTokensOf(t, h).on(extwire.HubLookBundle, func(json.RawMessage) (any, error) { calls.Add(1); return b, nil })

	rRef := extwire.Report{LookRefs: refs}
	before := h.extReport()
	h.keepExtReport(assistantwire.AssistantID, &rRef)
	h.looksReported(before, h.extReport())
	h.queueExtReportSave(rRef)
	select {
	case <-wake:
	default:
		t.Fatal("tiered LookRef did not wake personaTiersLoop")
	}
	if calls.Load() != 0 {
		t.Fatalf("looksReported pulled bundle eagerly (%d calls)", calls.Load())
	}
	board.set(`{"login":"me","level":4,"newbie":{"status":"passed"}}`)
	h.refreshPersonaTiers(ctx)
	srv := httptest.NewServer(h.routes())
	defer srv.Close()
	if tier, _ := shownTier(t, srv, h.cfg.Token, "nwverse"); tier != "宇宙奶蛙" {
		t.Fatalf("level 4 tier = %q, want 宇宙奶蛙", tier)
	}
	if code, body := getPersonaFile(t, srv, h.cfg.Token, "nwverse/pet/pet.json"); code != 200 || !strings.Contains(body, `"clips"`) || calls.Load() != 1 {
		t.Fatalf("tiered pet.json: %d calls=%d", code, calls.Load())
	}
	eventually(t, 3*time.Second, "LookRefs persisted", func() bool { store.mu.Lock(); defer store.mu.Unlock(); return len(store.vals[extReportKey]) > 0 })
	store.mu.Lock()
	refBytes := len(store.vals[extReportKey])
	store.mu.Unlock()
	if refBytes >= 16<<10 {
		t.Fatalf("persisted LookRefs report too large: %d bytes", refBytes)
	}

	// Reload across Hub restart.
	h2 := newTestHub(t)
	h2.store = store
	h2.loadExtReport(ctx)
	extTokensOf(t, h2).on(extwire.HubLookBundle, func(json.RawMessage) (any, error) { return b, nil })
	srv2 := httptest.NewServer(h2.routes())
	defer srv2.Close()
	if code, _ := getPersonaFile(t, srv2, h2.cfg.Token, "nwverse/pet/pet.json"); code != 200 {
		t.Fatalf("reloaded LookRefs pet.json: %d", code)
	}

	// 2. Old manager sending legacy inline Looks: served in memory, inline Files stripped in Postgres settings.
	legacyStore := &settingsStore{vals: map[string][]byte{}}
	hLegacy := newTestHub(t)
	hLegacy.store = legacyStore
	inlineLooks := lookReport(t, exampleLooksDir(t))
	rLegacy := extwire.Report{Looks: inlineLooks}
	hLegacy.keepExtReport(assistantwire.AssistantID, &rLegacy)
	hLegacy.queueExtReportSave(rLegacy)
	eventually(t, 3*time.Second, "legacy report persisted", func() bool {
		legacyStore.mu.Lock()
		defer legacyStore.mu.Unlock()
		return len(legacyStore.vals[extReportKey]) > 0
	})
	_, out := call(t, hLegacy.routes(), "GET", "/api/v1/looks", hLegacy.cfg.Token, "")
	if lookByID(t, out, "aurora") == nil || lookByID(t, out, "pebble") == nil {
		t.Fatalf("new hub failed to serve legacy inline looks: %v", out)
	}
	var persisted extwire.Report
	if ok, err := legacyStore.Setting(ctx, extReportKey, &persisted); err != nil || !ok || len(persisted.Looks) != len(inlineLooks) {
		t.Fatalf("load persisted legacy report: ok=%v err=%v len=%d", ok, err, len(persisted.Looks))
	}
	for _, lp := range persisted.Looks {
		if len(lp.Files) != 0 {
			t.Fatalf("persisted hub.extensions_report still contains %d inline files", len(lp.Files))
		}
	}
	legacyStore.mu.Lock()
	legacyBytes := len(legacyStore.vals[extReportKey])
	legacyStore.mu.Unlock()
	if legacyBytes >= 8<<10 {
		t.Fatalf("persisted legacy report too large: %d bytes", legacyBytes)
	}
}
