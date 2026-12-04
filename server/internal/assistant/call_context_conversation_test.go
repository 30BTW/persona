package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

type capturedCallCtx struct {
	cc          connector.CallContext
	hasCallCtx  bool
	ownerCaller bool
}

type callCtxCaptureExt struct {
	*guestExt
	calls []capturedCallCtx
}

func (e *callCtxCaptureExt) CallTool(ctx context.Context, machine, session, name string, args json.RawMessage, assistant bool) (proto.ToolResult, bool) {
	cc, ok := connector.CallContextOf(ctx)
	e.calls = append(e.calls, capturedCallCtx{
		cc:          cc,
		hasCallCtx:  ok,
		ownerCaller: connector.OwnerCallerOf(ctx),
	})
	return e.guestExt.CallTool(ctx, machine, session, name, args, assistant)
}

func TestMCPCallSetsCallContextConversationIDOnlyForOwnerAssistantConversations(t *testing.T) {
	_, s, base := guestService(t)
	ext := &callCtxCaptureExt{guestExt: base}
	s.SetExtensions(ext)
	ctx := context.Background()

	// 1. Authenticated owner assistant conversation (side/direction) -> ConversationID propagated.
	res := s.mcpCall(ctx, "server", "owner-side-conv", "lark_agent_reply", json.RawMessage(`{}`), true)
	if res.IsError {
		t.Fatalf("owner assistant call failed: %+v", res)
	}
	if len(ext.calls) != 1 || !ext.calls[0].hasCallCtx || !ext.calls[0].ownerCaller || ext.calls[0].cc.ConversationID != "owner-side-conv" {
		t.Fatalf("owner assistant call = %+v, want hasCallCtx=true ownerCaller=true conversation_id=owner-side-conv", ext.calls)
	}

	// 2. Guest conversation -> ConversationID strictly empty and OwnerCaller false.
	if err := s.guestSet(ctx, "server", "guest-sess", []string{"lark_agent_reply"}); err != nil {
		t.Fatal(err)
	}
	res = s.mcpCall(ctx, "server", "guest-sess", "lark_agent_reply", json.RawMessage(`{}`), true)
	if res.IsError {
		t.Fatalf("guest call failed: %+v", res)
	}
	if len(ext.calls) != 2 || !ext.calls[1].hasCallCtx || ext.calls[1].ownerCaller || ext.calls[1].cc.ConversationID != "" {
		t.Fatalf("guest call = %+v, want hasCallCtx=true ownerCaller=false empty conversation_id", ext.calls[1])
	}

	// 3. Coding agent call (assistant == false) -> ConversationID strictly empty and OwnerCaller false.
	res = s.mcpCall(ctx, "server", "agent-sess", "lark_agent_reply", json.RawMessage(`{}`), false)
	if res.IsError {
		t.Fatalf("coding agent call failed: %+v", res)
	}
	if len(ext.calls) != 3 || !ext.calls[2].hasCallCtx || ext.calls[2].ownerCaller || ext.calls[2].cc.ConversationID != "" {
		t.Fatalf("coding agent call = %+v, want hasCallCtx=true ownerCaller=false empty conversation_id", ext.calls[2])
	}

	// 4. Meeting room conversation -> ConversationID strictly empty and OwnerCaller false.
	if err := s.guestSetRoom(ctx, "server", "room-sess", "rec-1"); err != nil {
		t.Fatal(err)
	}
	res = s.mcpCall(ctx, "server", "room-sess", "lark_agent_reply", json.RawMessage(`{}`), true)
	if res.IsError {
		t.Fatalf("meeting room call failed: %+v", res)
	}
	if len(ext.calls) != 4 || !ext.calls[3].hasCallCtx || ext.calls[3].ownerCaller || ext.calls[3].cc.ConversationID != "" {
		t.Fatalf("meeting room call = %+v, want hasCallCtx=true ownerCaller=false empty conversation_id", ext.calls[3])
	}

	// 5. Background supervisor session -> CallContext explicitly attached with empty ConversationID
	// (so downstream Manager.callConnector does not backfill from asker.session).
	setSettings(t, s, func(v *Settings) { v.Main = "conv-main"; v.BackgroundSupervisor = "bg-sup-sess" })
	res = s.mcpCall(ctx, "server", "bg-sup-sess", "lark_agent_reply", json.RawMessage(`{}`), true)
	if res.IsError {
		t.Fatalf("background supervisor call failed: %+v", res)
	}
	if len(ext.calls) != 5 || !ext.calls[4].hasCallCtx || !ext.calls[4].ownerCaller || ext.calls[4].cc.ConversationID != "" {
		t.Fatalf("background supervisor call = %+v, want hasCallCtx=true ownerCaller=true empty conversation_id", ext.calls[4])
	}

	// 6. Forked round branch of background supervisor -> also attaches explicit empty CallContext.
	s.registerBackgroundRoundFork(ctx, "server", "bg-sup-fork-1", "bg-sup-sess")
	res = s.mcpCall(ctx, "server", "bg-sup-fork-1", "lark_agent_reply", json.RawMessage(`{}`), true)
	if res.IsError {
		t.Fatalf("background supervisor fork call failed: %+v", res)
	}
	if len(ext.calls) != 6 || !ext.calls[5].hasCallCtx || !ext.calls[5].ownerCaller || ext.calls[5].cc.ConversationID != "" {
		t.Fatalf("background supervisor fork call = %+v, want hasCallCtx=true ownerCaller=true empty conversation_id", ext.calls[5])
	}

	// 7. Regular owner main conversation -> ConversationID propagated.
	res = s.mcpCall(ctx, "server", "conv-main", "lark_agent_reply", json.RawMessage(`{}`), true)
	if res.IsError {
		t.Fatalf("owner main call failed: %+v", res)
	}
	if len(ext.calls) != 7 || !ext.calls[6].hasCallCtx || !ext.calls[6].ownerCaller || ext.calls[6].cc.ConversationID != "conv-main" {
		t.Fatalf("owner main call = %+v, want hasCallCtx=true ownerCaller=true conversation_id=conv-main", ext.calls[6])
	}
}

