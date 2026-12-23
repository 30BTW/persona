package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/codemode"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

type codeModeWriteHook struct {
	call func(context.Context, string, json.RawMessage) (proto.ToolResult, error)
}

func (h codeModeWriteHook) HandleWrite(ctx context.Context, req codemode.WriteRequest) (codemode.WriteResult, error) {
	res, err := h.call(ctx, req.Tool(), req.Args())
	if code, message := codeWriteFailure(res, err); code != "" {
		return codemode.WriteDenied(code, message), nil
	}
	if res.PendingApproval != nil {
		payload, _ := json.Marshal(res.PendingApproval)
		return codemode.WritePending("pending", "The write is awaiting approval.", payload), nil
	}
	return codemode.WriteExecuted(extractToolResultPayload(res)), nil
}

func (h codeModeWriteHook) HandlePlan(ctx context.Context, req codemode.PlanRequest) (codemode.PlanResult, error) {
	type planItem struct {
		Tool   string          `json:"tool"`
		Input  json.RawMessage `json:"input"`
		Reason string          `json:"reason,omitempty"`
	}
	items := make([]planItem, 0, len(req.Items()))
	for _, item := range req.Items() {
		items = append(items, planItem{Tool: item.Tool(), Input: item.Args(), Reason: item.Reason()})
	}
	args, err := json.Marshal(struct {
		Items   []planItem `json:"items"`
		Summary string     `json:"summary,omitempty"`
	}{items, req.Summary()})
	if err != nil {
		return codemode.PlanDenied("invalid_plan", "The plan could not be encoded."), nil
	}
	res, err := h.call(ctx, "owner_action_prepare", args)
	if code, message := codeWriteFailure(res, err); code != "" {
		return codemode.PlanDenied(code, message), nil
	}
	if res.PendingApproval != nil {
		payload, _ := json.Marshal(res.PendingApproval)
		return codemode.PlanPending("pending", "The plan is awaiting approval.", payload), nil
	}
	return codemode.PlanPrepared(extractToolResultPayload(res)), nil
}

func (h codeModeWriteHook) HandlePlanStatus(ctx context.Context, id string) (json.RawMessage, error) {
	args, _ := json.Marshal(map[string]string{"plan_id": id})
	res, err := h.call(ctx, "owner_action_prepare", args)
	if code, message := codeWriteFailure(res, err); code != "" {
		return nil, codemode.NewCodedError(code, message)
	}
	return extractToolResultPayload(res), nil
}

func codeWriteFailure(result proto.ToolResult, err error) (string, string) {
	if errors.Is(err, nodeclient.ErrNoNode) {
		return "unavailable", "Persona node is not reachable."
	}
	if err != nil {
		return "write_result_unknown", "The write outcome is uncertain. Check its effect before retrying."
	}
	if !result.IsError {
		return "", ""
	}
	if code := strings.TrimSpace(result.ErrorKind); code != "" {
		return code, extractToolResultText(result)
	}
	return "write_result_unknown", "The write did not return a confirmed result. Check its effect before retrying. " + extractToolResultText(result)
}
