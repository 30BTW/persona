package main

import (
	_ "embed"
	"encoding/json"
)

//go:embed persona-extension.json
var authorManifest []byte

var manifest = packagedManifest(authorManifest)

var about = func() (m struct{ ID, Version string }) {
	if err := json.Unmarshal(manifest, &m); err != nil {
		panic("model-vitals: invalid embedded persona-extension.json: " + err.Error())
	}
	return m
}()

// packagedManifest strips source-only catalog fields so the runtime handshake matches package.sh.
func packagedManifest(raw []byte) []byte {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		panic("model-vitals: invalid embedded persona-extension.json: " + err.Error())
	}
	delete(fields, "tags")
	delete(fields, "replaces")
	delete(fields, "icon")
	out, err := json.Marshal(fields)
	if err != nil {
		panic("model-vitals: marshal packaged manifest: " + err.Error())
	}
	return out
}
