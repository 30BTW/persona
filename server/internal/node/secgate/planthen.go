package secgate

import (
	"cmp"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// PlanDenyMessage formats the denial message returned to a tool hook when ExitPlanMode is rejected.
func PlanDenyMessage(res proto.Resolution) string {
	if res.ReceiptMessage != "" {
		return res.ReceiptMessage
	}
	// Older manager: keep the legacy composition; current managers send the unified actor-attributed receipt.
	msg := "用户在手机上打回了这个计划。"
	if strings.TrimSpace(res.Feedback) != "" {
		msg += "修改意见：" + res.Feedback
	}
	return msg
}

// PrepareExitPlan populates an ExitPlanMode interaction card from tool_input and node plan state.
func PrepareExitPlan(raw []byte, ix *proto.Interaction, planThen string, selfEntered bool) {
	var p struct {
		Plan string `json:"plan"`
	}
	_ = json.Unmarshal(raw, &p)
	ix.Kind, ix.Plan, ix.PlanThen, ix.PlanSelfEntered = proto.IxPlan, p.Plan, planThen, selfEntered
}

// PlanAllowDecision builds the hook permission decision payload for an approved ExitPlanMode.
func PlanAllowDecision(toolInput []byte, mode string) map[string]any {
	var input map[string]any
	_ = json.Unmarshal(toolInput, &input)
	if input == nil {
		input = map[string]any{}
	}
	return map[string]any{
		"behavior":           "allow",
		"updatedInput":       input,
		"updatedPermissions": []any{map[string]any{"type": "setMode", "mode": mode, "destination": "session"}},
	}
}

// ExitPlanThen picks the post-approval permission mode recorded on an ExitPlanMode card.
// Read-only dispatches never inherit a writable/bypass mode.
func ExitPlanThen(readonly bool, planThen, appMode string) string {
	if readonly {
		return ""
	}
	if planThen != "" {
		return planThen
	}
	return proto.PlanAfterMode(appMode)
}

// ResolvedPlanAfterMode picks the post-plan mode after approval, validating every source through
// proto.PlanAfterMode and forcing default for read-only dispatches.
func ResolvedPlanAfterMode(ixPlanThen, resMode, fallback string, readonly bool) string {
	if readonly {
		return proto.ModeDefault
	}
	return cmp.Or(proto.PlanAfterMode(ixPlanThen), proto.PlanAfterMode(resMode), proto.PlanAfterMode(fallback), proto.ModeDefault)
}
