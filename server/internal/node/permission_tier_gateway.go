/*
================================================================================
MODULE CHARTER: Unified Permission & Interruption Tiered Gateway
================================================================================
1. Responsibilities & Boundaries:
   - Implements a two-pass Bash/tool permission-tiering policy engine inside
     package node, split across four focused files:
       * permission_tier_gateway.go: core types, monotonic Pass 2 adjudication,
         localized denial formatting, and Node opt-in switch;
       * permission_tier_gateway_pass1.go: Pass 1 full-tree AST collection and
         unparsed-syntax fail-closed lexical fallbacks;
       * permission_tier_gateway_readonly.go: Pass 2 Stage B per-argument
         strict read-only allowlist provers;
       * permission_tier_gateway_redact.go: payload/secret redaction helpers.
   - Strict monotonic Pass 2 priority ordering:
       P1 hardDenyCredential    (4 credential hard redlines, non-overridable)
       > P2 ruleDeny            (explicit deny rules & inbox/outbound bans, non-overridable)
       > P3 compoundGateWriteDeny (any gated write inside compound/pipe/loop/subshell/script)
       > P4 tier2OwnerApproval  (standalone writes without explicit allow rule,
                                 interactive plan/feedback tools, explicit plan or
                                 manual-downgrade sessions, and any command not
                                 statically proven read-only)
       > P5 tier1Reversible     (explicitly rule-allowed standalone local gated calls
                                 with zero Pass 1 violations)
       > P6 tier0ReadOnly       (zero Pass 1 violations AND strict per-argument
                                 read-only allowlist proof across every segment)
   - Current production wiring: wired into larkgate.go through an opt-in Legacy
     Adapter controlled by Node.SetRelaxCompoundReadOnlyGate(bool) (default false).
   - Explicit non-responsibilities: does not route tasks across sessions, does
     not execute external write operations, never overwrites localized approval
     card copy with internal engineering metadata, and never stores or surfaces
     plaintext credentials or raw payloads in structured reasons or deny copy.

2. Policy Configuration:
   - policyProfile: declarative per-space / per-origin profile enforcing
     monotonic hardening (high-sensitivity boundaries only tighten, never relax).
   - structuredReason: canonical 5-field redacted diagnostic payload
     (reasonCode, humanReason, triggerSegment, targetResource, rollbackHint)
     used for internal telemetry, auditing, and fail-closed verification.

3. Legacy Compatibility & Progressive Migration:
   - Wraps larkgate.go (larkCheckOutcome) behind Node.SetRelaxCompoundReadOnlyGate
     (default false). When disabled, legacy single-statement gateUsagePipeline
     and card behavior remain 100% unchanged.
   - When enabled, the adapter enforces a single non-contradictory contract:
       * tierDeny always returns an immediate non-overridable deny (0 cards)
         with plain localized copy via i18n (`node-larkgate.gateway_deny_*`),
         superseding any configured allow rule;
       * tier0ReadOnly silently allows proven single/compound read-only commands
         only in local non-space, non-remote, non-guest, non-inbox bypass mode;
       * tier1Reversible (GATE_EXPLICIT_RULE_ALLOW) honors an explicitly
         configured standalone user allow rule only in local non-space,
         non-remote, non-guest, non-inbox, non-plan, non-downgrade sessions
         with zero Pass 1 violations;
       * tier2OwnerApproval is strictly enforced by larkgate.go: it NEVER
         falls through to a silent allow and preserves localized approval card
         summaries from larkSummaryWithContext / describeLarkDownloadApproval.

4. Cross-Module Contracts:
   - Caller (larkgate.go): passes session context, permission mode, raw command,
     and AssistantLark config; consumes a validated gatewayVerdict and renders
     user-facing copy exclusively through server/internal/i18n.

5. Core Invariants & Security Red Lines:
   - Fail-Closed Two-Pass Invariant: Pass 1 never short-circuits on a Tier 2
     finding and always scans embedded shell scripts (including attached `-c`
     forms, `env -S`, `eval`, wrapped commands, `xargs`, piped-to-shell stdin,
     and shell heredocs). When syntax parsing succeeds, command-invocation and
     compound-write decisions rely on the parsed AST so quoted literals cannot
     trigger false denials; when parsing fails, lexical fallbacks fail closed.
   - Zero `/tmp` redirect exemption; zero input redirect (`<`), here-doc
     (`<<`/`<<-`), or here-string (`<<<`) exemption; zero variable/environment
     assignment, function definition, parameter expansion (`$VAR`), command or
     process substitution, subshell (including static `(...)`), control-flow, or
     non-allowlisted pipe stage exemption for Tier 0.
   - Pure Stdin Filter Rule for Tier 0: cat, head, tail, grep, wc, and jq are
     admitted to Tier 0 ONLY as piped stdin filters with zero file operands.
   - Redacted Structured Explanations: structuredReason fields and localized
     deny messages never copy raw arguments, JSON payloads, or secret values;
     every verdict carries 5 non-empty fields and Overridable=false for denies.
   - Architecture Guard Compliance: package-internal types avoid adding exported
     record structs or named primitive types to package node.
================================================================================
*/

