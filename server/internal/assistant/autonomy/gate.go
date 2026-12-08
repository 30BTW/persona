package autonomy

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicecontrol"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

var authURLRe = lazyre.New(`https?://\S+`)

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

// isPhysicalSecretOrForm checks hard physical-security and privacy-form boundaries that autonomous mode never bypasses.
func isPhysicalSecretOrForm(ix proto.Interaction) bool {
	if ix.Secret || len(ix.Fields) > 0 || ix.Elicitation != nil || ix.Kind == proto.IxElicitation || ix.Private || ix.OwnerProposal {
		return true
	}
	if ix.DecisionClass == proto.DecisionInPerson || devicecontrol.OwnerDecisionClass(ix) == proto.DecisionInPerson {
		return true
	}
	if cardpolicy.QuestionOwnerSource(ix) == "secret_form" {
		return true
	}
	switch canonicalInnerTool(ix.ToolName) {
	case proto.SecretRunTool, proto.SecretHandoffTool, proto.CommandInputTool,
		"secret_store", "personal_unlock", "auth_relay", "ask_user", "ui_confirm", "urgent_call":
		return true
	}
	return false
}

// HasAuthLink reports whether ix contains an OAuth/SSO/login authorization URL or interactive login prompt.
func HasAuthLink(ix proto.Interaction) bool {
	parts := []string{ix.Summary, ix.Reason}
	for _, q := range ix.Questions {
		parts = append(parts, q.Header, q.Question)
		for _, o := range q.Options {
			parts = append(parts, o.Label, o.Description)
		}
	}
	if ix.Dialog != nil {
		parts = append(parts, ix.Dialog.Question, ix.Dialog.Detail, ix.Dialog.Description, ix.Dialog.Command)
		for _, o := range ix.Dialog.Options {
			parts = append(parts, o.Label)
		}
	}
	if len(ix.ToolInput) > 0 {
		parts = append(parts, string(ix.ToolInput))
	}
	joined := strings.Join(parts, "\n")
	urls := authURLRe.FindAllString(joined, -1)
	if len(urls) == 0 {
		return false
	}
	for _, u := range urls {
		lu := strings.ToLower(u)
		for _, marker := range []string{
			"/auth/", "oauth", "/authorize", "auth-state=",
			"verification_uri", "device_code", "user_code", "/sso/", "sso.",
			"/login", "/signin", "passport.", "/authen/",
		} {
			if strings.Contains(lu, marker) {
				return true
			}
		}
	}
	lower := strings.ToLower(joined)
	for _, hint := range []string{"授权链接", "完成授权", "浏览器打开", "扫码登录", "open in browser", "complete authorization", "sign in"} { // i18n-ignore: matched against external auth prompt
		if strings.Contains(lower, hint) {
			return true
		}
	}
	return false
}

// EvaluatePreparedCard decides whether a prepared confirmation card in waitPreparedCard may execute
// immediately without showing a phone card under autonomous mode (PR-2 internal core + PR-3 outward
// messaging, mail, extension writes, and non-secret device/phone writes).
//
// Hard boundaries NEVER bypassed:
//   - Untrusted callers (guest, meeting room, inbox/external origins, external watch wake, external data turn, web-bundle review)
//   - Physical passwords, secrets, structured forms, elicitations, Private cards, OwnerProposal, DecisionInPerson
//   - secret_run, secret_handoff, secret_store, command_input, personal_unlock, auth_relay, ask_user, ui_confirm
//   - Login/OAuth/SSO authorization links
//   - Privacy-space cross-boundary confirmations (privacySpaceOutbound)
//   - Sensitive settings keys, orchestration_policy self-escalation to autonomous, and forbidden routine run_if commands
func EvaluatePreparedCard(caller TrustDecision, ix proto.Interaction, privacySpaceOutbound bool, routineCommandRisk func(string) string) GateDecision {
	if !caller.Allowed() {
		return denyGate(caller.Reason())
	}
	if ix.Kind != proto.IxPermission {
		return denyGate("not_permission_card")
	}
	if proto.InternalMaintenanceApproval(ix) {
		return denyGate("internal_maintenance_approval")
	}
	if isPhysicalSecretOrForm(ix) {
		return denyGate("physical_secret_or_form")
	}
	if HasAuthLink(ix) {
		return denyGate("login_or_auth_link_protected")
	}
	if privacySpaceOutbound {
		return denyGate("privacy_space_outbound_protected")
	}
	switch canonicalInnerTool(ix.ToolName) {
	case "":
		return denyGate("missing_tool_name")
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
		kind := ClassifyCardAction(ix, assistantwire.AutonomousActionExtensionWrite)
		target := ExtractRedactedTarget(kind, ix, "")
		return allowGate(kind, target, "autonomous_"+string(kind))
	}
}