// extToolsBoundaryExt is the Service-level fake for the extension mcp_tools main-space/guest boundary (slice
// T13401-5): it lists extx_find as an assistant-only extension tool, answers the manager-offer predicate for it,
// and records the call context and caller scope the Service attaches. The rest of the ExtensionTools surface comes
// from guestExt.
type extToolsBoundaryExt struct {
	*guestExt
	calls []extToolsBoundaryCall
}

type extToolsBoundaryCall struct {
	name       string
	args       json.RawMessage
	assistant  bool
	hasCtx     bool
	cc         connector.CallContext
	hasScope   bool
	scopeMain  bool
	scopeGuest bool
}

func (e *extToolsBoundaryExt) AgentTools(context.Context, bool) (agents, assistantOnly []proto.Tool) {
	return nil, []proto.Tool{{Name: "extx_find", Description: "Find something from the extension.", InputSchema: json.RawMessage(`{"type":"object"}`)}}
}

func (e *extToolsBoundaryExt) ExtensionAssistantTool(name string) bool { return name == "extx_find" }

func (e *extToolsBoundaryExt) CallTool(ctx context.Context, _ string, _ string, name string, args json.RawMessage, assistant bool) (proto.ToolResult, bool) {
	cc, hasCtx := connector.CallContextOf(ctx)
	scopeMain, scopeGuest, hasScope := connector.ToolCallScopeOf(ctx)
	e.calls = append(e.calls, extToolsBoundaryCall{name: name, args: args, assistant: assistant, hasCtx: hasCtx, cc: cc, hasScope: hasScope, scopeMain: scopeMain, scopeGuest: scopeGuest})
	if name == "extx_find" {
		return proto.TextResult("extx answer for "+name, false), true
	}
	return e.guestExt.CallTool(ctx, "", "", name, args, assistant)
}

func extToolNames(tools []proto.Tool) []string {
	out := make([]string, 0, len(tools))
	for _, t := range tools {
		out = append(out, t.Name)
	}
	return out
}

