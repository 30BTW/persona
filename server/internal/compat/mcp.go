package compat

import (
	"bytes"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"strings"
)

// Fold dispatch meta-tool names of the protocol-layer MCP tool folding
// (issue #23568). FoldCallTool is the canonical dispatcher
// personad mcp advertises when folding is active; FoldCallAlias is the
// Antigravity proxy's historical dispatch name, accepted as an input alias and
// still seen in older transcripts and runtime events.
const (
	FoldSearchTool = "persona_tools_search"
	FoldCallTool   = "persona_tool_call"
	FoldCallAlias  = "persona_call"
)

// FoldAliasEnv is the process environment marker older nodes inject into a legacy
// alias MCP registration. A personad mcp process started with
// PERSONA_MCP_ALIAS=1 advertises exactly the two fold meta-tools instead of
// duplicating the whole permitted catalog under the old namespace.
const FoldAliasEnv = "PERSONA_MCP_ALIAS"

// These read tools return a JSON page whose continuation belongs to the entire
// page. Keep the declarations local so direct calls also work before tools/list
// and with older nodes that only advertise an input schema.
var mcpJSONPageTools = map[string]bool{
	"health_devices_query":   true,
	"health_tell_list":       true,
	"health_workout_receipt": true,
	"owner_messages":         true,
	"phone_health_samples":   true,
	"phone_photos_recent":    true,
	"repositories_list":      true,
	"task_list":              true,
}

// MCPRequiresWholeJSONPage reports whether a resolved tool name opts out of text splicing.
func MCPRequiresWholeJSONPage(name string) bool {
	return mcpJSONPageTools[name]
}

// EnvironmentMap mirrors only the process-owned values supplied by the caller.
// Canonical presence wins over a legacy alias, even for an empty value.
func EnvironmentMap(input map[string]string) map[string]string {
	out := make(map[string]string, len(input)*2)
	for key, value := range input {
		out[key] = value
	}
	for key, value := range input {
		current, legacy := EnvNames(key)
		if canonical, ok := input[current]; ok {
			value = canonical
		}
		out[current], out[legacy] = value, value
	}
	return out
}

// MCPRegistrationServers keeps the built-in registration and its environment
// consistent across launches. Extension registrations keep their own scopes.
func MCPRegistrationServers(servers map[string]any) map[string]any {
	delete(servers, MCPServer)
	config, _ := servers["persona"].(map[string]any)
	switch env := config["env"].(type) {
	case map[string]string:
		config["env"] = EnvironmentMap(env)
	case map[string]any:
		strEnv := make(map[string]string, len(env))
		for k, v := range env {
			if s, ok := v.(string); ok {
				strEnv[k] = s
			}
		}
		mirrored := EnvironmentMap(strEnv)
		outEnv := make(map[string]any, len(env)+len(mirrored))
		for k, v := range env {
			outEnv[k] = v
		}
		for k, v := range mirrored {
			outEnv[k] = v
		}
		config["env"] = outEnv
	}
	return servers
}

// MCPToolNames recognizes both namespaces in historical transcripts.
func MCPToolNames(tools []string) []string {
	out := make([]string, 0, len(tools)*2)
	for _, name := range tools {
		out = append(out, "mcp__persona__"+name, "mcp__"+MCPServer+"__"+name)
	}
	return out
}

// MCPAllowedToolNames qualifies the exact grants for a new process.
func MCPAllowedToolNames(tools []string) []string {
	out := make([]string, len(tools))
	for i, name := range tools {
		out[i] = "mcp__persona__" + name
	}
	return out
}

var (
	agyPersonaMCPTool      = lazy(`^mcp_(?:persona|` + MCPServer + `)_(?:([0-9a-fA-F]{8,16})_)?([a-z][a-z0-9_]*)$`)
	agyPersonaMCPCallStyle = lazy(`^mcp\((?:persona|` + MCPServer + `)(?:_[0-9a-fA-F]{8,16})?/([a-z][a-z0-9_]*)\)$`)
)

// CanonicalMCPToolName normalizes Antigravity's single-underscore and call-style
// Persona MCP names (with optional default_api: prefix, scoped hex hash, or legacy alias)
// to mcp__persona__<tool>. Separate persona_a2a server names remain unchanged.
func CanonicalMCPToolName(name string) string {
	trimmed := strings.TrimSpace(name)
	candidate := strings.TrimPrefix(trimmed, "default_api:")
	if strings.HasPrefix(candidate, "mcp_") && !strings.HasPrefix(candidate, "mcp__") {
		if m := agyPersonaMCPTool().FindStringSubmatch(candidate); m != nil {
			if m[1] == "" && strings.HasPrefix(m[2], "a2a_") {
				return name
			}
			return "mcp__persona__" + m[2]
		}
	} else if strings.HasPrefix(candidate, "mcp(") {
		if m := agyPersonaMCPCallStyle().FindStringSubmatch(candidate); m != nil {
			return "mcp__persona__" + m[1]
		}
	}
	return name
}

