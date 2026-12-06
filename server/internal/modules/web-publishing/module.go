// Package webpublishing serves the web_publish MCP drafting tool via modapi.WebPublishPort.
//
//persona:layer library
package webpublishing

import (
	_ "embed"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/modapi"
)

//go:embed module.json
var manifest []byte

// Module contributes the web_publish assistant tool.
type Module struct{}

// Info returns the module's embedded manifest.
func (Module) Info() modapi.Info {
	var info modapi.Info
	if err := json.Unmarshal(manifest, &info); err != nil {
		panic("web-publishing: module.json: " + err.Error())
	}
	return info
}

// Register wires the web_publish MCP tool against Host.WebPublish().
func (Module) Register(h modapi.Host) error {
	s := service{port: h.WebPublish(), logf: h.Logf}
	return h.AddMCPTool(s.mcpTool())
}

type service struct {
	port modapi.WebPublishPort
	logf func(string, ...any)
}
