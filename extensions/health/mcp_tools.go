package main

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/devices"
)

// maxMCPEnvelopeBytes bounds a host-dispatched MCP call.
const maxMCPEnvelopeBytes = 4 << 20

func decodeMCPEnvelope(raw json.RawMessage, dst any) error {
	return strictJSONDecodeEnvelope(raw, dst, maxMCPEnvelopeBytes)
}

// The manager owns the device tools. The package declares its own tools.
// Both use the same admission and caller checks.
func (svc *service) mcpNamespace() ext.Handler {
	var names []string
	for _, tool := range devices.ToolCatalog() {
		names = append(names, tool.Name)
	}
	for _, tool := range about.Contributes.McpTools {
		names = append(names, string(tool.ID))
	}
	return ext.Methods{
		"call":     svc.admitMCP(svc.mcpCall),
		"describe": svc.admitMCP(svc.mcpDescribe),
		"do":       svc.admitMCP(svc.mcpDo),
	}.For(names...)
}

func (svc *service) mcpCall(ctx context.Context, raw json.RawMessage) (any, error) {
	var params wire.MCPToolCallParams
	if err := decodeMCPEnvelope(raw, &params); err != nil {
		return nil, &ext.Error{Code: "invalid_params", Message: "invalid mcp_tools envelope"}
	}
	caller, err := svc.boundToolCaller(string(params.ConversationID), devices.SourceTool)
	if err != nil {
		return nil, err
	}
	if tool, ok := healthMCPTool(params.Contribution); ok {
		if tool.Access != wire.MCPToolAccessRead || tool.Audience != wire.VisibleWriteAudienceReadOnly || !svc.offers(ext.MCPToolsNamespace, string(tool.ID)) {
			return nil, ext.NoContribution(string(tool.ID))
		}
		return svc.callHealthRead(ctx, params)
	}
	return svc.toolDispatcher().Dispatch(ctx, caller, "call", raw)
}

func (svc *service) mcpDescribe(ctx context.Context, raw json.RawMessage) (any, error) {
	var params wire.MCPToolCallParams
	if err := decodeMCPEnvelope(raw, &params); err != nil {
		return nil, &ext.Error{Code: "invalid_params", Message: "invalid mcp_tools envelope"}
	}
	caller, err := svc.boundToolCaller(string(params.ConversationID), devices.SourceTool)
	if err != nil {
		return nil, err
	}
	if tool, ok := healthMCPTool(params.Contribution); ok {
		if err := svc.requireHealthWrite(tool, caller); err != nil {
			return nil, err
		}
		preview, err := svc.runHealthWrite(ctx, params.Contribution, params.Args, false)
		if err != nil {
			return nil, err
		}
		return wire.MCPToolDescribeResult{Summary: preview.text}, nil
	}
	return svc.toolDispatcher().Dispatch(ctx, caller, "describe", raw)
}

func (svc *service) mcpDo(ctx context.Context, raw json.RawMessage) (any, error) {
	var params wire.MCPToolDoParams
	if err := decodeMCPEnvelope(raw, &params); err != nil {
		return nil, &ext.Error{Code: "invalid_params", Message: "invalid mcp_tools do envelope"}
	}
	caller, err := svc.boundApprovedToolCaller(string(params.ConversationID), string(params.RequestID))
	if err != nil {
		return nil, err
	}
	if tool, ok := healthMCPTool(params.Contribution); ok {
		if err := svc.requireHealthWrite(tool, caller); err != nil {
			return nil, err
		}
		if requestID := string(params.RequestID); strings.TrimSpace(requestID) != requestID {
			return nil, &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: "owner approval required"}
		}
		return svc.doHealthWrite(ctx, params)
	}
	return svc.toolDispatcher().Dispatch(ctx, caller, "do", raw)
}

func healthMCPTool(id wire.MCPToolName) (wire.MCPToolItem, bool) {
	for _, tool := range about.Contributes.McpTools {
		if tool.ID == id {
			return tool, true
		}
	}
	return wire.MCPToolItem{}, false
}

func (svc *service) requireHealthWrite(tool wire.MCPToolItem, caller devices.VerifiedCaller) error {
	if tool.Access != wire.MCPToolAccessWrite || tool.Audience != wire.VisibleWriteAudienceOwnerInternal || !svc.offers(ext.MCPToolsNamespace, string(tool.ID)) {
		return ext.NoContribution(string(tool.ID))
	}
	if id := caller.ConversationID(); id == "" || strings.TrimSpace(id) != id {
		return &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: "protected Health conversation required"}
	}
	return nil
}

// boundToolCaller reconstructs the trusted read/describe caller inside the
// handler from the init installation pin and the authenticated envelope.
func (svc *service) boundToolCaller(conversationID string, source devices.CallerSource) (devices.VerifiedCaller, error) {
	installation := svc.hostInstallationRef()
	if installation == "" {
		return devices.VerifiedCaller{}, &ext.Error{Code: "unavailable", Message: "health installation not initialized"}
	}
	caller, err := devices.BindCaller(installation, devices.HealthSpaceID, conversationID, source)
	if err != nil {
		return devices.VerifiedCaller{}, &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: "verified Health caller required"}
	}
	return caller, nil
}

func (svc *service) boundApprovedToolCaller(conversationID, requestID string) (devices.VerifiedCaller, error) {
	installation := svc.hostInstallationRef()
	if installation == "" {
		return devices.VerifiedCaller{}, &ext.Error{Code: "unavailable", Message: "health installation not initialized"}
	}
	caller, err := devices.BindApprovedCaller(installation, devices.HealthSpaceID,
		conversationID, devices.SourceTool, requestID)
	if err != nil {
		return devices.VerifiedCaller{}, &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: "owner approval required"}
	}
	return caller, nil
}

func (svc *service) toolDispatcher() *devices.Tools {
	dev := svc.currentDevices()
	if dev == nil {
		return nil
	}
	return dev.ToolDispatcher()
}