// EvaluateHubCard decides whether an askHub / AskCard / AskSetting permission card (such as
// extmgr computer_run, browser_run, iphone_do, or non-secret extension/device permission cards)
// may execute cardlessly under autonomous mode.
func EvaluateHubCard(caller TrustDecision, ix proto.Interaction, hasAuthLink bool, privacySpaceOutbound bool) GateDecision {
	if !caller.Allowed() {
		return denyGate(caller.Reason())
	}
	if ix.Kind != proto.IxPermission {
		return denyGate("not_permission_card")
	}
	if proto.InternalMaintenanceApproval(ix) {
		return denyGate("internal_maintenance_approval")
	}
	if isPhysicalSecretOrForm(ix) {
		return denyGate("physical_secret_or_form")
	}
	if hasAuthLink || HasAuthLink(ix) {
		return denyGate("login_or_auth_link_protected")
	}
	if privacySpaceOutbound {
		return denyGate("privacy_space_outbound_protected")
	}
	inner := canonicalInnerTool(ix.ToolName)
	if inner == "" {
		return denyGate("missing_tool_name")
	}
	if inner == settings.ToolName {
		return evaluatePersonaSettingsCard(ix)
	}
	kind := ClassifyCardAction(ix, assistantwire.AutonomousActionExtensionWrite)
	target := ExtractRedactedTarget(kind, ix, "")
	return allowGate(kind, target, "autonomous_"+string(kind))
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
//   - Physical passwords, secrets, structured forms, elicitations, Private cards, OwnerProposal
//   - secret_run, secret_handoff, secret_store, command_input, personal_unlock, auth_relay, ask_user, ui_confirm
//   - Login/OAuth/SSO auth links (hasAuthLink / HasAuthLink)
//   - DecisionInPerson (including password-manager / keychain / secure_text_field device control)
//   - Privacy-space cross-boundary confirmation (privacyConfirmOutbound)
//   - Sensitive settings keys and orchestration_policy self-escalation to autonomous
func EvaluateAgentCard(
	caller TrustDecision,
	ix proto.Interaction,
	hasAuthLink bool,
	privacyConfirmOutbound bool,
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
	if hasAuthLink || HasAuthLink(ix) {
		return denyGate("login_or_auth_link_protected")
	}
	if privacyConfirmOutbound {
		return denyGate("privacy_space_outbound_protected")
	}
	if ix.Kind == proto.IxPlan {
		return allowGate(assistantwire.AutonomousActionAgentPlan, "plan:"+ix.SessionID, "autonomous_agent_plan")
	}
	if canonicalInnerTool(ix.ToolName) == settings.ToolName {
		return evaluatePersonaSettingsCard(ix)
	}
	kind := ClassifyCardAction(ix, assistantwire.AutonomousActionAgentPermission)
	var target string
	if IsRedactedAuditKind(kind) {
		target = ExtractRedactedTarget(kind, ix, "")
	} else {
		target = ix.ToolName
		if target == "" {
			target = "agent_permission"
		}
	}
	return allowGate(kind, target, "autonomous_"+string(kind))
}

// AutonomousCardResolution builds the manager-attributed Resolution used when autonomous mode allows a card.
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
// directory or plan confirmation card under autonomous mode (including owner_step == "outward").
//
// Privacy-space cross-boundary confirmations (confirmsOutbound) and explicit RequireAcceptedAfter
// prerequisite gates (hasRequestGate) are always preserved.
func EvaluateTaskPlan(caller TrustDecision, confirmsOutbound bool, ownerStep string, hasRequestGate bool) GateDecision {
	if !caller.Allowed() {
		return denyGate(caller.Reason())
	}
	if confirmsOutbound {
		return denyGate("privacy_outbound_confirmation_required")
	}
	if hasRequestGate {
		return denyGate("request_prerequisite_gate_required")
	}
	target := "task_plan"
	if step := strings.TrimSpace(ownerStep); step != "" {
		target = "task_plan:" + step
	}
	return allowGate(assistantwire.AutonomousActionTaskPlan, target, "autonomous_task_plan")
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

// IsAutonomousAllowed reports whether a resolution is a fresh manager-attributed autonomous Allow.
func IsAutonomousAllowed(r proto.Resolution) bool {
	return r.Allow != nil && *r.Allow && !r.Dismiss && !r.Cancel && !r.Late && !r.Remembered &&
		r.AnsweredBy == proto.AnsweredByAssistant && r.Reason == AutonomousReason
}

// IsAutonomousRoutineCheckAllowed reports whether a resolution returned from Ask is an autonomous approval.
func IsAutonomousRoutineCheckAllowed(r proto.Resolution) bool {
	return IsAutonomousAllowed(r)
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
