// Package webpublishing serves the web_publish MCP drafting tool via modapi.WebPublishPort
// and read-only external review snapshot inspection tools via modapi.ReviewSharesPort.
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

// Module contributes the web_publish and external review inspection assistant tools.
type Module struct{}

// Info returns the module's embedded manifest.
func (Module) Info() modapi.Info {
	var info modapi.Info
	if err := json.Unmarshal(manifest, &info); err != nil {
		panic("web-publishing: module.json: " + err.Error())
	}
	return info
}

// Register wires the module MCP tools against Host ports.
func (Module) Register(h modapi.Host) error {
	s := service{port: h.WebPublish(), reviews: h.ReviewShares(), logf: h.Logf}
	for _, tool := range []modapi.MCPTool{s.mcpTool(), s.reviewSharesListTool(), s.reviewCommentsGetTool()} {
		if err := h.AddMCPTool(tool); err != nil {
			return err
		}
	}
	return nil
}

type service struct {
	port    modapi.WebPublishPort
	reviews modapi.ReviewSharesPort
	logf    func(string, ...any)
}
