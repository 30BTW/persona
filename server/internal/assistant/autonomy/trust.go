package autonomy

import (
	"strings"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// CallerContext carries server-attested identity and provenance signals for a calling session.
// All fields stay unexported so callers construct validated contexts via NewCallerContext and builders.
type CallerContext struct {
	policy                 string
	machineID              string
	sessionID              string
	unauthenticated        bool
	trustVerificationError bool
	webBundleReview        bool
	guest                  bool
	externalWatchWake      bool
	externalOrigin         bool
	externalDataTurn       bool
	isMain                 bool
	isDirectionLeader      bool
	isBackgroundSupervisor bool
	supervisedTaskTrusted  bool
	trustedSchedule        bool
	ownerConversation      bool
}

// NewCallerContext starts a fail-closed CallerContext for policy and caller (machineID, sessionID).
func NewCallerContext(policy, machineID, sessionID string) CallerContext {
	return CallerContext{
		policy:    strings.TrimSpace(policy),
		machineID: strings.TrimSpace(machineID),
		sessionID: strings.TrimSpace(sessionID),
	}
}

// WithUnauthenticated marks the caller as lacking authenticated session provenance.
func (c CallerContext) WithUnauthenticated(v bool) CallerContext {
	c.unauthenticated = v
	return c
}

// WithTrustVerificationError marks a storage or provenance lookup failure (fail-closed).
func (c CallerContext) WithTrustVerificationError(v bool) CallerContext {
	c.trustVerificationError = v
	return c
}

// WithWebBundleReview marks a web-bundle review session (never trusted for autonomous bypass).
func (c CallerContext) WithWebBundleReview(v bool) CallerContext {
	c.webBundleReview = v
	return c
}

// WithGuest marks a guest, meeting-room, bot-group, bot-handoff, or guest-cwd session.
func (c CallerContext) WithGuest(v bool) CallerContext {
	c.guest = v
	return c
}

// WithExternalWatchWake marks a turn woken by an external watch rule.
func (c CallerContext) WithExternalWatchWake(v bool) CallerContext {
	c.externalWatchWake = v
	return c
}

// WithExternalOrigin marks inbox, aside, lark-agent, extension-opened, meeting, page-routine, or outward-reader origins.
func (c CallerContext) WithExternalOrigin(v bool) CallerContext {
	c.externalOrigin = v
	return c
}

// WithExternalDataTurn marks a turn tainted by untrusted external data or external channel input.
func (c CallerContext) WithExternalDataTurn(v bool) CallerContext {
	c.externalDataTurn = v
	return c
}

// WithRoles sets the verified internal session-chain role flags.
func (c CallerContext) WithRoles(isMain, isDirectionLeader, isBackgroundSupervisor, supervisedTaskTrusted bool) CallerContext {
	c.isMain = isMain
	c.isDirectionLeader = isDirectionLeader
	c.isBackgroundSupervisor = isBackgroundSupervisor
	c.supervisedTaskTrusted = supervisedTaskTrusted
	return c
}

// WithTrustedSchedule marks the caller as the server-verified dedicated run conversation of a saved owner schedule task.
func (c CallerContext) WithTrustedSchedule(v bool) CallerContext {
	c.trustedSchedule = v
	return c
}

// WithOwnerConversation marks the caller as a server-verified ordinary conversation the owner opened in an app.
func (c CallerContext) WithOwnerConversation(v bool) CallerContext {
	c.ownerConversation = v
	return c
}

// TrustDecision is the fail-closed outcome of EvaluateCaller.
type TrustDecision struct {
	policy      string
	allowed     bool
	role        assistantwire.AutonomousCallerRole
	reason      string
	originTaint string
	machineID   string
	sessionID   string
	userSends   bool
}

// WithUserSends notes that the owner turned off the card of their own for each message sent as them
// (settings.OutboundUserConfirmKey). It widens nothing by itself: EvaluateAgentCard and EvaluatePreparedCard
// still check Allowed and every boundary before the sender guard first.
func (d TrustDecision) WithUserSends(v bool) TrustDecision {
	d.userSends = v
	return d
}

// Allowed reports whether the caller belongs to a clean trusted internal session chain under autonomous mode.
func (d TrustDecision) Allowed() bool {
	return d.allowed && permissions.IsAutonomousOrchestration(d.policy)
}

// OriginTaint returns the taint origin when a verified trusted role is operating under external-data taint.
func (d TrustDecision) OriginTaint() string { return d.originTaint }

// AllowedForInternalLowRisk reports whether a verified trusted internal role under autonomous mode
// may execute strictly low-risk internal/local/reversible actions while carrying external-data taint.
// High-risk actions (outward sends, money, irreversible deletes, credentials, orchestration escalation,
// privacy-space writes) remain denied when Allowed() is false.
func (d TrustDecision) AllowedForInternalLowRisk() bool {
	return permissions.IsAutonomousOrchestration(d.policy) && (d.allowed || (d.originTaint != "" && d.role != ""))
}

// Role returns the verified internal caller role when Allowed is true.
func (d TrustDecision) Role() assistantwire.AutonomousCallerRole { return d.role }

// Reason returns the stable machine-readable explanation for allow or deny.
func (d TrustDecision) Reason() string { return d.reason }

// MachineID returns the normalized caller machine ID.
func (d TrustDecision) MachineID() string { return d.machineID }

// SessionID returns the normalized caller session ID.
func (d TrustDecision) SessionID() string { return d.sessionID }

// OwnerChannelTaskPlanEligible reports whether an origin record noted at start represents an owner-opened
// Lark /agent or personal channel conversation (never a backfill, visitor, or privacy-space conversation).
// It is used on the task_plan autonomous path and, only when paired with a server-verified owner app turn
// and an outward user-send card predicate, on owner outward user-send cards; outwardReader and other tools
// stay unchanged.
func OwnerChannelTaskPlanEligible(originBy, origin string, visitor bool, dm, visitorTree string, sameMachine, spaceBlocked bool) bool {
	if originBy != "start" || visitor || dm != "" || visitorTree != "" || !sameMachine || spaceBlocked {
		return false
	}
	return origin == "lark_agent" || origin == "channel"
}

// PreparedCardAllowsOwnerChannelAppTurn reports whether a prepared card is strictly an owner outward
// user-send operation governed by assistant.outbound_user_confirm=false (and assistant.approval_inline_preview=true
// for human_external extension outward writes). Non-outbound tools (persona_settings, repository_add,
// schedule_followup, watch_source, etc.) always return false.
func PreparedCardAllowsOwnerChannelAppTurn(ix proto.Interaction, op approvalops.Operation, outboundUserConfirm, approvalInlinePreview bool) bool {
	if outboundUserConfirm || ix.Kind != proto.IxPermission {
		return false
	}
	if op.OutwardUserConfirmable && ix.OutwardWrite {
		return approvalInlinePreview
	}
	return strings.EqualFold(ix.ToolName, "message_send") && !op.OwnerOnly && approvalInlinePreview
}

// HubCardAllowsOwnerChannelAppTurn reports whether a legacy hub card is strictly an offered outward
// extension write (audience: human_external) governed by assistant.outbound_user_confirm=false and
// assistant.approval_inline_preview=true.
func HubCardAllowsOwnerChannelAppTurn(ix proto.Interaction, ownerOnlyExtWrite, outboundUserConfirm, approvalInlinePreview bool) bool {
	return ownerOnlyExtWrite && ix.Kind == proto.IxPermission && ix.OutwardWrite && !outboundUserConfirm && approvalInlinePreview
}

// AgentCardAllowsOwnerChannelAppTurn reports whether an Agent card is strictly a previewed gated-command
// user message send governed by assistant.outbound_user_confirm=false.
func AgentCardAllowsOwnerChannelAppTurn(ix proto.Interaction, outboundUserConfirm bool) bool {
	return !outboundUserConfirm && ix.Kind == proto.IxPermission && isPreviewedUserMessageSend(ix)
}

// TurnOriginPageHumanItems selects the authoritative turn items to pass to sharedelegation.IsHumanTurn
// from a latest turns=1 session.items response. It fails closed (returns nil, false) on partial/fallback
// pages, incomplete or inconsistent TurnOrigin summaries, empty item lists, or capped pages without a
// complete TurnOrigin.
func TurnOriginPageHumanItems(page proto.TurnOriginPage, maxItems int) ([]proto.Item, bool) {
	if page.Partial || page.Fallback || len(page.Items) == 0 {
		return nil, false
	}
	if page.TurnOrigin != nil {
		if !page.TurnOrigin.Complete || page.TurnOrigin.Opening == nil || len(page.TurnOrigin.UserItems) == 0 {
			return nil, false
		}
		opening, first := page.TurnOrigin.Opening, page.TurnOrigin.UserItems[0]
		if opening.ID != first.ID || opening.ClientMsgID != first.ClientMsgID ||
			opening.Kind != first.Kind || opening.Text != first.Text {
			return nil, false
		}
		return page.TurnOrigin.UserItems, true
	}
	if maxItems > 0 && len(page.Items) >= maxItems {
		return nil, false
	}
	return page.Items, true
}

// EvaluateCaller decides whether a caller belongs to a trusted internal session chain while
// assistant.orchestration_policy == "autonomous".
//
// Fail-closed security invariants:
//   - Only "autonomous" enables cardless bypass; "guided", "model_led", empty, and unknown values deny.
//   - Missing/unauthenticated session identity, storage read errors, web-bundle review sessions,
//     guest sessions, external-watch wake turns, external/outward origins (Inbox, Aside, Lark agent,
//     extension-opened, page routines, meetings), and external-data-tainted turns are unconditionally denied.
//   - Only explicitly verified roles are admitted, in this order: owner main conversation, standing direction
//     leader, background supervisor, supervised internal task chain, a saved owner schedule's own run
//     conversation, and an ordinary owner-opened app conversation. Every taint check above runs first, so a
//     trusted role never outweighs one.
func EvaluateCaller(c CallerContext) TrustDecision {
	if !permissions.IsAutonomousOrchestration(c.policy) {
		return TrustDecision{policy: c.policy, reason: "policy_not_autonomous", machineID: c.machineID, sessionID: c.sessionID}
	}
	return EvaluateCallerTrust(c)
}
func verifyCaller(c CallerContext) TrustDecision {
	deny := func(reason string) TrustDecision {
		return TrustDecision{
			allowed:   false,
			reason:    reason,
			machineID: c.machineID,
			sessionID: c.sessionID,
		}
	}

	if c.unauthenticated || c.machineID == "" || c.sessionID == "" {
		return deny("unauthenticated_caller")
	}
	if c.trustVerificationError {
		return deny("trust_verification_unavailable")
	}
	if c.webBundleReview {
		return deny("web_bundle_review_session")
	}
	if c.guest {
		return deny("guest_session")
	}
	if c.externalWatchWake {
		return deny("external_watch_wake_turn")
	}
	if c.externalOrigin {
		return deny("external_origin_session")
	}
	taintReason := ""
	if c.externalDataTurn {
		taintReason = "external_data_turn"
	}
	var role assistantwire.AutonomousCallerRole
	var allowReason string
	switch {
	case c.isMain:
		role, allowReason = assistantwire.AutonomousCallerMain, "trusted_main"
	case c.isDirectionLeader:
		role, allowReason = assistantwire.AutonomousCallerDirectionLeader, "trusted_direction_leader"
	case c.isBackgroundSupervisor:
		role, allowReason = assistantwire.AutonomousCallerBackgroundSupervisor, "trusted_background_supervisor"
	case c.supervisedTaskTrusted:
		role, allowReason = assistantwire.AutonomousCallerSupervisedTask, "trusted_supervised_task_chain"
	case c.trustedSchedule:
		role, allowReason = assistantwire.AutonomousCallerTrustedSchedule, "trusted_schedule_run"
	case c.ownerConversation:
		role, allowReason = assistantwire.AutonomousCallerOwnerConversation, "trusted_owner_conversation"
	default:
		if taintReason != "" {
			return deny(taintReason)
		}
		return deny("untrusted_caller_role")
	}
	if taintReason != "" {
		return TrustDecision{
			allowed:     false,
			role:        role,
			reason:      taintReason,
			originTaint: taintReason,
			machineID:   c.machineID,
			sessionID:   c.sessionID,
		}
	}
	return TrustDecision{
		allowed:   true,
		role:      role,
		reason:    allowReason,
		machineID: c.machineID,
		sessionID: c.sessionID,
	}
}
