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
	to := t.TempDir()
	if err := os.CopyFS(to, os.DirFS(filepath.Join("..", "..", "..", "schema", "extension", "examples", "example-looks"))); err != nil {
		t.Fatal(err)
	}
	return to
}

func TestExtensionLooksReported(t *testing.T) {
	h, _ := extensionTestHub(t)
	mux, master, dir := h.routes(), h.cfg.Token, exampleLooksDir(t)
	_ = os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("not a look's"), 0o644)
	name := filepath.Join("looks", "aurora", "avatar.svg")
	source := filepath.Join(dir, name)
	svg, _ := os.ReadFile(source)
	scripted := []byte(strings.Replace(string(svg), "<title>", `<script>void 0</script><title>`, 1))
	_ = os.WriteFile(source, scripted, 0o644)
	if code, out := call(t, mux, "POST", "/api/v1/extensions/-/preview", master, `{"source": "dir:`+dir+`"}`); code != 400 || !strings.Contains(out["error"].(string), "avatar.svg") {
		t.Fatalf("scripted avatar accepted: %d %v", code, out)
	}
	_ = os.WriteFile(source, svg, 0o644)
	installForTest(t, h, dir)
	_ = os.WriteFile(filepath.Join(h.extensions.reg.Snapshot("example-looks").Dir, name), scripted, 0o644)
	looks := map[string]map[string][]byte{}
	for _, lp := range h.report().Looks {
		var id struct{ ID string }
		_ = jsonUnmarshal(lp.Item, &id)
		if lp.Extension != "example-looks" || lp.ExtensionName == "" || lp.Version == "" {
			t.Fatalf("%+v", lp)
		}
		looks[id.ID] = lp.Files
	}
	if len(looks) != 2 || looks["aurora"] == nil || looks["pebble"] == nil {
		t.Fatalf("looks %v", looks)
	}
	for k, b := range looks["aurora"] {
		if strings.Contains(k, "secret") || strings.HasSuffix(k, ".svg") && strings.Contains(string(b), "script") {
			t.Fatalf("aurora's %s: %s", k, b)
		}
	}
	if code, _ := call(t, mux, "PUT", "/api/v1/extensions/example-looks/-/contributions/looks/aurora", master, `{"enabled": false}`); code != 200 || len(h.report().Looks) != 1 {
		t.Fatalf("disable: %d looks=%d", code, len(h.report().Looks))
	}
	if code, _ := call(t, mux, "DELETE", "/api/v1/extensions/example-looks/-/", master, ""); code != 200 || len(h.report().Looks) != 0 {
		t.Fatalf("remove: %d remaining=%d", code, len(h.report().Looks))
	}
}

func TestExtensionLooksRefused(t *testing.T) {
	h, _ := extensionTestHub(t)
	mux := h.routes()
	for name, edit := range map[string]func(string){
		"built-in id": func(d string) {
			b, _ := os.ReadFile(filepath.Join(d, "persona-extension.json"))
			_ = os.WriteFile(filepath.Join(d, "persona-extension.json"), []byte(strings.Replace(string(b), `"id": "pebble"`, `"id": "persona"`, 1)), 0o644)
		},
		"not a PNG": func(d string) {
			_ = os.WriteFile(filepath.Join(d, "looks", "pebble", "avatar-256.png"), []byte("gif"), 0o644)
		},
		"missing": func(d string) { _ = os.Remove(filepath.Join(d, "looks", "aurora", "working.png")) },
	} {
		dir := exampleLooksDir(t)
		edit(dir)
		code, out := call(t, mux, "POST", "/api/v1/extensions/-/preview", h.cfg.Token, `{"source": "dir:`+dir+`"}`)
		if code == 200 {
			code, out = call(t, mux, "POST", "/api/v1/extensions/-/install", h.cfg.Token, `{"preview_id": "`+out["preview_id"].(string)+`", "permissions_digest": "`+out["permissions_digest"].(string)+`"}`)
		}
		if code == 200 {
			t.Errorf("%s: installed (%v)", name, out)
		}
	}
}

func TestCustomLooksAndLookRefNegotiation(t *testing.T) {
	h, _ := extensionTestHub(t)
	installForTest(t, h, exampleLooksDir(t))
	installForTest(t, h, filepath.Join("..", "..", "..", "extensions", "custom-looks"))
	h.Hello(json.RawMessage(`{"owner":"owner"}`))
	legacy := h.report()
	var nw map[string][]byte
	for _, lp := range legacy.Looks {
		if lp.Extension == "custom-looks" && strings.Contains(string(lp.Item), `"nwverse"`) {
			nw = lp.Files
		}
	}
	if len(legacy.LookRefs) != 0 || len(nw["persona.json"]) == 0 || len(nw["tiers/cosmic/persona.json"]) == 0 || len(nw["pet/pet.json"]) == 0 || len(nw["pet/idle.png"]) == 0 {
		t.Fatalf("old hub legacy report: looks=%d refs=%d nwFiles=%d", len(legacy.Looks), len(legacy.LookRefs), len(nw))
	}
	h.Hello(json.RawMessage(`{"owner":"owner","look_bundles":true}`))
	refReport := h.report()
	if raw, _ := json.Marshal(refReport); len(refReport.Looks) != 0 || len(refReport.LookRefs) != 9 || len(raw) >= 64<<10 {
		t.Fatalf("new hub report: looks=%d refs=%d bytes=%d", len(refReport.Looks), len(refReport.LookRefs), len(raw))
	}
	refs := map[string]extwire.LookRef{}
	for _, ref := range refReport.LookRefs {
		var item struct{ ID string }
		_ = jsonUnmarshal(ref.Item, &item)
		refs[item.ID] = ref
	}
	if !refs["nwverse"].Tiered || refs["aurora"].Tiered {
		t.Fatalf("Tiered flags: nwverse=%v aurora=%v", refs["nwverse"].Tiered, refs["aurora"].Tiered)
	}
	params, _ := json.Marshal(map[string]string{"extension": "custom-looks", "id": "nwverse", "digest": refs["nwverse"].Digest})
	if ans, err := h.hubCall(context.Background(), extwire.HubLookBundle, params); err != nil {
		t.Fatalf("HubLookBundle: %v", err)
	} else if b, ok := ans.(extwire.LookBundle); !ok || b.Digest != refs["nwverse"].Digest || b.Digest != extension.LookPackageDigest(b.Files) || len(b.Files["pet/idle.png"]) == 0 {
		t.Fatalf("HubLookBundle mismatch: %+v", ans)
	}
	call(t, h.routes(), "PUT", "/api/v1/extensions/example-looks/-/contributions/looks/aurora", h.cfg.Token, `{"enabled": false}`)
	if _, err := h.hubCall(context.Background(), extwire.HubLookBundle, json.RawMessage(`{"extension":"example-looks","id":"aurora"}`)); err == nil {
		t.Fatal("HubLookBundle returned disabled look")
	}
}