package node

import (
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"mvdan.cc/sh/v3/syntax"
)

// permissionTier is an immutable value object representing the monotonic risk
// and interruption tier assigned by permissionTierGateway.
type permissionTier struct {
	rank  int
	label string
}

var (
	// tier0ReadOnly permits silent execution for statically proven read-only commands.
	tier0ReadOnly = permissionTier{rank: 0, label: "tier0_read_only"}
	// tier1Reversible permits autonomous execution for explicitly rule-allowed standalone
	// local calls or non-gated local reversible workspace operations.
	tier1Reversible = permissionTier{rank: 1, label: "tier1_reversible"}
	// tier2OwnerApproval requires explicit owner confirmation with redacted 5-field reasons.
	tier2OwnerApproval = permissionTier{rank: 2, label: "tier2_owner_approval"}
	// tierDeny refuses execution unconditionally without offering an approvable card.
	tierDeny = permissionTier{rank: 3, label: "tier_deny"}
)

// String returns the canonical wire name for permissionTier.
func (t permissionTier) String() string {
	if t.label == "" {
		return "unknown"
	}
	return t.label
}

// denyClass is an immutable value object classifying non-overridable tierDeny outcomes.
type denyClass struct {
	code string
}

var (
	denyClassNone         = denyClass{code: ""}
	hardDenyCredential    = denyClass{code: "hard_deny_credential"}
	ruleDeny              = denyClass{code: "rule_deny"}
	compoundGateWriteDeny = denyClass{code: "compound_gate_write_deny"}
)

// String returns the canonical code for denyClass.
func (c denyClass) String() string {
	return c.code
}

// Structured rollback-hint constants required on every gatewayVerdict.
const (
	rollbackHintDeniedNotExecuted       = "N/A_DENIED_NOT_EXECUTED"
	rollbackHintIrreversibleManualComp  = "IRREVERSIBLE_REQUIRES_MANUAL_COMPENSATION"
	rollbackHintUnprovenReadOnlySplit   = "N/A_UNPROVEN_READONLY_SPLIT_COMMAND"
	rollbackHintReadOnlyNoMutation      = "N/A_READ_ONLY_NO_MUTATION"
	rollbackHintExplicitRuleAllow       = "EXPLICIT_ALLOW_RULE_CONFIGURED"
	rollbackHintInteractiveConfirmation = "N/A_INTERACTIVE_CONFIRMATION"
)

