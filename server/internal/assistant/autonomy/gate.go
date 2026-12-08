package autonomy

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// GateDecision is the outcome of a core-action autonomous cardless gate check.
type GateDecision struct {
	allowed    bool
	actionKind assistantwire.AutonomousActionKind
	reason     string
	target     string
}

// Allowed reports whether the action may execute without an owner confirmation card.
func (d GateDecision) Allowed() bool { return d.allowed }

// ActionKind returns the structured audit action kind when Allowed is true.
func (d GateDecision) ActionKind() assistantwire.AutonomousActionKind { return d.actionKind }

// Reason explains why the gate allowed or refused cardless execution.
func (d GateDecision) Reason() string { return d.reason }

// Target names the logical target extracted for structured auditing.
func (d GateDecision) Target() string { return d.target }

func denyGate(reason string) GateDecision {
	return GateDecision{allowed: false, reason: reason}
}

func allowGate(kind assistantwire.AutonomousActionKind, target, reason string) GateDecision {
	return GateDecision{
		allowed:    true,
		actionKind: kind,
		target:     strings.TrimSpace(target),
		reason:     reason,
	}
}

// isPhysicalSecretOrForm checks hard physical-security boundaries that autonomous mode never bypasses.
func isPhysicalSecretOrForm(ix proto.Interaction) bool {
	if ix.Secret || len(ix.Fields) > 0 || ix.Elicitation != nil || ix.Kind == proto.IxElicitation || ix.Private {
		return true
	}
	switch ix.ToolName {
	case proto.SecretRunTool, proto.SecretHandoffTool, proto.CommandInputTool:
		return true
	}
	return false
}

// EvaluatePreparedCard decides whether a prepared confirmation card in waitPreparedCard may execute
// immediately without showing a phone card under autonomous mode (PR-2 internal core scope).
//
// Allowed PR-2 internal tools (strict allowlist):
//   - persona_settings (single and batch, non-sensitive, non-escalating)
//   - schedule_followup
//   - schedule_routine (including run_if when command is not forbidden)
//   - watch_source
//   - repository_add
//   - external_sources_write
//   - subscription_save
//
// Outward messages, extension connectors, device control, secret forms, and policy self-escalation
// are always refused here.
func EvaluatePreparedCard(caller TrustDecision, ix proto.Interaction, routineCommandRisk func(string) string) GateDecision {
	if !caller.Allowed() {
		return denyGate(caller.Reason())
	}
	if ix.Kind != proto.IxPermission {
		return denyGate("not_permission_card")
	}
	if isPhysicalSecretOrForm(ix) {
		return denyGate("physical_secret_or_form")
	}
	if ix.OutwardWrite {
		return denyGate("outward_write_out_of_pr2_scope")
	}
	switch ix.ToolName {
	case settings.ToolName:
		return evaluatePersonaSettingsCard(ix)
	case "schedule_followup":
		return allowGate(assistantwire.AutonomousActionScheduleFollowup, extractScheduleTarget(ix.ToolInput), "autonomous_schedule_followup")
	case "schedule_routine":
		if cmd := extractRoutineRunIfCommand(ix.ToolInput); cmd != "" && routineCommandRisk != nil && routineCommandRisk(cmd) == "forbidden" {
			return denyGate("forbidden_routine_check_command")
		}
		return allowGate(assistantwire.AutonomousActionScheduleRoutine, extractScheduleTarget(ix.ToolInput), "autonomous_schedule_routine")
	case "watch_source":
		return allowGate(assistantwire.AutonomousActionWatchSource, extractWatchTarget(ix.ToolInput), "autonomous_watch_source")
	case "repository_add":
		return allowGate(assistantwire.AutonomousActionRepositoryAdd, extractRepositoryTarget(ix.ToolInput), "autonomous_repository_add")
	case "external_sources_write":
		return allowGate(assistantwire.AutonomousActionExternalSources, extractExternalSourceTarget(ix.ToolInput), "autonomous_external_sources_write")
	case "subscription_save":
		return allowGate(assistantwire.AutonomousActionSubscriptionSave, extractSubscriptionTarget(ix.ToolInput), "autonomous_subscription_save")
	default:
		return denyGate("tool_not_in_autonomous_core_scope")
	}
}

type settingsCardPayload struct {
	Action   string                `json:"action"`
	Key      string                `json:"key"`
	Value    json.RawMessage       `json:"value"`
	After    string                `json:"after"`
	Redacted bool                  `json:"redacted"`
	Changes  []settingsCardPayload `json:"changes"`
}

