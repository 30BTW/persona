package exttools

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/codemode"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
)

// CodeModeKey is the owner switch for the read-only whole-tool code aggregation
// surface (assistant.code_mode). It is upstream-default-off.
const CodeModeKey = "assistant.code_mode"

// CodeModeWireKey is the discovery reply field carrying the code_mode projection.
const CodeModeWireKey = "code_mode"
const CodeModeLevelWireKey = "code_mode_level"

// CodeModeEnabled resolves the saved switch: nil (unset) is off, so the feature is
// upstream-default-off; an explicit true is on.
func CodeModeEnabled(saved *bool) bool { return saved != nil && *saved }

func CodeModeLevel(level string, legacy *bool) codemode.Level {
	return codemode.Resolve(level, legacy)
}

// CodeModeAllowed narrows the projection to an owner assistant on the full tool set:
// a guest, a restricted tool_set (supervision/desktop/readonly reports) never gets
// the aggregation surface.
func CodeModeAllowed(enabled, assistant, guest bool, toolSet string) bool {
	return enabled && assistant && !guest && toolSet == ""
}

// CodeModeOriginAllowed excludes conversations started from untrusted Inbox or
// meeting content, including meeting follow-ups.
func CodeModeOriginAllowed(origin string) bool {
	return origin != "inbox" && origin != "meeting" && origin != "meeting_followup"
}

// WorkerCodeModeCheck defers the origin/guest reads until the visible catalog
// has enough useful read tools. Reuse the manager's Inbox and guest restriction
// (which also checks unrecorded Inbox agents), and consult recorded and listed origins.
func WorkerCodeModeCheck(ctx context.Context, machine, session string,
	restriction func(context.Context, string) (string, bool),
	originOf func(context.Context, string, string) (string, string, string, string, bool, error),
	listedSession func(context.Context, string, string) (proto.Session, bool),
) func() bool {
	return func() bool {
		if machine == "" || session == "" {
			return false
		}
		origin, guest := restriction(ctx, session)
		if guest || !CodeModeOriginAllowed(origin) {
			return false
		}
		origin, _, _, _, _, err := originOf(ctx, "", session)
		if err != nil || !CodeModeOriginAllowed(origin) {
			return false
		}
		if row, known := listedSession(ctx, machine, session); known && !CodeModeOriginAllowed(row.Origin) {
			return false
		}
		return true
	}
}

// workerReadCatalogReady counts distinct, explicitly read-only tools after
// toolscope and visibility filtering. Meta-tools cannot supply a useful read.
func workerReadCatalogReady(tools []proto.Tool) bool {
	reads := map[string]bool{}
	for _, t := range tools {
		name := compat.MCPToolIdentity(t.Name)
		if name != "" && t.Access == proto.ToolAccessRead && name != assistantwire.MCPWorkSearchTool && !codemode.IsMetaTool(name) {
			reads[name] = true
		}
	}
	return len(reads) >= codemode.WorkerMinReads
}

// builtinReadOnly names manager-built-in tools that are unambiguously read only and
// that extmgr.ToolAccess does not classify (it owns connector/extension and the
// device/cloud/meeting families). A conservative allow-list for read-only aggregation:
// anything not here and not classified read-only by the registry projects write and
// stays out of a read-only batch. State-changing, send/create/update/delete/run/cancel/
// approve and human-wait pseudo-reads are excluded.
var builtinReadOnly = map[string]bool{
	// Knowledge reads. kb_relations is absent: its schema also adds and removes edges.
	"kb_search": true, "kb_get": true, "kb_list": true, "kb_folder_read": true,
	"kb_folder_search": true, "kb_graph": true,
	"kb_agent_search": true, "kb_agent_read": true, "kb_history_status": true,
	// To-do and task reads. Decision recording, gates, links and workspace actions write.
	"todo_list": true, "todo_get": true, "todo_decisions": true,
	"todo_repositories_get": true, "personal_todo_list": true,
	"task_list": true, "task_get": true,
	"workspace_hierarchy_get": true, "workspace_decision_groups": true,
	// Session, Agent and direction reads. Modes, naming and progress reports act.
	"conversations_list": true, "conversation_read": true,
	"agents_list": true, "agent_read": true,
	"a2a_read": true, "a2a_get": true, "a2a_sessions": true,
	"direction_get": true, "list_agents": true, "search_knowledge": true,
	// Inbox, mail and meeting reads. meeting_upcoming can start a calendar grant.
	"inbox_list": true, "inbox_get": true, "inbox_folders": true,
	"mail_search": true, "mail_read": true, "mail_accounts": true,
	"list_followups": true, "meeting_bookings": true,
	"meeting_lines": true, "meeting_artifacts": true, "meeting_read_doc": true,
	"imessage_chats": true, "imessage_read": true, "imessage_search": true,
	"imessage_inbox_things": true,
	"lark_messages":         true, "lark_chats": true, "lark_search": true,
	"larkcli_chats": true, "larkcli_messages": true, "larkcli_search": true,
	"lark_image": true, "list_places": true,
	// Code-host and subscription reads; a dry run must not save or advance a subscription.
	"repositories_list": true, "repository_get": true,
	"github_read": true, "github_search": true, "github_diff": true,
	"github_checks":     true,
	"subscription_list": true, "subscription_get": true, "subscription_sources": true,
	"subscription_dry_run": true,
	// Rules, machines, hosts and queued phone writes. Resource reads can advance leases.
	"rulebook_read": true, "machines_list": true, "cloud_hosts": true,
	"phone_write_queue_list": true,
	// Terminal/model metadata, views, sources, owner messages and background-job status.
	// model_probe spends a model request; view_show creates a card; decisions_query records delivery.
	"home_terminal_read":  true,
	"model_profiles_list": true, "model_profile_get": true,
	"view_get": true, "external_sources_read": true, "owner_messages": true,
	"bgjob_status":     true,
	"voice_get_status": true, "voice_kb_get": true, "voice_todo_list": true,
	"dispatch_read": true,
}

