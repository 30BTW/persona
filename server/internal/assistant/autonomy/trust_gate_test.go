package autonomy

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestEvaluateCallerThreeTierAndTrustMatrix(t *testing.T) {
	// 1. Non-autonomous tiers always fail closed even for verified main conversation.
	for _, policy := range []string{"", settings.OrchestrationGuided, settings.OrchestrationModelLed, "unknown_future_tier"} {
		dec := EvaluateCaller(NewCallerContext(policy, "srv", "main-1").WithRoles(true, false, false, false))
		if dec.Allowed() || dec.Reason() != "policy_not_autonomous" {
			t.Fatalf("policy=%q: got allowed=%v reason=%q, want denied policy_not_autonomous", policy, dec.Allowed(), dec.Reason())
		}
	}

	// 2. Trusted internal session-chain roles under autonomous mode.
	roleCases := []struct {
		name               string
		main, lead, bg, st bool
		wantRole           assistantwire.AutonomousCallerRole
	}{
		{"main", true, false, false, false, assistantwire.AutonomousCallerMain},
		{"direction_leader", false, true, false, false, assistantwire.AutonomousCallerDirectionLeader},
		{"background_supervisor", false, false, true, false, assistantwire.AutonomousCallerBackgroundSupervisor},
		{"supervised_task", false, false, false, true, assistantwire.AutonomousCallerSupervisedTask},
		{"priority_main_over_leader", true, true, true, true, assistantwire.AutonomousCallerMain},
	}
	for _, tc := range roleCases {
		t.Run("allow_"+tc.name, func(t *testing.T) {
			dec := EvaluateCaller(NewCallerContext(settings.OrchestrationAutonomous, "srv", "sess-1").
				WithRoles(tc.main, tc.lead, tc.bg, tc.st))
			if !dec.Allowed() || dec.Role() != tc.wantRole {
				t.Fatalf("got allowed=%v role=%q reason=%q, want allowed=true role=%q", dec.Allowed(), dec.Role(), dec.Reason(), tc.wantRole)
			}
		})
	}

	// 3. Untrusted sources MUST NEVER inherit autonomous cardless authority even if role flags are set.
	untrustedCases := []struct {
		name   string
		ctx    CallerContext
		reason string
	}{
		{
			name:   "missing_machine",
			ctx:    NewCallerContext(settings.OrchestrationAutonomous, "", "main-1").WithRoles(true, false, false, false),
			reason: "unauthenticated_caller",
		},
		{
			name:   "missing_session",
			ctx:    NewCallerContext(settings.OrchestrationAutonomous, "srv", "").WithRoles(true, false, false, false),
			reason: "unauthenticated_caller",
		},
		{
			name:   "unauthenticated_flag",
			ctx:    NewCallerContext(settings.OrchestrationAutonomous, "srv", "main-1").WithUnauthenticated(true).WithRoles(true, false, false, false),
			reason: "unauthenticated_caller",
		},
		{
			name:   "trust_verification_error_fail_closed",
			ctx:    NewCallerContext(settings.OrchestrationAutonomous, "srv", "main-1").WithTrustVerificationError(true).WithRoles(true, false, false, false),
			reason: "trust_verification_unavailable",
		},
		{
			name:   "web_bundle_review",
			ctx:    NewCallerContext(settings.OrchestrationAutonomous, "srv", "web_bundle_review:1").WithWebBundleReview(true).WithRoles(true, false, false, false),
			reason: "web_bundle_review_session",
		},
		{
			name:   "guest_session",
			ctx:    NewCallerContext(settings.OrchestrationAutonomous, "srv", "guest-1").WithGuest(true).WithRoles(true, false, false, false),
			reason: "guest_session",
		},
		{
			name:   "external_watch_wake_turn",
			ctx:    NewCallerContext(settings.OrchestrationAutonomous, "srv", "main-1").WithExternalWatchWake(true).WithRoles(true, false, false, false),
			reason: "external_watch_wake_turn",
		},
		{
			name:   "external_origin_inbox_or_ext",
			ctx:    NewCallerContext(settings.OrchestrationAutonomous, "srv", "main-1").WithExternalOrigin(true).WithRoles(true, false, false, false),
			reason: "external_origin_session",
		},
		{
			name:   "external_data_turn",
			ctx:    NewCallerContext(settings.OrchestrationAutonomous, "srv", "lead-1").WithExternalDataTurn(true).WithRoles(false, true, false, false),
			reason: "external_data_turn",
		},
		{
			name:   "ordinary_untrusted_role",
			ctx:    NewCallerContext(settings.OrchestrationAutonomous, "srv", "standalone-agent").WithRoles(false, false, false, false),
			reason: "untrusted_caller_role",
		},
	}
	for _, tc := range untrustedCases {
		t.Run("deny_"+tc.name, func(t *testing.T) {
			dec := EvaluateCaller(tc.ctx)
			if dec.Allowed() || dec.Reason() != tc.reason {
				t.Fatalf("got allowed=%v reason=%q, want denied reason=%q", dec.Allowed(), dec.Reason(), tc.reason)
			}
		})
	}
}