// Canonical reason codes emitted by permissionTierGateway.
const (
	reasonCodeHardDenySecret          = "GATE_HARD_DENY_SECRET"
	reasonCodeHardDenyProcEnviron     = "GATE_HARD_DENY_PROC_ENVIRON"
	reasonCodeHardDenyCLIConfig       = "GATE_HARD_DENY_CLI_CONFIG"
	reasonCodeHardDenyDirectAPI       = "GATE_HARD_DENY_DIRECT_API"
	reasonCodeHardDenyCurlLeakFlag    = "GATE_HARD_DENY_CURL_LEAK_FLAG"
	reasonCodeHardDenyOpSecret        = "GATE_HARD_DENY_OP_SECRET"
	reasonCodeRuleDenyConfig          = "GATE_RULE_DENY_CONFIG"
	reasonCodeRuleDenyInboxOutbound   = "GATE_RULE_DENY_INBOX_OUTBOUND"
	reasonCodeRuleDenySpacePolicy     = "GATE_RULE_DENY_SPACE_POLICY"
	reasonCodeRuleDenyCLIAdmin        = "GATE_RULE_DENY_CLI_ADMIN"
	reasonCodeCompoundWriteDeny       = "GATE_COMPOUND_WRITE_DENY"
	reasonCodeASTUnparsed             = "GATE_AST_UNPARSED"
	reasonCodeCmdOrProcSubst          = "GATE_CMD_OR_PROC_SUBST"
	reasonCodeRedirectOrHeredoc       = "GATE_REDIRECT_OR_HEREDOC"
	reasonCodeAssignFuncOrExpansion   = "GATE_ASSIGN_FUNC_OR_EXPANSION"
	reasonCodeSubshellOrControlFlow   = "GATE_SUBSHELL_OR_CONTROL_FLOW"
	reasonCodeNonReadOnlyPipeStage    = "GATE_NON_READONLY_PIPE_STAGE"
	reasonCodeUnknownSubcommand       = "GATE_UNKNOWN_SUBCOMMAND"
	reasonCodeUnallowlistedCmdOrArg   = "GATE_UNALLOWLISTED_COMMAND_OR_ARG"
	reasonCodeStandaloneWriteApproval = "GATE_STANDALONE_WRITE_APPROVAL"
	reasonCodeConfirmRuleApproval     = "GATE_CONFIRM_RULE_APPROVAL"
	reasonCodePlanOrDowngradeApproval = "GATE_PLAN_OR_DOWNGRADE_APPROVAL"
	reasonCodeInteractiveToolApproval = "GATE_INTERACTIVE_TOOL_APPROVAL"
	reasonCodeExplicitRuleAllow       = "GATE_EXPLICIT_RULE_ALLOW"
	reasonCodeTier0ProvenReadOnly     = "GATE_TIER0_PROVEN_READONLY"
)

// structuredReason holds the 5 mandatory redacted explanation fields surfaced on
// approval cards, denial responses, and audit logs.
type structuredReason struct {
	reasonCode     string
	humanReason    string
	triggerSegment string
	targetResource string
	rollbackHint   string
}

// gatewayVerdict is the immutable adjudication outcome produced by permissionTierGateway.
type gatewayVerdict struct {
	decision    string
	overridable bool
	tier        permissionTier
	denyClass   denyClass
	structuredReason
	ruleID string
}

// validate enforces that every gatewayVerdict satisfies mandatory non-empty
// structured-field and non-overridable deny invariants.
func (v gatewayVerdict) validate() error {
	switch v.decision {
	case "allow", "ask", "deny":
	default:
		return fmt.Errorf("invalid verdict decision %q", v.decision)
	}
	if strings.TrimSpace(v.reasonCode) == "" {
		return errors.New("verdict missing required reason_code")
	}
	if strings.TrimSpace(v.humanReason) == "" {
		return errors.New("verdict missing required human_reason")
	}
	if strings.TrimSpace(v.triggerSegment) == "" {
		return errors.New("verdict missing required trigger_segment")
	}
	if strings.TrimSpace(v.targetResource) == "" {
		return errors.New("verdict missing required target_resource")
	}
	if strings.TrimSpace(v.rollbackHint) == "" {
		return errors.New("verdict missing required rollback_hint")
	}
	if v.tier == tierDeny {
		if v.decision != "deny" || v.overridable || v.denyClass == denyClassNone {
			return fmt.Errorf("deny tier must have decision=deny, overridable=false, and non-empty deny_class (got decision=%q overridable=%v class=%q)", v.decision, v.overridable, v.denyClass)
		}
	}
	if v.decision == "deny" && v.overridable {
		return errors.New("deny decision must not be overridable")
	}
	return nil
}

// policyProfile defines declarative, monotonic policy settings for a gateway instance.
type policyProfile struct {
	name                              string
	relaxCompoundReadOnlyGate         bool
	strictOutboundConfirm             bool
	denyOutbound                      bool
	requireApprovalForWrites          bool
	honorExplicitStandaloneAllowRules bool
	enforceOpGate                     bool
}

// gatewayFinding records one Pass 1 or Pass 2 finding inside a priority bucket.
type gatewayFinding struct {
	reasonCode     string
	humanReason    string
	triggerSegment string
	targetResource string
	rollbackHint   string
}

// gatewayBuckets holds the 4 independent Pass 1 collection buckets.
// Pass 1 populates all buckets across the entire tree without short-circuiting.
type gatewayBuckets struct {
	hardDenies          []gatewayFinding
	ruleDenies          []gatewayFinding
	compoundWriteDenies []gatewayFinding
	tier2Reasons        []gatewayFinding
}