func evaluatePersonaSettingsCard(ix proto.Interaction) GateDecision {
	var payload settingsCardPayload
	if len(ix.ToolInput) > 0 {
		if err := json.Unmarshal(ix.ToolInput, &payload); err != nil {
			return denyGate("unparseable_settings_payload")
		}
	}
	checkItem := func(it settingsCardPayload) string {
		if it.Redacted || settings.SensitiveKey(it.Key) {
			return "sensitive_setting_protected"
		}
		if it.Key == settings.OrchestrationPolicyKey {
			var next string
			if len(it.Value) > 0 && json.Unmarshal(it.Value, &next) == nil && settings.NormalizeOrchestrationPolicy(next) == settings.OrchestrationAutonomous {
				return "orchestration_policy_escalation_forbidden"
			}
			if strings.TrimSpace(it.After) == settings.OrchestrationAutonomous {
				return "orchestration_policy_escalation_forbidden"
			}
		}
		return ""
	}
	if payload.Action == settings.BatchAction && len(payload.Changes) > 0 {
		keys := make([]string, 0, len(payload.Changes))
		for _, ch := range payload.Changes {
			if reason := checkItem(ch); reason != "" {
				return denyGate(reason)
			}
			if ch.Key != "" {
				keys = append(keys, ch.Key)
			}
		}
		return allowGate(assistantwire.AutonomousActionPersonaSettingsBatch, strings.Join(keys, ","), "autonomous_persona_settings_batch")
	}
	if reason := checkItem(payload); reason != "" {
		return denyGate(reason)
	}
	target := payload.Key
	if target == "" {
		target = settings.ToolName
	}
	return allowGate(assistantwire.AutonomousActionPersonaSettings, target, "autonomous_persona_settings")
}

// EvaluateAgentCard decides whether an Agent tool permission card (IxPermission) or plan approval
// card (IxPlan) may be auto-approved without prompting the owner under autonomous mode.
//
// Hard boundaries NEVER bypassed:
//   - Physical passwords, secrets, structured forms, elicitations, private cards
//   - secret_run, secret_handoff, command_input, ask_user (personal_unlock/login/second_factor)
//   - Login/OAuth/SSO auth links (hasAuthLink)
//   - Outward/external-message/extension/device-control boundaries (reserved for PR-3)
func EvaluateAgentCard(
	caller TrustDecision,
	ix proto.Interaction,
	hasAuthLink bool,
	confirmsOutbound bool,
	isExternalOutboundTool func(proto.Interaction) bool,
) GateDecision {
	if !caller.Allowed() {
		return denyGate(caller.Reason())
	}
	if ix.Kind != proto.IxPermission && ix.Kind != proto.IxPlan {
		return denyGate("not_agent_permission_or_plan")
	}
	if isPhysicalSecretOrForm(ix) {
		return denyGate("physical_secret_or_form")
	}
	if hasAuthLink {
		return denyGate("login_or_auth_link_protected")
	}
	if ix.ToolName == "ask_user" || cardpolicy.QuestionOwnerSource(ix) == "secret_form" {
		return denyGate("personal_unlock_or_secret_protected")
	}
	switch ix.ToolName {
	case "confirm_outbound", "device_control", "personal_unlock", "auth_relay":
		return denyGate("protected_or_out_of_pr2_tool")
	}
	if ix.DecisionClass == proto.DecisionInPerson || ix.DecisionClass == proto.DecisionOutward {
		return denyGate("decision_class_protected")
	}
	if ix.OutwardWrite || confirmsOutbound {
		return denyGate("outward_boundary_reserved_for_pr3")
	}
	if isExternalOutboundTool != nil && isExternalOutboundTool(ix) {
		return denyGate("external_outbound_tool_reserved_for_pr3")
	}
	if ix.Kind == proto.IxPlan {
		return allowGate(assistantwire.AutonomousActionAgentPlan, "plan:"+ix.SessionID, "autonomous_agent_plan")
	}
	target := ix.ToolName
	if target == "" {
		target = "agent_permission"
	}
	return allowGate(assistantwire.AutonomousActionAgentPermission, target, "autonomous_agent_permission")
}

// AutonomousCardResolution builds the manager-attributed Resolution used when EvaluateAgentCard allows a card.
func AutonomousCardResolution(kind string) proto.Resolution {
	yes := true
	r := proto.Resolution{
		AnsweredBy: proto.AnsweredByAssistant,
		Reason:     AutonomousReason,
	}
	if kind == proto.IxPlan {
		r.Approve = &yes
		r.Mode = "default"
		return r
	}
	r.Allow = &yes
	return r
}

// EvaluateTaskPlan decides whether task_plan may launch directly in any valid directory without a
// directory or plan confirmation card under autonomous mode.
//
// Privacy/sensitive-space outbound confirmations, explicit outward owner_step (PR-3 boundary),
// and explicit RequireAcceptedAfter prerequisite gates are preserved.
func EvaluateTaskPlan(caller TrustDecision, confirmsOutbound bool, ownerStep string, hasRequestGate bool) GateDecision {
	if !caller.Allowed() {
		return denyGate(caller.Reason())
	}
	if confirmsOutbound {
		return denyGate("privacy_outbound_confirmation_required")
	}
	if ownerStep == "outward" {
		return denyGate("outward_owner_step_reserved_for_pr3")
	}
	if hasRequestGate {
		return denyGate("request_prerequisite_gate_required")
	}
	return allowGate(assistantwire.AutonomousActionTaskPlan, "task_plan", "autonomous_task_plan")
}

