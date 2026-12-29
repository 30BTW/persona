package extension

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extwire"
)

func examplePackage() string {
	return filepath.Join("..", "..", "..", "schema", "extension", "examples", "example-looks")
}

// The example looks extension parses, its files hold to the bounds, and the schema's example is the same manifest.
func TestExampleLooks(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(examplePackage(), ManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	copyRaw, err := os.ReadFile(filepath.Join(examplePackage(), "..", "Manifest.example-looks.json"))
	if err != nil || !bytes.Equal(raw, copyRaw) {
		t.Fatal("schema/extension/examples/Manifest.example-looks.json is the package's manifest, byte for byte:", err)
	}
	m, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	looks := m.Looks()
	if len(looks) != 2 || looks[0].ID != "aurora" || looks[0].Names["en"] != "Aurora" || looks[1].AppIconFallback != "persona" {
		t.Fatalf("%+v", looks)
	}
	for _, l := range looks {
		if err := CheckLookFiles(l, examplePackage()); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(looks[0].Files()); n != 11 {
		t.Fatalf("aurora names %d files, want 11", n)
	}
}

func TestReservedLookIDsAndRetiredIconFallbacks(t *testing.T) {
	for _, id := range append([]string{DefaultLook}, RetiredLookIDs...) {
		t.Run(id, func(t *testing.T) {
			l := LookItem{ID: id, Name: "Custom look", AppIconFallback: DefaultLook, Avatar: LookAvatar{Sizes: map[string]string{"128": "a.png"}}}
			if err := l.check(); err == nil {
				t.Fatal("a package can reclaim a reserved drawing ID")
			}
			if id != DefaultLook {
				l.ID, l.AppIconFallback = "custom-look", id
				if err := l.check(); err == nil {
					t.Fatal("a new manifest can request a removed app icon")
				}
			}
		})
	}
}

func TestLookItemRules(t *testing.T) {
	ok := `"avatar": {"sizes": {"128": "a.png"}}, "app_icon_fallback": "persona"`
	bad := map[string]string{
		"a built-in look's id":            `{"id": "persona", "name": "x", ` + ok + `}`,
		"an id with an underscore":        `{"id": "my_look", "name": "x", ` + ok + `}`,
		"a fallback that is not built in": `{"id": "x", "name": "x", "avatar": {"sizes": {"128": "a.png"}}, "app_icon_fallback": "nwverse"}`,
		"no fallback":                     `{"id": "x", "name": "x", "avatar": {"sizes": {"128": "a.png"}}}`,
		"no PNG":                          `{"id": "x", "name": "x", "avatar": {"sizes": {}, "svg": "a.svg"}, "app_icon_fallback": "persona"}`,
		"a size that is not a side":       `{"id": "x", "name": "x", "avatar": {"sizes": {"big": "a.png"}}, "app_icon_fallback": "persona"}`,
		"a side too large":                `{"id": "x", "name": "x", "avatar": {"sizes": {"4096": "a.png"}}, "app_icon_fallback": "persona"}`,
		"a language not supported":        `{"id": "x", "name": "x", "names": {"fr": "x"}, ` + ok + `}`,
		"a color role not known":          `{"id": "x", "name": "x", "colors": {"light": {"background": "#FFFFFF"}}, ` + ok + `}`,
		"a color not #RRGGBB":             `{"id": "x", "name": "x", "colors": {"light": {"accent": "blue"}}, ` + ok + `}`,
		"a dot without idle":              `{"id": "x", "name": "x", "dot": {"states": {"working": {"file": "w.png"}}}, ` + ok + `}`,
		"an unknown state":                `{"id": "x", "name": "x", "dot": {"states": {"idle": {"file": "i.png"}, "sleeping": {"file": "s.png"}}}, ` + ok + `}`,
		"a file out of the package":       `{"id": "x", "name": "x", "avatar": {"sizes": {"128": "../a.png"}}, "app_icon_fallback": "persona"}`,
		"a hidden file":                   `{"id": "x", "name": "x", "avatar": {"sizes": {"128": "looks/.a.png"}}, "app_icon_fallback": "persona"}`,
		"an avatar that is not a PNG":     `{"id": "x", "name": "x", "avatar": {"sizes": {"128": "a.jpg"}}, "app_icon_fallback": "persona"}`,
		"an svg that is not .svg":         `{"id": "x", "name": "x", "avatar": {"sizes": {"128": "a.png"}, "svg": "a.xml"}, "app_icon_fallback": "persona"}`,
		"an unknown field":                `{"id": "x", "name": "x", "avatar": {"sizes": {"128": "a.png"}, "gif": "a.gif"}, "app_icon_fallback": "persona"}`,
	}
	for name, item := range bad {
		doc := `{"manifest_version": 1, "id": "kit", "name": "Kit", "version": "1.0.0", "contributes": {"looks": [` + item + `]}}`
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
	doc := `{"manifest_version": 1, "id": "kit", "name": "Kit", "version": "1.0.0", "contributes": {"looks": [{"id": "x", "name": "x", ` + ok + `}]}}`
	if _, err := Parse([]byte(doc)); err != nil {
		t.Fatal(err)
	}
}

func writePNG(t *testing.T, path string, w, h int) {
	t.Helper()
	var b bytes.Buffer
	_ = png.Encode(&b, image.NewRGBA(image.Rect(0, 0, w, h)))
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCheckLookFiles(t *testing.T) {
	l := LookItem{ID: "x", Name: "x", AppIconFallback: "persona", Avatar: LookAvatar{Sizes: map[string]string{"128": "a.png"}}}
	cases := map[string]func(dir string){
		"missing":      func(dir string) {},
		"not a PNG":    func(dir string) { _ = os.WriteFile(filepath.Join(dir, "a.png"), []byte("png?"), 0o644) },
		"not square":   func(dir string) { writePNG(t, filepath.Join(dir, "a.png"), 128, 64) },
		"not its side": func(dir string) { writePNG(t, filepath.Join(dir, "a.png"), 64, 64) },
		"a link out of it": func(dir string) {
			out := filepath.Join(t.TempDir(), "a.png")
			writePNG(t, out, 128, 128)
			_ = os.Symlink(out, filepath.Join(dir, "a.png"))
		},
	}
	for name, lay := range cases {
		dir := t.TempDir()
		lay(dir)
		if err := CheckLookFiles(l, dir); err == nil {
			t.Errorf("%s: passed", name)
		}
	}
	dir := t.TempDir()
	writePNG(t, filepath.Join(dir, "a.png"), 128, 128)
	if err := CheckLookFiles(l, dir); err != nil {
		t.Fatal(err)
	}
	l.Avatar.SVG = "a.svg"
	_ = os.WriteFile(filepath.Join(dir, "a.svg"), []byte(`<html><script>alert(1)</script></html>`), 0o644)
	if err := CheckLookFiles(l, dir); err == nil {
		t.Fatal("an SVG whose root is not <svg> passed")
	}
	_ = os.WriteFile(filepath.Join(dir, "a.svg"), []byte(strings.Repeat(" ", LookMaxSVG+1)), 0o644)
	if err := CheckLookFiles(l, dir); err == nil {
		t.Fatal("an SVG over the bound passed")
	}
	l.Avatar.SVG = ""
	l.Dot = &LookDot{Size: 144, States: map[string]LookDotState{"idle": {File: "i.png"}}}
	writePNG(t, filepath.Join(dir, "i.png"), 600, 600)
	if err := CheckLookFiles(l, dir); err == nil {
		t.Fatal("a dot frame over 512 px passed")
	}
}

func TestCustomLooksManifestAndFiles(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "extensions", "custom-looks")
	raw, err := os.ReadFile(filepath.Join(dir, ManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	m, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	looks := m.Looks()
	if len(looks) != 7 {
		t.Fatalf("custom-looks has %d looks, want 7", len(looks))
	}
	var sawNW bool
	for _, l := range looks {
		files, err := ReadLookPackageFiles(l, dir)
		if err != nil {
			t.Fatalf("look %s: %v", l.ID, err)
		}
		if l.ID == "nwverse" {
			sawNW = true
			for _, want := range []string{"persona.json", "tiers/cosmic/persona.json", "tiers/cosmic/avatar/256.png", "pet/pet.json", "pet/idle.png"} {
				if _, ok := files[want]; !ok {
					t.Fatalf("nwverse missing %s", want)
				}
			}
		}
	}
	if !sawNW {
		t.Fatal("custom-looks missing nwverse")
	}
}

func TestCheckLookOptionalExtrasRejectTraversalAndSymlinks(t *testing.T) {
	newLook := func(t *testing.T) (string, LookItem) {
		t.Helper()
		dir := t.TempDir()
		writePNG(t, filepath.Join(dir, "looks", "frog", "a.png"), 64, 64)
		return dir, LookItem{ID: "frog", Name: "Frog", AppIconFallback: "persona", Avatar: LookAvatar{Sizes: map[string]string{"64": "looks/frog/a.png"}}}
	}
	t.Run("tier traversal", func(t *testing.T) {
		dir, l := newLook(t)
		_ = os.WriteFile(filepath.Join(dir, "looks", "frog", "persona.json"), []byte(`{
			"format":1,"id":"frog","name":"Frog",
			"avatar":{"sizes":{"64":"tiers/a/64.png"}},
			"dot":{"size":64,"states":{"idle":{"file":"tiers/a/i.png"}}},
			"tiers":{"source":{"kind":"nwverse-board","url":"https://board.example/b.json"},"default":"a","levels":[{"key":"a","manifest":"../escape.json"}]}
		}`), 0o644)
		if err := CheckLookFiles(l, dir); err == nil {
			t.Fatal("accepted tier manifest path traversal")
		}
	})
	t.Run("pet symlink escape", func(t *testing.T) {
		dir, l := newLook(t)
		outside := filepath.Join(t.TempDir(), "idle.png")
		writePNG(t, outside, 288, 288)
		petDir := filepath.Join(dir, "looks", "frog", "pet")
		_ = os.MkdirAll(petDir, 0o755)
		_ = os.WriteFile(filepath.Join(petDir, "pet.json"), []byte(`{"format":1,"size":288,"clips":{"idle":{"file":"pet/idle.png"}},"faces":{}}`), 0o644)
		_ = os.Symlink(outside, filepath.Join(petDir, "idle.png"))
		if err := CheckLookFiles(l, dir); err == nil {
			t.Fatal("accepted pet symlink escaping package")
		}
	})
	t.Run("pet nested path", func(t *testing.T) {
		dir, l := newLook(t)
		petDir := filepath.Join(dir, "looks", "frog", "pet")
		writePNG(t, filepath.Join(petDir, "sub", "idle.png"), 288, 288)
		_ = os.WriteFile(filepath.Join(petDir, "pet.json"), []byte(`{"format":1,"size":288,"clips":{"idle":{"file":"pet/sub/idle.png"}},"faces":{}}`), 0o644)
		if err := CheckLookFiles(l, dir); err == nil {
			t.Fatal("accepted nested pet/ path")
		}
	})
}

func TestCleanSVG(t *testing.T) {
	dirty := `<?xml version="1.0"?>
<!DOCTYPE svg>
<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" viewBox="0 0 10 10" onload="alert(1)">
  <script>alert(2)</script>
  <style>circle { fill: url(https://example.com/x) }</style>
  <foreignObject><div xmlns="http://www.w3.org/1999/xhtml">hi</div></foreignObject>
  <defs><linearGradient id="g"><stop offset="0" stop-color="#fff"/></linearGradient></defs>
  <a href="https://example.com"><circle r="9"/></a>
  <image href="https://example.com/track.png"/>
  <use xlink:href="https://example.com/x.svg#a"/>
  <use href="#g"/>
  <circle cx="5" cy="5" r="4" fill="url(#g)" onclick="alert(3)"/>
  <rect width="2" height="2" style="fill: url(https://example.com/y)"/>
  <path d="M0 0" fill="javascript:alert(4)"/>
  <animate attributeName="href" to="javascript:alert(5)"/>
</svg>`
	clean, err := CleanSVG([]byte(dirty))
	if err != nil {
		t.Fatal(err)
	}
	s := string(clean)
	for _, gone := range []string{"script", "alert", "style", "foreignObject", "example.com", "<a", "<image", "animate", "onload", "onclick", "DOCTYPE", "javascript"} {
		if strings.Contains(s, gone) {
			t.Errorf("%q is still in %s", gone, s)
		}
	}
	for _, kept := range []string{`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10">`, `<use href="#g">`, `fill="url(#g)"`, `<linearGradient id="g">`, `<circle cx="5"`} {
		if !strings.Contains(s, kept) {
			t.Errorf("%q is not in %s", kept, s)
		}
	}
	// Cleaning what was cleaned changes nothing.
	again, err := CleanSVG(clean)
	if err != nil || !bytes.Equal(again, clean) {
		t.Fatalf("%v\n%s\n%s", err, clean, again)
	}
	for name, svg := range map[string]string{
		"entities":   `<!DOCTYPE svg [<!ENTITY x "y">]><svg viewBox="0 0 1 1">&x;</svg>`,
		"not an SVG": `<html/>`,
		"no size":    `<svg/>`,
		"broken":     `<svg viewBox="0 0 1 1"><g></svg>`,
		"two roots":  `<svg viewBox="0 0 1 1"/><svg viewBox="0 0 1 1"/>`,
	} {
		if _, err := CleanSVG([]byte(svg)); err == nil {
			t.Errorf("%s: cleaned", name)
		}
	}
}

func TestLookPackageDigestDeterministic(t *testing.T) {
	a := LookPackageDigest(map[string][]byte{
		"looks/aurora/avatar.svg":     []byte("<svg/>"),
		"looks/aurora/avatar-128.png": []byte("png-bytes"),
	})
	b := LookPackageDigest(map[string][]byte{
		"looks/aurora/avatar-128.png": []byte("png-bytes"),
		"looks/aurora/avatar.svg":     []byte("<svg/>"),
	})
	if a == "" || a != b {
		t.Fatalf("digest mismatch: %q vs %q", a, b)
	}
	c := LookPackageDigest(map[string][]byte{
		"looks/aurora/avatar.svg":     []byte("<svg/>"),
		"looks/aurora/avatar-128.png": []byte("png-bytes-2"),
	})
	if c == a {
		t.Fatalf("changed content produced identical digest %q", c)
	}
	d := LookPackageDigest(map[string][]byte{
		"looks/aurora/avatar.svg":     []byte("<svg/>"),
		"looks/aurora/avatar-256.png": []byte("png-bytes"),
	})
	if d == a {
		t.Fatalf("changed filename produced identical digest %q", d)
	}
}

func TestLookRefCacheDetectsOnDiskChanges(t *testing.T) {
	dir := t.TempDir()
	writePNG(t, filepath.Join(dir, "looks", "a", "64.png"), 64, 64)
	svgPath := filepath.Join(dir, "looks", "a", "a.svg")
	if err := os.WriteFile(svgPath, []byte(`<svg viewBox="0 0 10 10"></svg>`), 0o644); err != nil {
		t.Fatal(err)
	}
	l := LookItem{
		ID:              "a",
		Name:            "A",
		AppIconFallback: DefaultLook,
		Avatar:          LookAvatar{Sizes: map[string]string{"64": "looks/a/64.png"}, SVG: "looks/a/a.svg"},
	}
	var cache LookRefCache
	d1, tiered1, err := cache.ReadRef("k", dir, l)
	if err != nil || d1 == "" || tiered1 {
		t.Fatalf("first ReadRef: d=%q tiered=%v err=%v", d1, tiered1, err)
	}
	if err := os.WriteFile(svgPath, []byte(`<svg viewBox="0 0 10 10"><circle r="1"/></svg>`), 0o644); err != nil {
		t.Fatal(err)
	}
	d2, _, err := cache.ReadRef("k", dir, l)
	if err != nil || d2 == "" || d2 == d1 {
		t.Fatalf("edited SVG did not change cached digest: d1=%q d2=%q err=%v", d1, d2, err)
	}
}

func TestBuildLookRefsAndReadLookBundle(t *testing.T) {
	exDir := t.TempDir()
	if err := os.CopyFS(exDir, os.DirFS(filepath.Join("..", "..", "..", "schema", "extension", "examples", "example-looks"))); err != nil {
		t.Fatal(err)
	}
	customDir := filepath.Join("..", "..", "..", "extensions", "custom-looks")
	load := func(dir string) *Extension {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(dir, ManifestFile))
		if err != nil {
			t.Fatal(err)
		}
		m, err := Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		return &Extension{Dir: dir, Record: Record{ID: m.ID, Version: m.Version}, Full: m, Manifest: m}
	}
	exExt, customExt := load(exDir), load(customDir)
	var cache LookRefCache
	refs := append(cache.BuildLookRefs(exExt, nil), cache.BuildLookRefs(customExt, nil)...)
	if len(refs) != 9 {
		t.Fatalf("BuildLookRefs = %d, want 9", len(refs))
	}
	raw, err := json.Marshal(refs)
	if err != nil || len(raw) >= 64<<10 {
		t.Fatalf("LookRefs payload = %d bytes (err=%v), want < 64 KiB", len(raw), err)
	}
	byID := map[string]extwire.LookRef{}
	for _, r := range refs {
		var item struct{ ID string }
		_ = json.Unmarshal(r.Item, &item)
		byID[item.ID] = r
	}
	if !byID["nwverse"].Tiered || byID["aurora"].Tiered {
		t.Fatalf("unexpected Tiered flags: nwverse=%v aurora=%v", byID["nwverse"].Tiered, byID["aurora"].Tiered)
	}
	svgPath := filepath.Join(exDir, "looks", "aurora", "avatar.svg")
	origSVG, err := os.ReadFile(svgPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(svgPath, []byte(strings.Replace(string(origSVG), "<title>", `<script>void 0</script><title>`, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	bAurora, ok := ReadLookBundle(exExt, "aurora", nil)
	if !ok || bAurora.Digest != byID["aurora"].Digest || strings.Contains(string(bAurora.Files["looks/aurora/avatar.svg"]), "script") {
		t.Fatalf("aurora bundle: ok=%v digest=%q want=%q", ok, bAurora.Digest, byID["aurora"].Digest)
	}
	bNW, ok := ReadLookBundle(customExt, "nwverse", nil)
	if !ok || bNW.Digest != byID["nwverse"].Digest || len(bNW.Files["tiers/cosmic/persona.json"]) == 0 || len(bNW.Files["pet/idle.png"]) == 0 {
		t.Fatalf("nwverse bundle: ok=%v digest=%q want=%q", ok, bNW.Digest, byID["nwverse"].Digest)
	}
}