// gatewayRequest captures all inputs required to evaluate a tool or Bash command.
type gatewayRequest struct {
	command           string
	toolName          string
	permissionMode    string
	manualDowngrade   bool
	inSpace           bool
	remote            bool
	guest             bool
	origin            string
	cwd               string
	config            proto.AssistantLark
	risk              larkRisk
	readonlyRisk      larkRisk
	enforceOpGate     bool
	hasManagedWrapper func(gate proto.CommandGate) bool
}

// permissionTierGateway implements the two-pass AST + lexical permission gateway.
// It is immutable after construction and safe for concurrent use across goroutines.
type permissionTierGateway struct {
	profile policyProfile
}

// newPermissionTierGateway creates a gateway bound to profile.
func newPermissionTierGateway(profile policyProfile) *permissionTierGateway {
	if profile.name == "" {
		profile.name = "default"
	}
	return &permissionTierGateway{
		profile: profile,
	}
}

// evaluate runs Pass 1 (full-tree non-short-circuiting collection) followed by
// Pass 2 (strict monotonic adjudication and per-argument read-only proof).
func (g *permissionTierGateway) evaluate(req gatewayRequest) gatewayVerdict {
	// Interactive plan/feedback tools are never bypassed regardless of permission mode.
	if req.toolName == "ExitPlanMode" || req.toolName == "RequestFeedback" {
		return finalizeVerdict(gatewayVerdict{
			decision:    "ask",
			overridable: true,
			tier:        tier2OwnerApproval,
			structuredReason: structuredReason{
				reasonCode:     reasonCodeInteractiveToolApproval,
				humanReason:    fmt.Sprintf("%s always requires explicit owner confirmation and cannot be bypassed.", req.toolName),
				triggerSegment: req.toolName,
				targetResource: "session:" + req.toolName,
				rollbackHint:   rollbackHintInteractiveConfirmation,
			},
			ruleID: "interactive_tool_immutable",
		})
	}

	enforceOp := g.profile.enforceOpGate || req.enforceOpGate
	buckets := &gatewayBuckets{}

	// Pass 1: Parse AST and traverse every node without short-circuiting.
	trimmed := strings.TrimSpace(req.command)
	if trimmed == "" {
		buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
			reasonCode:     reasonCodeASTUnparsed,
			humanReason:    "Empty command cannot be statically proven read-only.",
			triggerSegment: "empty_command",
			targetResource: "bash:command",
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		})
	}

	var (
		tree                    *syntax.File
		parseErr                error
		astParsed               bool
		isCompound              bool
		calls                   []*syntax.CallExpr
		pipedStages             = make(map[*syntax.CallExpr]bool)
		standaloneWrite         *gatewayFinding
		standaloneExplicitAllow *gatewayFinding
	)

	if trimmed != "" {
		tree, parseErr = syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(req.command), "")
		astParsed = parseErr == nil && tree != nil && len(tree.Stmts) > 0
		if !astParsed {
			buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
				reasonCode:     reasonCodeASTUnparsed,
				humanReason:    "Shell syntax could not be cleanly parsed; failing closed to owner approval.",
				triggerSegment: "unparsed_shell_command [redacted]",
				targetResource: "bash:ast",
				rollbackHint:   rollbackHintUnprovenReadOnlySplit,
			})
		}
	}

	// Pass 1A: Always scan credential-literal redlines (gate secret names, /proc/*/environ,
	// ~/.lark-cli, LARKSUITE_CLI_PROFILE). Run raw command-invocation lexical scans only when
	// syntax parsing failed so quoted payload text cannot produce false hard denials.
	g.scanRawHardDenies(req, enforceOp, astParsed, buckets)

	if trimmed != "" {
		if astParsed {
			isCompound = astIsCompound(tree)
			g.collectASTPass1(tree, req, enforceOp, isCompound, 0, buckets, &calls, pipedStages, &standaloneWrite, &standaloneExplicitAllow)
		} else {
			// Fail-closed raw compound-write fallback when syntax parsing fails.
			g.scanRawCompoundGateWrites(req, buckets)
		}
	}

	// Pass 2: Strict monotonic highest-priority adjudication.
	// P1: Hard Deny (4 credential redlines, non-overridable).
	if len(buckets.hardDenies) > 0 {
		return denyVerdict(hardDenyCredential, buckets.hardDenies[0], "p1_hard_deny")
	}
	// P2: Rule Deny (explicit deny rules & inbox/outbound bans, non-overridable).
	if len(buckets.ruleDenies) > 0 {
		return denyVerdict(ruleDeny, buckets.ruleDenies[0], "p2_rule_deny")
	}
	// P3: Compound Gate Write Deny (gated write inside compound/pipe/loop/subshell/script).
	if len(buckets.compoundWriteDenies) > 0 {
		return denyVerdict(compoundGateWriteDeny, buckets.compoundWriteDenies[0], "p3_compound_gate_write_deny")
	}
	// P4: Tier 2 (Pass 1 unproven structure, standalone gated write, or plan/manual-downgrade).
	if len(buckets.tier2Reasons) > 0 {
		return tier2Verdict(selectPrimaryTier2Finding(buckets.tier2Reasons), "p4_tier2_pass1")
	}
	if standaloneWrite != nil {
		return tier2Verdict(*standaloneWrite, "p4_tier2_standalone_write")
	}
	if req.permissionMode == proto.ModePlan || req.manualDowngrade {
		modeLabel := req.permissionMode
		if req.manualDowngrade {
			modeLabel = "manual_downgrade:" + modeLabel
		}
		return tier2Verdict(gatewayFinding{
			reasonCode:     reasonCodePlanOrDowngradeApproval,
			humanReason:    "Session is in plan mode or manually downgraded; command execution requires owner confirmation.",
			triggerSegment: redactCallListSummary(calls, req.config.Gates),
			targetResource: "session:" + modeLabel,
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		}, "p4_tier2_plan_or_downgrade")
	}

	// P5 (explicitly configured standalone allow rule): only when Pass 1 has zero
	// violations, the command is a single standalone gated call, and the profile
	// opts in to honoring explicit user allow rules without contradiction.
	if standaloneExplicitAllow != nil && !isCompound && len(calls) == 1 {
		return finalizeVerdict(gatewayVerdict{
			decision:    "allow",
			overridable: true,
			tier:        tier1Reversible,
			structuredReason: structuredReason{
				reasonCode:     standaloneExplicitAllow.reasonCode,
				humanReason:    standaloneExplicitAllow.humanReason,
				triggerSegment: standaloneExplicitAllow.triggerSegment,
				targetResource: standaloneExplicitAllow.targetResource,
				rollbackHint:   rollbackHintExplicitRuleAllow,
			},
			ruleID: "p5_tier1_explicit_standalone_allow",
		})
	}

	// Pass 2 Stage B: Per-argument strict read-only allowlist proof (all Pass 1 buckets are empty).
	if len(calls) == 0 {
		return tier2Verdict(gatewayFinding{
			reasonCode:     reasonCodeASTUnparsed,
			humanReason:    "Command contains no statically verifiable executable segment.",
			triggerSegment: "empty_command",
			targetResource: "bash:command",
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		}, "p4_tier2_empty_calls")
	}
	for _, call := range calls {
		if finding := g.proveReadOnlySegment(call, pipedStages[call], req, enforceOp); finding != nil {
			return tier2Verdict(*finding, "p4_tier2_arg_allowlist")
		}
	}

	// P6: Every segment passed Pass 1 zero-violation collection and Pass 2 strict allowlist proof.
	return finalizeVerdict(gatewayVerdict{
		decision:    "allow",
		overridable: true,
		tier:        tier0ReadOnly,
		structuredReason: structuredReason{
			reasonCode:     reasonCodeTier0ProvenReadOnly,
			humanReason:    "All command segments passed two-pass AST inspection and strict read-only argument allowlist proof.",
			triggerSegment: redactCallListSummary(calls, req.config.Gates),
			targetResource: "bash:readonly",
			rollbackHint:   rollbackHintReadOnlyNoMutation,
		},
		ruleID: "p6_tier0_proven_readonly",
	})
}

