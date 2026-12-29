package extmgr

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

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

// The example extension's looks go to the hub in the report with the files they name (SVGs cleaned, nothing else of
// the package); a look switched off or removed leaves it.
func TestExtensionLooksReported(t *testing.T) {
	h, _ := extensionTestHub(t)
	mux := h.routes()
	master := h.cfg.Token
	dir := exampleLooksDir(t)
	_ = os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("not a look's"), 0o644)
	name := filepath.Join("looks", "aurora", "avatar.svg")
	source := filepath.Join(dir, name)
	svg, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	scripted := []byte(strings.Replace(string(svg), "<title>", `<script>void 0</script><title>`, 1))
	if err := os.WriteFile(source, scripted, 0o644); err != nil {
		t.Fatal(err)
	}
	code, out := call(t, mux, "POST", "/api/v1/extensions/-/preview", master, `{"source": "dir:`+dir+`"}`)
	msg, _ := out["error"].(string)
	if code != 400 || !strings.Contains(msg, "avatar.svg") {
		t.Fatalf("scripted avatar was accepted: %d %v", code, out)
	}
	if err := os.WriteFile(source, svg, 0o644); err != nil {
		t.Fatal(err)
	}
	installForTest(t, h, dir)
	// An already installed package can still contain older or locally changed artwork.
	installed := h.extensions.reg.Snapshot("example-looks")
	if err := os.WriteFile(filepath.Join(installed.Dir, name), scripted, 0o644); err != nil {
		t.Fatal(err)
	}
	looks := map[string]map[string][]byte{}
	for _, lp := range h.report().Looks {
		if lp.Extension != "example-looks" || lp.ExtensionName == "" || lp.Version == "" {
			t.Fatalf("%+v", lp)
		}
		var id struct{ ID string }
		_ = jsonUnmarshal(lp.Item, &id)
		looks[id.ID] = lp.Files
	}
	if len(looks) != 2 || looks["aurora"] == nil || looks["pebble"] == nil {
		t.Fatalf("looks %v", looks)
	}
	for name, b := range looks["aurora"] {
		if strings.Contains(name, "secret") || strings.HasSuffix(name, ".svg") && strings.Contains(string(b), "script") {
			t.Fatalf("aurora's %s: %s", name, b)
		}
	}
	if code, out := call(t, mux, "PUT", "/api/v1/extensions/example-looks/-/contributions/looks/aurora", master, `{"enabled": false}`); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	for _, lp := range h.report().Looks {
		if strings.Contains(string(lp.Item), `"aurora"`) {
			t.Fatal("switched off, still reported")
		}
	}
	if code, out := call(t, mux, "DELETE", "/api/v1/extensions/example-looks/-/", master, ""); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	if n := len(h.report().Looks); n != 0 {
		t.Fatalf("removed: %d looks reported", n)
	}
}

// An extension's look may not take a built-in look's id, nor one built into personad; one with a bad picture does not
// install.
func TestExtensionLooksRefused(t *testing.T) {
	h, _ := extensionTestHub(t)
	mux := h.routes()
	for name, edit := range map[string]func(dir string){
		"a built-in id": func(dir string) {
			b, _ := os.ReadFile(filepath.Join(dir, "persona-extension.json"))
			_ = os.WriteFile(filepath.Join(dir, "persona-extension.json"), []byte(strings.Replace(string(b), `"id": "pebble"`, `"id": "persona"`, 1)), 0o644)
		},
		"a picture that is not a PNG": func(dir string) {
			_ = os.WriteFile(filepath.Join(dir, "looks", "pebble", "avatar-256.png"), []byte("gif"), 0o644)
		},
		"a missing picture": func(dir string) { _ = os.Remove(filepath.Join(dir, "looks", "aurora", "working.png")) },
	} {
		dir := exampleLooksDir(t)
		edit(dir)
		code, out := call(t, mux, "POST", "/api/v1/extensions/-/preview", h.cfg.Token, `{"source": "dir:`+dir+`"}`)
		if code == 200 {
			code, out = call(t, mux, "POST", "/api/v1/extensions/-/install", h.cfg.Token,
				`{"preview_id": "`+out["preview_id"].(string)+`", "permissions_digest": "`+out["permissions_digest"].(string)+`"}`)
		}
		if code == 200 {
			t.Errorf("%s: installed (%v)", name, out)
		}
	}
}

