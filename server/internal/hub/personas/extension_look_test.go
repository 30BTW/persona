package personas

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
)

func TestExtensionLookExtraAllowed(t *testing.T) {
	allowed := []string{
		"persona.json",
		"tiers/unhatched/persona.json",
		"tiers/cosmic/avatar/256.png",
		"tiers/cosmic/dot/idle.png",
		"pet/pet.json",
		"pet/idle.png",
		"pet/face-needs_you.png",
	}
	for _, name := range allowed {
		if !ExtensionLookExtraAllowed(name) {
			t.Errorf("%q should be allowed", name)
		}
	}
	rejected := []string{
		"",
		"../secret.png",
		"tiers/../secret.png",
		"tiers/.hidden/persona.json",
		"tiers/cosmic/script.js",
		"pet/sub/idle.png",
		"pet/.hidden.png",
		"pet/notes.txt",
		"persona-extension.json",
		"/etc/passwd",
		"looks/nwverse/secret.txt",
	}
	for _, name := range rejected {
		if ExtensionLookExtraAllowed(name) {
			t.Errorf("%q should be rejected", name)
		}
	}
}

func TestBuildExtensionLookFSCustomLooksMilkFrog(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "..", "extensions", "custom-looks")
	raw, err := os.ReadFile(filepath.Join(dir, extension.ManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	m, err := extension.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	var nw *extension.LookItem
	for _, item := range m.Looks() {
		if item.ID == "nwverse" {
			itemCopy := item
			nw = &itemCopy
			break
		}
	}
	if nw == nil {
		t.Fatal("custom-looks manifest is missing nwverse")
	}
	files, err := extension.ReadLookPackageFiles(*nw, dir)
	if err != nil {
		t.Fatal(err)
	}
	// Inject an unwhitelisted file to ensure BuildExtensionLookFS drops it.
	files["secret.txt"] = []byte("nope")
	itemBytes, _ := json.Marshal(nw)
	lp := extwire.LookPackage{Extension: m.ID, ExtensionName: m.Name, Version: m.Version, Item: itemBytes, Files: files}
	key1, err := ExtensionLookCacheKey(lp, *nw)
	if err != nil {
		t.Fatal(err)
	}
	key2, fsys, err := BuildExtensionLookFS(lp, *nw)
	if err != nil {
		t.Fatal(err)
	}
	if key1 != key2 {
		t.Fatalf("cache key mismatch: %q vs %q", key1, key2)
	}
	if _, ok := fsys["secret.txt"]; ok {
		t.Fatal("unwhitelisted file leaked into persona package fs")
	}
	for _, must := range []string{
		"persona.json",
		"tiers/unhatched/persona.json",
		"tiers/cosmic/persona.json",
		"tiers/cosmic/avatar/256.png",
		"tiers/cosmic/dot/idle.png",
		"pet/pet.json",
		"pet/idle.png",
		"pet/face-idle.png",
	} {
		if _, ok := fsys[must]; !ok {
			t.Errorf("missing %s in extension look fs", must)
		}
	}
	var root map[string]any
	if err := json.Unmarshal(fsys["persona.json"].Data, &root); err != nil {
		t.Fatal(err)
	}
	if root["tiers"] == nil {
		t.Fatal("root persona.json lost tiers")
	}
	src, _ := root["source"].(map[string]any)
	if src["kind"] != "extension" || src["extension"] != "custom-looks" {
		t.Fatalf("source = %v, want custom-looks extension", src)
	}
}