func denyVerdict(class denyClass, f gatewayFinding, ruleID string) gatewayVerdict {
	return finalizeVerdict(gatewayVerdict{
		decision:    "deny",
		overridable: false,
		tier:        tierDeny,
		denyClass:   class,
		structuredReason: structuredReason{
			reasonCode:     f.reasonCode,
			humanReason:    f.humanReason,
			triggerSegment: f.triggerSegment,
			targetResource: f.targetResource,
			rollbackHint:   rollbackHintDeniedNotExecuted,
		},
		ruleID: ruleID,
	})
}

func tier2Verdict(f gatewayFinding, ruleID string) gatewayVerdict {
	hint := f.rollbackHint
	if hint == "" {
		hint = rollbackHintUnprovenReadOnlySplit
	}
	return finalizeVerdict(gatewayVerdict{
		decision:    "ask",
		overridable: true,
		tier:        tier2OwnerApproval,
		structuredReason: structuredReason{
			reasonCode:     f.reasonCode,
			humanReason:    f.humanReason,
			triggerSegment: f.triggerSegment,
			targetResource: f.targetResource,
			rollbackHint:   hint,
		},
		ruleID: ruleID,
	})
}

func selectPrimaryTier2Finding(findings []gatewayFinding) gatewayFinding {
	best := findings[0]
	bestRank := tier2ReasonRank(best.reasonCode)
	for _, f := range findings[1:] {
		if r := tier2ReasonRank(f.reasonCode); r < bestRank {
			best = f
			bestRank = r
		}
	}
	return best
}