// PersonaMCPTool extracts a bare tool name from one of Persona's exact MCP namespaces.
func PersonaMCPTool(name string) (string, bool) {
	name = CanonicalMCPToolName(name)
	rest, ok := strings.CutPrefix(name, "mcp__")
	if !ok {
		return "", false
	}
	server, tool, ok := strings.Cut(rest, "__")
	if !ok || tool == "" || !IsMCPServer(server) {
		return "", false
	}
	return Tool(tool), true
}

// MCPToolIdentity also accepts bare names as used on the wire. Other namespaces keep their full name.
func MCPToolIdentity(name string) string {
	if tool, ok := PersonaMCPTool(name); ok {
		return tool
	}
	return Tool(name)
}

// foldMetaBare strips any Persona MCP namespace qualification from a tool name
// and returns the bare wire name. It accepts the double-underscore wire form
// under either Persona server namespace, including plugin registrations,
// Antigravity's single-underscore form
// (mcp_persona_<hex>_persona_tool_call) and the runtime dot form
// (persona.persona_tool_call). A non-Persona name is returned as-is.
func foldMetaBare(name string) string {
	name = CanonicalMCPToolName(name)
	if rest, ok := strings.CutPrefix(name, "mcp__"); ok {
		if i := strings.LastIndex(rest, "__"); i > 0 {
			server, tool := rest[:i], rest[i+2:]
			if IsMCPServer(strings.TrimPrefix(server, "plugin_")) && tool != "" {
				return tool
			}
		}
		return name
	}
	if server, tool, ok := strings.Cut(name, "."); ok && IsMCPServer(server) && tool != "" {
		return tool
	}
	return name
}

// IsFoldMetaTool reports whether name is one of the fold dispatch meta-tools
// (persona_tool_call or the historical persona_call alias) under any accepted
// Persona namespace qualification.
func IsFoldMetaTool(name string) bool {
	switch foldMetaBare(name) {
	case FoldCallTool, FoldCallAlias:
		return true
	}
	return false
}

// FoldInnerCall unpacks a fold dispatch envelope {"name": X, "arguments": {...}}
// from a meta-tool invocation, for approval cards and display/tracking
// canonicalization (#23568). It returns the trimmed inner tool name
// and the inner arguments as a JSON object (absent or null arguments normalize
// to {}). ok is false when the call is not a fold meta-tool or the envelope is
// malformed, the name is empty, or arguments is not a JSON object. Callers can
// then keep the original name and input.
func FoldInnerCall(toolName string, input json.RawMessage) (inner string, innerArgs json.RawMessage, ok bool) {
	meta := foldMetaBare(toolName)
	if meta != FoldCallTool && meta != FoldCallAlias {
		return "", nil, false
	}
	var env struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		Query     json.RawMessage `json:"query"`
	}
	if err := jsonv2.Unmarshal(input, &env, jsonv2.RejectUnknownMembers(true)); err != nil {
		return "", nil, false
	}
	if len(env.Query) != 0 {
		// The legacy alias also accepted a search query.
		var query string
		if meta != FoldCallAlias || jsonv2.Unmarshal(env.Query, &query) != nil {
			return "", nil, false
		}
	}
	inner = strings.TrimSpace(env.Name)
	if inner == "" {
		return "", nil, false
	}
	args := bytes.TrimSpace(env.Arguments)
	if len(args) == 0 || bytes.Equal(args, []byte("null")) {
		return inner, json.RawMessage(`{}`), true
	}
	if args[0] != '{' {
		return "", nil, false
	}
	return inner, args, true
}

// FoldCanonicalName maps a fold meta-call's display/tracking name to the real
// inner tool name. Qualification is preserved in the same form the outer call
// used (a Persona MCP or plugin namespace, or persona.<inner>); a bare meta name maps to the
// bare inner name. Any non-fold or malformed input is returned unchanged. The
// node's tool views, runtime events and Codex live tools all route through this
// one function so the card, the live status line and correlation/tracking name
// the original tool.
func FoldCanonicalName(toolName string, input json.RawMessage) string {
	inner, _, ok := FoldInnerCall(toolName, input)
	if !ok {
		return toolName
	}
	if canonical := CanonicalMCPToolName(toolName); canonical != toolName || strings.HasPrefix(toolName, "mcp__") {
		if rest, ok := strings.CutPrefix(canonical, "mcp__"); ok {
			if i := strings.LastIndex(rest, "__"); i > 0 {
				if server := rest[:i]; IsMCPServer(strings.TrimPrefix(server, "plugin_")) {
					return "mcp__" + server + "__" + inner
				}
			}
		}
	}
	if server, _, ok := strings.Cut(toolName, "."); ok && IsMCPServer(server) {
		return server + "." + inner
	}
	return inner
}
