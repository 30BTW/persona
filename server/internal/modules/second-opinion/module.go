// Package secondopinion serves HTTP routes and the opt-in second_opinion MCP tool
// for independent plan and decision reviews via modapi.SecondOpinionPort.
//
//persona:layer application
package secondopinion

import (
	_ "embed"
	"encoding/json"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

//go:embed module.json
var manifest []byte

// Module contributes the second-opinion HTTP routes and dynamically gated MCP tool.
type Module struct{}

// Info returns the module's embedded manifest.
func (Module) Info() modapi.Info {
	var info modapi.Info
	if err := json.Unmarshal(manifest, &info); err != nil {
		panic("second-opinion: module.json: " + err.Error())
	}
	return info
}

// Register wires HTTP routes and the second_opinion MCP tool against Host.SecondOpinion().
func (Module) Register(h modapi.Host) error {
	s := service{port: h.SecondOpinion(), logf: h.Logf}
	for _, r := range []struct {
		pattern string
		handler http.HandlerFunc
	}{
		{"POST " + assistantwire.SecondOpinionPath + "/review", s.handleReview},
		{"GET " + assistantwire.SecondOpinionPath + "/status", s.handleStatus},
		{"GET " + assistantwire.SecondOpinionPath + "/policy", s.handlePolicyGet},
		{"PUT " + assistantwire.SecondOpinionPath + "/policy", s.handlePolicyPut},
	} {
		if err := h.AddHubRoute(r.pattern, r.handler); err != nil {
			return err
		}
	}
	return h.AddMCPTool(s.mcpTool())
}

type service struct {
	port modapi.SecondOpinionPort
	logf func(string, ...any)
}