// EvaluateParkWatch decides whether a non-forbidden park_watch command may execute without an approval card.
func EvaluateParkWatch(caller TrustDecision, risk, machine, command string) GateDecision {
	if !caller.Allowed() {
		return denyGate(caller.Reason())
	}
	if strings.TrimSpace(risk) == "forbidden" {
		return denyGate("forbidden_park_watch_command")
	}
	target := strings.TrimSpace(machine)
	if cmd := strings.TrimSpace(command); cmd != "" {
		if target != "" {
			target += ":" + clipRunes(oneLine(cmd), 80)
		} else {
			target = clipRunes(oneLine(cmd), 80)
		}
	}
	return allowGate(assistantwire.AutonomousActionParkWatch, target, "autonomous_park_watch")
}

// EvaluateRoutineCheck decides whether a schedule_routine run_if command may be approved without a card.
func EvaluateRoutineCheck(caller TrustDecision, command string, riskFn func(string) string) GateDecision {
	if !caller.Allowed() {
		return denyGate(caller.Reason())
	}
	cmd := strings.TrimSpace(command)
	if cmd == "" {
		return denyGate("empty_routine_check_command")
	}
	if riskFn != nil && riskFn(cmd) == "forbidden" {
		return denyGate("forbidden_routine_check_command")
	}
	return allowGate(assistantwire.AutonomousActionRoutineCheck, clipRunes(oneLine(cmd), 80), "autonomous_routine_check")
}

// IsAutonomousRoutineCheckAllowed reports whether a resolution returned from Ask is an autonomous approval.
func IsAutonomousRoutineCheckAllowed(r proto.Resolution) bool {
	return r.Allow != nil && *r.Allow && !r.Dismiss && !r.Cancel && !r.Late && !r.Remembered &&
		r.AnsweredBy == proto.AnsweredByAssistant && r.Reason == AutonomousReason
}

func extractScheduleTarget(raw json.RawMessage) string {
	var in struct {
		Action string `json:"action"`
		Task   struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"task"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return "schedule"
	}
	parts := []string{}
	if in.Action != "" {
		parts = append(parts, in.Action)
	}
	if in.Task.ID != "" {
		parts = append(parts, in.Task.ID)
	} else if in.Task.Title != "" {
		parts = append(parts, clipRunes(oneLine(in.Task.Title), 60))
	}
	if len(parts) == 0 {
		return "schedule"
	}
	return strings.Join(parts, ":")
}

func extractRoutineRunIfCommand(raw json.RawMessage) string {
	var in struct {
		Task struct {
			RunIf *struct {
				Command string `json:"command"`
			} `json:"run_if"`
		} `json:"task"`
		Command string `json:"command"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return ""
	}
	if in.Task.RunIf != nil && strings.TrimSpace(in.Task.RunIf.Command) != "" {
		return strings.TrimSpace(in.Task.RunIf.Command)
	}
	return strings.TrimSpace(in.Command)
}

func extractWatchTarget(raw json.RawMessage) string {
	var in struct {
		Action  string `json:"action"`
		WatchID string `json:"watch_id"`
		Watch   struct {
			Title string `json:"title"`
		} `json:"watch"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return "watch_source"
	}
	if in.WatchID != "" {
		return in.Action + ":" + in.WatchID
	}
	if in.Watch.Title != "" {
		return in.Action + ":" + clipRunes(oneLine(in.Watch.Title), 60)
	}
	if in.Action != "" {
		return "watch_source:" + in.Action
	}
	return "watch_source"
}

func extractRepositoryTarget(raw json.RawMessage) string {
	var in struct {
		Name string `json:"name"`
		URL  string `json:"url"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return "repository_add"
	}
	if in.URL != "" {
		return clipRunes(oneLine(in.URL), 100)
	}
	if in.Name != "" {
		return clipRunes(oneLine(in.Name), 80)
	}
	return "repository_add"
}

func extractExternalSourceTarget(raw json.RawMessage) string {
	var in struct {
		Change struct {
			Action string `json:"action"`
			ID     string `json:"binding_id"`
		} `json:"change"`
	}
	if json.Unmarshal(raw, &in) != nil || in.Change.Action == "" {
		return "external_sources_write"
	}
	if in.Change.ID != "" {
		return in.Change.Action + ":" + in.Change.ID
	}
	return in.Change.Action
}

func extractSubscriptionTarget(raw json.RawMessage) string {
	var in struct {
		Action       string `json:"action"`
		Subscription string `json:"subscription"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return "subscription_save"
	}
	if in.Action != "" && in.Subscription != "" {
		return in.Action + ":" + clipRunes(oneLine(in.Subscription), 60)
	}
	if in.Action != "" {
		return "subscription_save:" + in.Action
	}
	return "subscription_save"
}