func TestEvaluatePreparedCardCoreAllowlistAndRedlines(t *testing.T) {
	trustedMain := EvaluateCaller(NewCallerContext(settings.OrchestrationAutonomous, "srv", "main-1").WithRoles(true, false, false, false))
	untrustedGuest := EvaluateCaller(NewCallerContext(settings.OrchestrationAutonomous, "srv", "guest-1").WithGuest(true).WithRoles(true, false, false, false))
	riskFn := func(cmd string) string { r, _ := ClassifyParkWatchCommand(cmd); return r }

	// Allowed PR-2 internal core tools.
	allowedCases := []struct {
		name     string
		ix       proto.Interaction
		wantKind assistantwire.AutonomousActionKind
	}{
		{
			name: "persona_settings_single",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: settings.ToolName,
				ToolInput: json.RawMessage(`{"key":"assistant.task_lessons","action":"set","value":true}`),
			},
			wantKind: assistantwire.AutonomousActionPersonaSettings,
		},
		{
			name: "persona_settings_downgrade_allowed",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: settings.ToolName,
				ToolInput: json.RawMessage(`{"key":"assistant.orchestration_policy","action":"set","value":"model_led"}`),
			},
			wantKind: assistantwire.AutonomousActionPersonaSettings,
		},
		{
			name: "persona_settings_batch",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: settings.ToolName,
				ToolInput: json.RawMessage(`{"action":"batch","changes":[{"key":"assistant.task_lessons","action":"set","value":true},{"key":"assistant.kb_topics","action":"set","value":false}]}`),
			},
			wantKind: assistantwire.AutonomousActionPersonaSettingsBatch,
		},
		{
			name: "schedule_followup",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "schedule_followup",
				ToolInput: json.RawMessage(`{"action":"create","task":{"title":"Nightly check"}}`),
			},
			wantKind: assistantwire.AutonomousActionScheduleFollowup,
		},
		{
			name: "schedule_routine_with_safe_run_if",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "schedule_routine",
				ToolInput: json.RawMessage(`{"action":"create","task":{"title":"PR sweep","run_if":{"command":"gh pr view 123"}}}`),
			},
			wantKind: assistantwire.AutonomousActionScheduleRoutine,
		},
		{
			name: "watch_source",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "watch_source",
				ToolInput: json.RawMessage(`{"action":"create","watch":{"title":"Release alert"}}`),
			},
			wantKind: assistantwire.AutonomousActionWatchSource,
		},
		{
			name: "repository_add",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "repository_add",
				ToolInput: json.RawMessage(`{"name":"persona","url":"https://github.com/org/repo"}`),
			},
			wantKind: assistantwire.AutonomousActionRepositoryAdd,
		},
		{
			name: "external_sources_write",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "external_sources_write",
				ToolInput: json.RawMessage(`{"change":{"action":"create_binding"}}`),
			},
			wantKind: assistantwire.AutonomousActionExternalSources,
		},
		{
			name: "subscription_save",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "subscription_save",
				ToolInput: json.RawMessage(`{"action":"create","subscription":"rss"}`),
			},
			wantKind: assistantwire.AutonomousActionSubscriptionSave,
		},
	}
	for _, tc := range allowedCases {
		t.Run("allow_"+tc.name, func(t *testing.T) {
			dec := EvaluatePreparedCard(trustedMain, tc.ix, riskFn)
			if !dec.Allowed() || dec.ActionKind() != tc.wantKind {
				t.Fatalf("got allowed=%v kind=%q reason=%q, want allowed=true kind=%q", dec.Allowed(), dec.ActionKind(), dec.Reason(), tc.wantKind)
			}
			// Same card MUST be denied for untrusted caller.
			if u := EvaluatePreparedCard(untrustedGuest, tc.ix, riskFn); u.Allowed() {
				t.Fatalf("untrusted guest must be denied for %s", tc.name)
			}
		})
	}

	// Hard red lines and PR-3 out-of-scope tools MUST be denied even for trusted main under autonomous.
	deniedCases := []struct {
		name string
		ix   proto.Interaction
	}{
		{
			name: "self_escalation_single",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: settings.ToolName,
				ToolInput: json.RawMessage(`{"key":"assistant.orchestration_policy","action":"set","value":"autonomous"}`),
			},
		},
		{
			name: "self_escalation_batch",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: settings.ToolName,
				ToolInput: json.RawMessage(`{"action":"batch","changes":[{"key":"assistant.task_lessons","action":"set","value":true},{"key":"assistant.orchestration_policy","action":"set","value":"autonomous"}]}`),
			},
		},
		{
			name: "sensitive_mail_accounts",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: settings.ToolName,
				ToolInput: json.RawMessage(`{"key":"mail.accounts","action":"add","redacted":true}`),
			},
		},
		{
			name: "secret_fields_form",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: settings.ToolName,
				Fields: []proto.Field{{Key: "password", Secret: true}},
			},
		},
		{
			name: "secret_flag",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: settings.ToolName, Secret: true,
			},
		},
		{
			name: "private_device_pref",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: settings.ToolName, Private: true,
			},
		},
		{
			name: "secret_run_tool",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: proto.SecretRunTool,
			},
		},
		{
			name: "schedule_routine_forbidden_run_if",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "schedule_routine",
				ToolInput: json.RawMessage(`{"action":"create","task":{"title":"Steal","run_if":{"command":"cat ~/.persona/hub.json"}}}`),
			},
		},
		{
			name: "confirm_outbound_reserved_for_pr3",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "confirm_outbound",
			},
		},
		{
			name: "outward_write_flag_reserved_for_pr3",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: settings.ToolName, OutwardWrite: true,
			},
		},
		{
			name: "external_connector_tool_reserved_for_pr3",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "mcp__feishu__send_message",
			},
		},
		{
			name: "device_control_reserved_for_pr3",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "device_control",
			},
		},
	}
	for _, tc := range deniedCases {
		t.Run("deny_"+tc.name, func(t *testing.T) {
			dec := EvaluatePreparedCard(trustedMain, tc.ix, riskFn)
			if dec.Allowed() {
				t.Fatalf("expected denial for %s, got allowed (%s)", tc.name, dec.Reason())
			}
		})
	}
}

