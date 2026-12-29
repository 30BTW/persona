// Package agentprefix classifies extensions that participate in Inbox Agent trigger-prefix protection.
//
//persona:layer library
package agentprefix

import (
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extension"
)

// IsExtension reports whether p participates in /agent trigger prefix protection: either any connector extension
// declaring the standard agent (boolean) + agent_prefix (string) configuration schema, or a legacy Lark
// connector/API/messaging extension.
func IsExtension(p *extension.Extension) bool {
	if p == nil {
		return false
	}
	m := p.Full
	if m == nil {
		m = p.Manifest
	}
	if m == nil {
		return false
	}
	if len(m.Items("connectors")) > 0 && declaresSchema(p.Schema, m.Configuration) {
		return true
	}
	if slices.Contains(m.Items("connectors"), connector.Lark) {
		return true
	}
	for _, api := range m.APIs() {
		if api.Prefix == connector.Lark {
			return true
		}
	}
	for _, ms := range m.Messaging() {
		if ms.ID == connector.Lark {
			return true
		}
	}
	return false
}

func declaresSchema(schema *extension.Schema, rawConfig json.RawMessage) bool {
	if schema == nil && len(rawConfig) > 0 {
		if parsed, err := extension.ParseSchema(rawConfig); err == nil {
			schema = parsed
		}
	}
	if schema == nil {
		return false
	}
	var hasAgent, hasPrefix bool
	for _, f := range schema.Fields {
		switch f.Name {
		case "agent":
			if f.Type == "boolean" {
				hasAgent = true
			}
		case "agent_prefix":
			if f.Type == "string" {
				hasPrefix = true
			}
		}
	}
	return hasAgent && hasPrefix
}