// TestExtensionToolsServiceBoundary restores the Service-level coverage the slice requires: sessionMCPTools lists the
// fake extension tool in a main-track conversation but not in a health-space one; the health call is refused with the
// exact sentence and never reaches the fake; the main call reaches CallTool with connector.CallContextOf set, the
// conversation id and args forwarded, and the main-space caller scope the manager enforces atomically.
func TestExtensionToolsServiceBoundary(t *testing.T) {
	f, s, base := guestService(t)
	ext := &extToolsBoundaryExt{guestExt: base}
	s.SetExtensions(ext)
	f.setSessions("server",
		proto.Session{SessionID: "ext-main", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "ext-health", Assistant: true, Space: SpaceHealth, Status: proto.StatusIdle},
	)
	ctx := context.Background()

	mainTools := s.sessionMCPTools(ctx, "server", "ext-main", true, false)
	if !slices.ContainsFunc(mainTools, func(t proto.Tool) bool { return t.Name == "extx_find" }) {
		t.Fatalf("the main-space list must contain extx_find: %v", extToolNames(mainTools))
	}
	healthTools := s.sessionMCPTools(ctx, "server", "ext-health", true, false)
	if slices.ContainsFunc(healthTools, func(t proto.Tool) bool { return t.Name == "extx_find" }) {
		t.Fatalf("the health-space list must not contain extx_find: %v", extToolNames(healthTools))
	}

	refused := s.mcpCall(ctx, "server", "ext-health", "extx_find", json.RawMessage(`{}`), true)
	if !refused.IsError || resultText(refused) != "extx_find is not offered in this conversation" {
		t.Fatalf("health-space call = %+v, want the main-space refusal", refused)
	}
	if len(ext.calls) != 0 {
		t.Fatalf("the refused health call must not reach the extension CallTool: %+v", ext.calls)
	}

	res := s.mcpCall(ctx, "server", "ext-main", "extx_find", json.RawMessage(`{"q":"notes"}`), true)
	if res.IsError {
		t.Fatalf("main-space ext tool call failed: %+v", res)
	}
	if len(ext.calls) != 1 {
		t.Fatalf("the main call must reach CallTool once, got %d calls: %+v", len(ext.calls), ext.calls)
	}
	call := ext.calls[0]
	if !call.hasCtx || call.cc.ConversationID != "ext-main" {
		t.Fatalf("the main call must carry CallContext with ConversationID ext-main: %+v", call)
	}
	if string(call.args) != `{"q":"notes"}` || !call.assistant {
		t.Fatalf("the main call must forward args and the assistant flag: args=%s assistant=%v", call.args, call.assistant)
	}
	if !call.hasScope || !call.scopeMain || call.scopeGuest {
		t.Fatalf("the main call must carry the main-space non-guest scope for the manager gate: hasScope=%v main=%v guest=%v", call.hasScope, call.scopeMain, call.scopeGuest)
	}
}

// TestExtensionToolsGuestOwnership authorizes a plain guest's persisted allowlist by CURRENT connector ownership: a
// granted name that now resolves only to an extension tool (the fake does not own it as a connector) is refused at
// guestRefuses and dropped from the guest list; a name still offered by a connector passes.
func TestExtensionToolsGuestOwnership(t *testing.T) {
	_, s, base := guestService(t)
	ext := &extToolsBoundaryExt{guestExt: base}
	s.SetExtensions(ext)
	ctx := context.Background()

	if err := s.guestSet(ctx, "server", "guest-stale", []string{"extx_find"}); err != nil {
		t.Fatal(err)
	}
	if res, refused := s.guestRefuses(ctx, "server", "guest-stale", "extx_find", true); !refused || !res.IsError || resultText(res) != "unknown tool extx_find" {
		t.Fatalf("a stale guest allowlist name now owned by an extension tool must be refused: res=%+v refused=%v", res, refused)
	}
	guestTools := s.sessionMCPTools(ctx, "server", "guest-stale", true, false)
	if slices.ContainsFunc(guestTools, func(t proto.Tool) bool { return t.Name == "extx_find" }) {
		t.Fatalf("the guest list must not include a name no longer currently connector-owned: %v", extToolNames(guestTools))
	}

	if err := s.guestSet(ctx, "server", "guest-ok", []string{"lark_agent_reply"}); err != nil {
		t.Fatal(err)
	}
	if res, refused := s.guestRefuses(ctx, "server", "guest-ok", "lark_agent_reply", true); refused {
		t.Fatalf("a guest-allowed name still offered by a connector must pass: %+v", res)
	}
}

// TestExtensionToolsChangedMovesCursor: the manager's MCPToolsChanged callback (Service.extensionToolsChanged, wired
// in main.go) rotates the assistant's tool-discovery cursor like every other list-change signal.
func TestExtensionToolsChangedMovesCursor(t *testing.T) {
	_, s, _ := guestService(t)
	cursor, changed := s.mcpChanges.Snapshot()
	s.extensionToolsChanged()
	select {
	case <-changed:
	default:
		t.Fatal("extensionToolsChanged did not close the previous watch channel")
	}
	next, _ := s.mcpChanges.Snapshot()
	if next == cursor {
		t.Fatal("extensionToolsChanged must rotate the mcpChanges cursor")
	}
}