// accessRegistry is the narrow ToolAccess subset of extmgr.Manager / exttools.Provider.
type accessRegistry interface {
	ToolAccess(name string) (known, readOnly bool)
}

// AccessFor classifies one tool from the authoritative registry first and the
// conservative built-in read table second; unknown/unclassified fail closed to write.
// The production extmgr.Manager.ToolAccess already contains its own panic guard.
func AccessFor(name string, p accessRegistry) proto.ToolAccess {
	if p != nil {
		if known, readOnly := p.ToolAccess(name); known {
			if readOnly {
				return proto.ToolAccessRead
			}
			return proto.ToolAccessWrite
		}
	}
	if builtinReadOnly[name] {
		return proto.ToolAccessRead
	}
	return proto.ToolAccessWrite
}

func ConnectorWrite(p Provider, name string) bool {
	if p == nil || !p.ConnectorTool(name) {
		return false
	}
	known, readOnly := p.ToolAccess(name)
	return known && !readOnly
}

// CodeWriteOffer binds a supported write to the current authenticated catalog.
func CodeWriteOffer(ctx context.Context, machine, session, name string, p Provider,
	catalog func(context.Context, string, string, bool, bool) ([]proto.Tool, error)) (string, error) {
	allowed := ownercard.IsTodoUpdateTool(name) || name == "message_send" || ownercard.BuiltinWrite(name) || ConnectorWrite(p, name)
	if !allowed || AccessFor(name, p) != proto.ToolAccessWrite {
		return "", fmt.Errorf("%s is not supported for Code Mode writes", name)
	}
	tools, err := catalog(ctx, machine, session, true, false)
	if err != nil {
		return "", err
	}
	for _, tool := range tools {
		if tool.Name == name {
			raw, err := json.Marshal(tool.InputSchema)
			return ownercard.ActionDigest(raw), err
		}
	}
	return "", fmt.Errorf("%s is not in the current conversation's tool directory", name)
}

// ProjectTools fills Access on a copied tool slice from the authoritative registry
// plus the built-in read table. The whole list is classified on one snapshot of the offers.
func ProjectTools(tools []proto.Tool, p accessRegistry) []proto.Tool {
	p = listAccess(p)
	out := make([]proto.Tool, len(tools))
	copy(out, tools)
	for i := range out {
		out[i].Access = AccessFor(out[i].Name, p)
	}
	return out
}

// DiscoveryTools is the single root wiring seam for the mcp.tools case: it asserts
// the typed tool slice, projects authoritative Access onto every tool, writes the
// projected slice back into out and sets the reply-level Code Mode capability.
// Workers only receive a read projection over their existing visible catalog.
func DiscoveryTools(out map[string]any, raw any, p accessRegistry, enabled, assistant, guest bool, toolSet string) ([]proto.Tool, bool, bool) {
	return DiscoveryToolsWithLevel(out, raw, p, codemode.Resolve("", &enabled), assistant, guest, toolSet, nil)
}

// DiscoveryToolsWithLevel projects a session's effective capability after its
// authorized tool catalog has been resolved.
// The optional workerAllowed callback preserves the seven-argument call shape
// used by the original write-mode seam.
func DiscoveryToolsWithLevel(out map[string]any, raw any, p accessRegistry, level codemode.Level, assistant, guest bool, toolSet string, workerAllowed ...func() bool) ([]proto.Tool, bool, bool) {
	tools, ok := raw.([]proto.Tool)
	if ok {
		tools = ProjectTools(tools, p)
		out["tools"] = tools
	}
	effective := codemode.LevelOff
	if CodeModeAllowed(level.AllowsRead(), assistant, guest, toolSet) {
		effective = level
	} else if level.AllowsRead() && !assistant && !guest && toolSet == "" && ok && workerReadCatalogReady(tools) && len(workerAllowed) > 0 && workerAllowed[0] != nil && workerAllowed[0]() {
		effective = codemode.LevelRead
	}
	out[CodeModeWireKey] = effective.AllowsRead()
	out[CodeModeLevelWireKey] = effective
	return tools, ok, guest
}
