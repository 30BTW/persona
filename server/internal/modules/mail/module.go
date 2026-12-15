package mail

import (
	_ "embed"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/modapi"
)

//go:embed module.json
var manifest []byte

// Module keeps the original settings target and feature metadata. The
// composition root registers Mail as a standard extension alongside it.
type Module struct{}

// Info is the embedded manifest (module.json, checked against schema/module.schema.json).
func (Module) Info() modapi.Info {
	var info modapi.Info
	if err := json.Unmarshal(manifest, &info); err != nil {
		panic("mail: module.json: " + err.Error()) // embedded and tested: never at run time
	}
	return info
}

// Register adds no kernel slots.
func (Module) Register(modapi.Host) error { return nil }