func TestCustomLooksReportsMilkFrogTiersAndPet(t *testing.T) {
	h, _ := extensionTestHub(t)
	installForTest(t, h, filepath.Join("..", "..", "..", "extensions", "custom-looks"))
	var found map[string][]byte
	for _, lp := range h.report().Looks {
		var id struct{ ID string }
		_ = jsonUnmarshal(lp.Item, &id)
		if lp.Extension == "custom-looks" && id.ID == "nwverse" {
			found = lp.Files
		}
	}
	for _, want := range []string{"persona.json", "tiers/cosmic/persona.json", "pet/pet.json", "pet/idle.png"} {
		if found == nil || len(found[want]) == 0 {
			t.Fatalf("custom-looks nwverse missing %s", want)
		}
	}
}

// When the hub negotiates assistantwire.Hello.LookBundles, extmgr omits inline file bytes and reports lightweight
// LookRefs (metadata + SHA-256 digest + tiered marker) while serving full validated bundles on demand over
// HubLookBundle. Older hubs without LookBundles continue receiving legacy inline Report.Looks.
func TestExtensionLooksLookRefNegotiationAndBundlePull(t *testing.T) {
	h, _ := extensionTestHub(t)
	mux := h.routes()
	master := h.cfg.Token

	dir := exampleLooksDir(t)
	installForTest(t, h, dir)
	installForTest(t, h, filepath.Join("..", "..", "..", "extensions", "custom-looks"))

	// 1. Old hub (Hello omits look_bundles): legacy inline Looks are reported, LookRefs empty.
	h.Hello(json.RawMessage(`{"owner":"owner"}`))
	legacyReport := h.report()
	if len(legacyReport.Looks) == 0 || len(legacyReport.LookRefs) != 0 {
		t.Fatalf("old hub report: looks=%d look_refs=%d, want inline looks only", len(legacyReport.Looks), len(legacyReport.LookRefs))
	}

	// 2. New hub (Hello advertises look_bundles: true): lightweight LookRefs only, no inline file bytes.
	h.Hello(json.RawMessage(`{"owner":"owner","look_bundles":true}`))
	refReport := h.report()
	if len(refReport.Looks) != 0 {
		t.Fatalf("new hub report still carried %d inline Looks", len(refReport.Looks))
	}
	if len(refReport.LookRefs) != 9 { // 2 from example-looks + 7 from custom-looks
		t.Fatalf("new hub report carried %d LookRefs, want 9", len(refReport.LookRefs))
	}
	rawReport, err := json.Marshal(refReport)
	if err != nil {
		t.Fatal(err)
	}
	if len(rawReport) >= 64<<10 {
		t.Fatalf("LookRefs report unexpectedly large: %d bytes (want < 64 KiB)", len(rawReport))
	}

	refsByID := map[string]extwire.LookRef{}
	for _, ref := range refReport.LookRefs {
		var item struct{ ID string }
		_ = jsonUnmarshal(ref.Item, &item)
		if ref.Digest == "" {
			t.Fatalf("LookRef %s/%s missing digest", ref.Extension, item.ID)
		}
		refsByID[item.ID] = ref
	}
	if !refsByID["nwverse"].Tiered {
		t.Fatalf("expected custom-looks nwverse LookRef to mark Tiered=true: %+v", refsByID["nwverse"])
	}
	if refsByID["aurora"].Tiered || refsByID["pebble"].Tiered {
		t.Fatalf("non-tiered look marked Tiered=true: aurora=%v pebble=%v", refsByID["aurora"].Tiered, refsByID["pebble"].Tiered)
	}

	// 3. On-demand HubLookBundle returns validated files matching the reported digest (SVGs cleaned, tiers/pet included).
	installed := h.extensions.reg.Snapshot("example-looks")
	svgPath := filepath.Join(installed.Dir, "looks", "aurora", "avatar.svg")
	origSVG, err := os.ReadFile(svgPath)
	if err != nil {
		t.Fatal(err)
	}
	// Inject a script tag in place; both LookRef digest and HubLookBundle must clean it and agree on the digest.
	scripted := []byte(strings.Replace(string(origSVG), "<title>", `<script>void 0</script><title>`, 1))
	if err := os.WriteFile(svgPath, scripted, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		ext, id    string
		wantFiles  []string
		checkClean bool
	}{
		{"example-looks", "aurora", []string{"looks/aurora/avatar.svg", "looks/aurora/avatar-128.png"}, true},
		{"custom-looks", "nwverse", []string{"persona.json", "tiers/cosmic/persona.json", "pet/pet.json", "pet/idle.png"}, false},
	} {
		params, _ := json.Marshal(map[string]string{"extension": tc.ext, "id": tc.id, "digest": refsByID[tc.id].Digest})
		ans, err := h.hubCall(context.Background(), extwire.HubLookBundle, params)
		if err != nil {
			t.Fatalf("HubLookBundle(%s/%s): %v", tc.ext, tc.id, err)
		}
		bundle, ok := ans.(extwire.LookBundle)
		if !ok {
			t.Fatalf("HubLookBundle(%s/%s): unexpected type %T", tc.ext, tc.id, ans)
		}
		if bundle.Digest != refsByID[tc.id].Digest || bundle.Digest != extension.LookPackageDigest(bundle.Files) {
			t.Fatalf("HubLookBundle(%s/%s): digest %q != ref %q", tc.ext, tc.id, bundle.Digest, refsByID[tc.id].Digest)
		}
		for _, f := range tc.wantFiles {
			if len(bundle.Files[f]) == 0 {
				t.Fatalf("HubLookBundle(%s/%s): missing %s", tc.ext, tc.id, f)
			}
		}
		if tc.checkClean && strings.Contains(string(bundle.Files["looks/aurora/avatar.svg"]), "script") {
			t.Fatalf("HubLookBundle returned unsanitized SVG")
		}
	}

	// 4. Editing a look asset on disk changes its reported LookRef digest.
	edited := []byte(strings.Replace(string(origSVG), "</svg>", `<circle cx="1" cy="1" r="1"/></svg>`, 1))
	if err := os.WriteFile(svgPath, edited, 0o644); err != nil {
		t.Fatal(err)
	}
	var updatedDigest string
	for _, ref := range h.report().LookRefs {
		var item struct{ ID string }
		_ = jsonUnmarshal(ref.Item, &item)
		if item.ID == "aurora" {
			updatedDigest = ref.Digest
		}
	}
	if updatedDigest == "" || updatedDigest == refsByID["aurora"].Digest {
		t.Fatalf("expected aurora digest to change after on-disk edit, still %q", updatedDigest)
	}

	// 5. Disabling a look removes it from LookRefs and causes HubLookBundle to fail.
	if code, out := call(t, mux, "PUT", "/api/v1/extensions/example-looks/-/contributions/looks/aurora", master, `{"enabled": false}`); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	for _, ref := range h.report().LookRefs {
		if strings.Contains(string(ref.Item), `"aurora"`) {
			t.Fatal("disabled look still present in LookRefs")
		}
	}
	if _, err := h.hubCall(context.Background(), extwire.HubLookBundle, json.RawMessage(`{"extension":"example-looks","id":"aurora"}`)); err == nil {
		t.Fatal("HubLookBundle returned a disabled look")
	}
}
