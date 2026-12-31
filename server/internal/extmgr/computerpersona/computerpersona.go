// Package computerpersona holds the hub-side persona_native backend selection helpers for the cua extension: the
// deterministic cua/lcu/auto/persona_native decision and the model-facing refusal formatter that preserves helper
// codes such as ambiguous_target without falling back to another backend.
//
//persona:layer library
package computerpersona

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// Capability reports whether the node can serve want for the selected tool (the manager's computerCapable).
type Capability func(want string) bool

// Resolve computes the backend decision for configured and tool. It requires the control, arbiter and tool-specific
// capabilities (tree or batch) before persona_native is considered capable; an explicitly pinned persona_native that
// is unavailable or does not serve the tool returns FailClosed with an actionable reason.
func Resolve(configured, tool string, capable Capability, detected func() *proto.Computer) nodeproto.ComputerBackendDecision {
	controlCapable := capable(nodeproto.PersonaControlV1) && capable(nodeproto.PersonaHIDArbiterV1)
	switch tool {
	case "tree":
		controlCapable = controlCapable && capable(nodeproto.PersonaControlTreeV1)
	case "batch":
		controlCapable = controlCapable && capable(nodeproto.PersonaBatchV1)
	}
	detectedBackend := ""
	if c := detected(); c != nil {
		detectedBackend = c.Backend
	}
	return nodeproto.ResolveComputerCallBackendDecision(configured, tool, controlCapable, detectedBackend)
}

// RunUnsupported reports whether configured explicitly pins persona_native, which does not serve computer_run's
// legacy run_steps/run_script; those must fail closed instead of silently running cua/lcu.
func RunUnsupported(configured string) bool { return configured == nodeproto.PersonaControlBackend }

// State runs the persona_native semantic-tree path for computer_state. Explicit persona_native fails closed with
// failClosedReason; auto (native chosen) falls back to the legacy inspect path on unknown method. It returns
// handled=false only when auto should fall through to that legacy path.
func State(configured string, failClosed bool, failClosedReason string, shot bool, call func() (*proto.ComputerResult, error), render func(*proto.ComputerResult) proto.ToolResult) (proto.ToolResult, bool) {
	if configured == nodeproto.PersonaControlBackend && failClosed {
		return proto.TextResult(failClosedReason, true), true
	}
	res, err := call()
	if err != nil {
		if configured == nodeproto.PersonaControlBackend || !strings.Contains(err.Error(), "unknown method") {
			return proto.TextResult(err.Error(), true), true
		}
		return proto.ToolResult{}, false
	}
	if f := Failure(res); f != nil {
		return *f, true
	}
	if !shot {
		res.Image = nil
	}
	return render(res), true
}

// Failure turns a persona_native result whose JSON body carries ok:false into a model-facing error, preserving the
// helper's stable code (including ambiguous_target) and non-secret reason without falling back to another process or
// backend. It returns nil for a successful or non-persona_native result.
func Failure(r *proto.ComputerResult) *proto.ToolResult {
	if r == nil || len(r.Output) == 0 {
		return nil
	}
	var out struct {
		OK     *bool  `json:"ok"`
		Code   string `json:"code"`
		Reason string `json:"reason"`
	}
	if json.Unmarshal(r.Output, &out) != nil || out.OK == nil || *out.OK {
		return nil
	}
	code := out.Code
	if code == "" {
		code = "refused"
	}
	msg := "persona_native refused (" + code + ")"
	if out.Reason != "" {
		msg += ": " + out.Reason
	}
	res := proto.TextResult(msg, true)
	return &res
}