func tier2ReasonRank(code string) int {
	switch code {
	case reasonCodeASTUnparsed:
		return 1
	case reasonCodeCmdOrProcSubst:
		return 2
	case reasonCodeRedirectOrHeredoc:
		return 3
	case reasonCodeAssignFuncOrExpansion:
		return 4
	case reasonCodeSubshellOrControlFlow:
		return 5
	case reasonCodeNonReadOnlyPipeStage:
		return 6
	case reasonCodeUnknownSubcommand:
		return 7
	case reasonCodeConfirmRuleApproval:
		return 8
	default:
		return 9
	}
}

func finalizeVerdict(v gatewayVerdict) gatewayVerdict {
	v.reasonCode = strings.TrimSpace(v.reasonCode)
	v.humanReason = scrubSensitiveLiterals(v.humanReason)
	v.triggerSegment = scrubSensitiveLiterals(v.triggerSegment)
	v.targetResource = scrubSensitiveLiterals(v.targetResource)
	v.rollbackHint = strings.TrimSpace(v.rollbackHint)

	if v.reasonCode == "" {
		v.reasonCode = reasonCodeUnallowlistedCmdOrArg
	}
	if v.humanReason == "" {
		v.humanReason = "Command requires review under fail-closed permission gateway policy."
	}
	if v.triggerSegment == "" {
		v.triggerSegment = "shell_command [redacted]"
	}
	if v.targetResource == "" {
		v.targetResource = "bash:command"
	}
	if v.rollbackHint == "" {
		if v.tier == tierDeny || v.decision == "deny" {
			v.rollbackHint = rollbackHintDeniedNotExecuted
		} else {
			v.rollbackHint = rollbackHintUnprovenReadOnlySplit
		}
	}
	if v.tier == tierDeny || v.decision == "deny" {
		v.overridable = false
	}
	return v
}

// formatLocalizedGatewayDenyReason returns a plain, localized user-facing denial
// message without exposing internal reason codes, engineering metadata, or raw payloads.
func formatLocalizedGatewayDenyReason(lang i18n.Lang, v gatewayVerdict) string {
	switch v.denyClass {
	case hardDenyCredential:
		return i18n.T(lang, "node-larkgate.gateway_deny_credential")
	case compoundGateWriteDeny:
		return i18n.T(lang, "node-larkgate.gateway_deny_compound_write")
	default:
		return i18n.T(lang, "node-larkgate.gateway_deny_rule")
	}
}

// SetRelaxCompoundReadOnlyGate enables or disables the opt-in Legacy Adapter for
// compound read-only command evaluation in larkgate (default false).
func (n *Node) SetRelaxCompoundReadOnlyGate(enabled bool) {
	if n == nil {
		return
	}
	n.relaxCompoundReadOnlyGate.Store(enabled)
}

// RelaxCompoundReadOnlyGate reports whether the opt-in compound read-only
// permission tier gateway adapter is active on this Node.
func (n *Node) RelaxCompoundReadOnlyGate() bool {
	if n == nil {
		return false
	}
	return n.relaxCompoundReadOnlyGate.Load()
}