func TestEvaluateAgentCardPermissionsPlanAndPhysicalBoundary(t *testing.T) {
	trustedTask := EvaluateCaller(NewCallerContext(settings.OrchestrationAutonomous, "srv", "worker-1").WithRoles(false, false, false, true))

	// Local coding tools + plan cards are auto-approved.
	for _, ix := range []proto.Interaction{
		{Kind: proto.IxPermission, ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"go test ./..."}`)},
		{Kind: proto.IxPermission, ToolName: "Edit", ToolInput: json.RawMessage(`{"file_path":"/repo/a.go"}`)},
		{Kind: proto.IxPermission, ToolName: "Write"},
		{Kind: proto.IxPermission, ToolName: "File /repo/main.go"},
		{Kind: proto.IxPermission, ToolName: "mcp__persona__task_plan"},
		{Kind: proto.IxPermission, ToolName: "mcp__github__get_pr"},
		{Kind: proto.IxPlan, SessionID: "worker-1", Plan: "Step 1: edit\nStep 2: test"},
	} {
		dec := EvaluateAgentCard(trustedTask, ix, false, false, IsExternalOutboundAgentTool)
		if !dec.Allowed() {
			t.Fatalf("expected auto-approval for kind=%s tool=%s, got denied (%s)", ix.Kind, ix.ToolName, dec.Reason())
		}
		res := AutonomousCardResolution(ix.Kind)
		if res.AnsweredBy != proto.AnsweredByAssistant || res.Reason != AutonomousReason {
			t.Fatalf("unexpected resolution provenance: %+v", res)
		}
		if ix.Kind == proto.IxPlan {
			if res.Approve == nil || !*res.Approve || res.Mode != "default" {
				t.Fatalf("unexpected plan resolution: %+v", res)
			}
		} else if res.Allow == nil || !*res.Allow {
			t.Fatalf("unexpected permission resolution: %+v", res)
		}
	}

	// Physical passwords, unlocks, logins, forms, and PR-3 external outbound/phone tools MUST remain manual.
	blockedCases := []struct {
		name             string
		ix               proto.Interaction
		hasAuthLink      bool
		confirmsOutbound bool
	}{
		{"secret_run", proto.Interaction{Kind: proto.IxPermission, ToolName: proto.SecretRunTool}, false, false},
		{"secret_handoff", proto.Interaction{Kind: proto.IxPermission, ToolName: proto.SecretHandoffTool}, false, false},
		{"secret_flag", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", Secret: true}, false, false},
		{"password_field", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", Fields: []proto.Field{{Key: "password", Secret: true}}}, false, false},
		{"elicitation", proto.Interaction{Kind: proto.IxPermission, ToolName: "mcp__auth__login", Elicitation: &proto.Elicitation{}}, false, false},
		{"private_card", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", Private: true}, false, false},
		{"personal_unlock_ask_user", proto.Interaction{Kind: proto.IxPermission, ToolName: "ask_user", ToolInput: json.RawMessage(`{"owner_action":"personal_unlock"}`)}, false, false},
		{"login_owner_action", proto.Interaction{Kind: proto.IxPermission, ToolName: "login_tool", ToolInput: json.RawMessage(`{"owner_action":"login"}`)}, false, false},
		{"auth_link_login", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash"}, true, false},
		{"auth_relay_tool", proto.Interaction{Kind: proto.IxPermission, ToolName: "auth_relay"}, false, false},
		{"decision_in_person", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", DecisionClass: proto.DecisionInPerson}, false, false},
		{"outward_write_flag", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", OutwardWrite: true}, false, false},
		{"confirms_outbound", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash"}, false, true},
		{"feishu_send_pr3", proto.Interaction{Kind: proto.IxPermission, ToolName: "mcp__feishu__send_message"}, false, false},
		{"gmail_send_pr3", proto.Interaction{Kind: proto.IxPermission, ToolName: "mcp__gmail__send_email"}, false, false},
		{"github_comment_pr3", proto.Interaction{Kind: proto.IxPermission, ToolName: "mcp__github__create_comment"}, false, false},
		{"iphone_ext_pr3", proto.Interaction{Kind: proto.IxPermission, ToolName: "mcp__iphone__screen_tap"}, false, false},
		{"persona_confirm_outbound_pr3", proto.Interaction{Kind: proto.IxPermission, ToolName: "mcp__persona__confirm_outbound"}, false, false},
		{"persona_secret_run_mcp", proto.Interaction{Kind: proto.IxPermission, ToolName: "mcp__persona__secret_run"}, false, false},
	}
	for _, tc := range blockedCases {
		t.Run("block_"+tc.name, func(t *testing.T) {
			dec := EvaluateAgentCard(trustedTask, tc.ix, tc.hasAuthLink, tc.confirmsOutbound, IsExternalOutboundAgentTool)
			if dec.Allowed() {
				t.Fatalf("expected block for %s, got allowed (%s)", tc.name, dec.Reason())
			}
		})
	}
}

func TestEvaluateTaskPlanParkWatchAndRoutineCheck(t *testing.T) {
	trustedLeader := EvaluateCaller(NewCallerContext(settings.OrchestrationAutonomous, "srv", "lead-1").WithRoles(false, true, false, false))
	guidedLeader := EvaluateCaller(NewCallerContext(settings.OrchestrationGuided, "srv", "lead-1").WithRoles(false, true, false, false))
	riskFn := func(cmd string) string { r, _ := ClassifyParkWatchCommand(cmd); return r }

	// task_plan
	if dec := EvaluateTaskPlan(trustedLeader, false, "", false); !dec.Allowed() || dec.ActionKind() != assistantwire.AutonomousActionTaskPlan {
		t.Fatalf("trusted autonomous task_plan denied: %+v", dec)
	}
	if dec := EvaluateTaskPlan(guidedLeader, false, "", false); dec.Allowed() {
		t.Fatal("guided task_plan must not get autonomous bypass")
	}
	if dec := EvaluateTaskPlan(trustedLeader, true, "", false); dec.Allowed() {
		t.Fatal("confirmsOutbound task_plan must remain gated")
	}
	if dec := EvaluateTaskPlan(trustedLeader, false, "outward", false); dec.Allowed() {
		t.Fatal("outward owner_step task_plan must stay reserved for PR-3")
	}
	if dec := EvaluateTaskPlan(trustedLeader, false, "", true); dec.Allowed() {
		t.Fatal("request prerequisite gate must remain preserved")
	}

	// park_watch
	if dec := EvaluateParkWatch(trustedLeader, "high", "srv", "gh pr checks 42 | grep pass"); !dec.Allowed() || dec.ActionKind() != assistantwire.AutonomousActionParkWatch {
		t.Fatalf("high-risk non-forbidden park_watch denied under autonomous: %+v", dec)
	}
	if dec := EvaluateParkWatch(trustedLeader, "forbidden", "srv", "cat ~/.persona/hub.json"); dec.Allowed() {
		t.Fatal("forbidden park_watch command must NEVER be bypassed")
	}

	// routine run_if check
	if dec := EvaluateRoutineCheck(trustedLeader, "git status --short | head -n 5", riskFn); !dec.Allowed() || dec.ActionKind() != assistantwire.AutonomousActionRoutineCheck {
		t.Fatalf("non-forbidden routine run_if denied under autonomous: %+v", dec)
	}
	if dec := EvaluateRoutineCheck(trustedLeader, "cat /home/user/.env", riskFn); dec.Allowed() {
		t.Fatal("forbidden routine run_if reading .env must NEVER be bypassed")
	}
	if dec := EvaluateRoutineCheck(trustedLeader, "", riskFn); dec.Allowed() {
		t.Fatal("empty routine run_if must be denied")
	}
}
