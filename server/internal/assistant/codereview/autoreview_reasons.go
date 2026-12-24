package codereview

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Reasons why an automatic review run failed or was cancelled, and what the supervisor hears when rework did not reach
// the agent. These are model-facing strings embedded in the supervisor digest (prompts/assistant/supervise.md).
const (
	WhyNoDiff              = "读不到这次的改动："                                                                                                                      // i18n-ignore: supervisor prompt
	WhyNoChange            = "没有可评审的代码改动"                                                                                                                     // i18n-ignore: supervisor prompt
	WhyNoCopy              = "没能为评审建一份改动的副本："                                                                                                                 // i18n-ignore: supervisor prompt
	WhyNoReviewerErr       = "评审员没开起来："                                                                                                                       // i18n-ignore: supervisor prompt
	WhyNoMarker            = "评审员没按格式给出结论"                                                                                                                    // i18n-ignore: supervisor prompt
	WhyDecided             = "督办已经给出了结论"                                                                                                                      // i18n-ignore: supervisor prompt
	WhyReworkUnsent        = "独立评审发现了阻断问题，但返工没送到 Agent："                                                                                                      // i18n-ignore: supervisor prompt
	WhySilent              = "评审员什么都没说"                                                                                                                       // i18n-ignore: supervisor prompt
	WhyAgentWorks          = "Agent 又开始工作了"                                                                                                                   // i18n-ignore: supervisor prompt
	WhyTodoDone            = "任务已经结束"                                                                                                                         // i18n-ignore: supervisor prompt
	WhyTimeout             = "评审超时"                                                                                                                           // i18n-ignore: supervisor prompt
	WhyNoReviewer          = "评审员没开起来"                                                                                                                        // i18n-ignore: supervisor prompt
	WhyBlocked             = "隐藏评审员会话持续卡在无法审批的权限阻塞状态，已提前中止；如使用第三方 Anthropic-compatible 端点，可检查 manager.json 中 agents.review.permission: \"bypassPermissions\"" // i18n-ignore: supervisor prompt
	WhyAutoDegradedStalled = "隐藏评审员会话在 auto 权限降级后持续阻塞或无输出，已提前中止；可检查 manager.json 中 agents.review.permission: \"bypassPermissions\""                           // i18n-ignore: supervisor prompt
	WhyReviewDisabled      = "自动代码审查已关闭"                                                                                                                      // i18n-ignore: supervisor prompt
)

// IsAutoReviewPermissionBlockError reports whether an AutoReview.Error came from the hidden reviewer fast-fail path.
func IsAutoReviewPermissionBlockError(err string) bool {
	return err == WhyBlocked || err == WhyAutoDegradedStalled
}

// ResolveStartOutcome maps a reviewer resolution/validation error to its terminal AutoReviewOutcome.
// A configured reviewer that could not be started (including readonly_unsupported) is a failed
// attempt; AutoReviewOutcomeUnavailable is reserved for the not-enabled / not-configured degradation.
func ResolveStartOutcome(err error) assistantwire.AutoReviewOutcome {
	_ = err
	return assistantwire.AutoReviewOutcomeFailed
}

// IsDisabledDegradation reports whether failureText is the explicit not-enabled / not-configured
// degradation rather than a failed review attempt persisted as unavailable.
func IsDisabledDegradation(failureText string) bool {
	text := strings.TrimSpace(failureText)
	return text == WhyReviewDisabled || text == WhyReviewNotConfigured
}

// ClassifyAutoReviewEnd maps a finished automatic review's raw signal fields into its terminal run state,
// structured outcome, error text, and (when a reply was evaluated) normalized findings/counts.
func ClassifyAutoReviewEnd(
	cancelled, failed string,
	skipped bool,
	outcome assistantwire.AutoReviewOutcome,
	clippedFindings string,
	count, blocking int,
	marked bool,
	otherRepos []string,
) (state assistantwire.AutoReviewRunState, out assistantwire.AutoReviewOutcome, errText, findings string, outCount, outBlocking int) {
	switch {
	case cancelled != "":
		return assistantwire.AutoReviewRunStateCancelled, assistantwire.AutoReviewOutcomeCancelled, cancelled, "", 0, 0
	case skipped:
		return assistantwire.AutoReviewRunStateSkipped, assistantwire.AutoReviewOutcomeSkipped, "", "", 0, 0
	case failed != "":
		switch {
		case outcome == assistantwire.AutoReviewOutcomeUnavailable && !IsDisabledDegradation(failed):
			out = assistantwire.AutoReviewOutcomeFailed
		case outcome != "":
			out = outcome
		case failed == WhyTimeout:
			out = assistantwire.AutoReviewOutcomeTimedOut
		case IsAutoReviewPermissionBlockError(failed):
			out = assistantwire.AutoReviewOutcomePermissionBlocked
		default:
			out = assistantwire.AutoReviewOutcomeFailed
		}
		return assistantwire.AutoReviewRunStateFailed, out, failed, "", 0, 0
	default:
		findings, outCount, outBlocking = clippedFindings, count, blocking
		state, out = assistantwire.AutoReviewRunStateClean, assistantwire.AutoReviewOutcomeClean
		if blocking > 0 {
			state, out = assistantwire.AutoReviewRunStateBlocking, assistantwire.AutoReviewOutcomeBlocking
		}
		if !marked {
			return assistantwire.AutoReviewRunStateFailed, assistantwire.AutoReviewOutcomeFailed, WhyNoMarker, findings, outCount, outBlocking
		}
		if len(otherRepos) > 0 {
			findings = AppendOtherReposNote(findings, otherRepos)
		}
		return state, out, "", findings, outCount, outBlocking
	}
}

// NonCodeOrNoDiffPhase reports whether a task's phase needs no code-diff independent review:
// skipped or no-change auto-review, a non-code stage/work mode, or a general/PR-less task without
// a clean code review.
func NonCodeOrNoDiffPhase(stageKind string, workMode assistantwire.WorkMode, prURL string, hasPRs bool, reviewState, reviewError string) bool {
	if reviewState == "skipped" || reviewState == "failed" && reviewError == WhyNoChange {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(stageKind), "code") {
		return false
	}
	switch workMode {
	case assistantwire.WorkModeExecute:
		return false
	case assistantwire.WorkModeResearch, assistantwire.WorkModeCoordinate:
		return true
	}
	if strings.EqualFold(strings.TrimSpace(stageKind), "general") {
		return true
	}
	return prURL == "" && !hasPRs && (reviewState == "" || reviewState == "failed" || reviewState == "skipped")
}
