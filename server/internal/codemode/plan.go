package codemode

import (
	"context"
	"encoding/json"
	"strings"
)

const (
	MaxPlanItems = 20
	MaxPlanBytes = 256 * 1024
)

// PlanRequest is a validated, ordered collection of write intents. The host
// decides how to prepare the exact card and keeps the original tool gates.
type PlanRequest struct {
	summary string
	items   []WriteRequest
}

func (p PlanRequest) Summary() string { return p.summary }

func (p PlanRequest) Items() []WriteRequest {
	out := make([]WriteRequest, len(p.items))
	for i, item := range p.items {
		out[i] = WriteRequest{tool: item.tool, args: item.Args(), reason: item.reason, access: item.access}
	}
	return out
}

// NewPlanRequest is useful to hosts and focused tests that prepare a plan
// without going through the JavaScript surface.
func NewPlanRequest(summary string, items []WriteRequest) PlanRequest {
	out := make([]WriteRequest, len(items))
	for i, item := range items {
		out[i] = WriteRequest{tool: strings.TrimSpace(item.tool), args: item.Args(), reason: strings.TrimSpace(item.reason), access: item.access}
	}
	return PlanRequest{summary: strings.TrimSpace(summary), items: out}
}

const (
	planKindDenied   = 0
	planKindPrepared = 1
	planKindPending  = 2
)

// PlanResult is the bounded result returned by a host plan hook.
type PlanResult struct {
	kind    int
	status  string
	code    string
	message string
	payload json.RawMessage
}

func PlanPrepared(payload json.RawMessage) PlanResult {
	return PlanResult{kind: planKindPrepared, payload: cloneRaw(payload)}
}

func PlanPending(status, message string, payload json.RawMessage) PlanResult {
	return PlanResult{kind: planKindPending, status: strings.TrimSpace(status), message: strings.TrimSpace(message), payload: cloneRaw(payload)}
}

func PlanDenied(code, message string) PlanResult {
	return PlanResult{kind: planKindDenied, code: strings.TrimSpace(code), message: strings.TrimSpace(message)}
}

// PlanHook prepares the exact plan through the host's existing approval and
// audit chain. It never receives a permission to invent or rewrite a tool call.
type PlanHook interface {
	HandlePlan(context.Context, PlanRequest) (PlanResult, error)
}

type PlanStatusHook interface {
	HandlePlanStatus(context.Context, string) (json.RawMessage, error)
}

type PlanHookFunc func(context.Context, PlanRequest) (PlanResult, error)

func (f PlanHookFunc) HandlePlan(ctx context.Context, req PlanRequest) (PlanResult, error) {
	return f(ctx, req)
}

func cloneRaw(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	return append(json.RawMessage(nil), raw...)
}
