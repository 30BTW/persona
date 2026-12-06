package assistant

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// sessionSafetyRefusal reports whether session c is currently blocked by a provider safety/policy
// refusal. A safety refusal stays a recorded blocker and must never trigger a provider switch or
// replay of the refused action (#12980).
func sessionSafetyRefusal(c proto.Session) (bool, string) {
	if c.ModelFallback != nil {
		cat := strings.ToLower(strings.TrimSpace(c.ModelFallback.Category))
		sub := strings.ToLower(strings.TrimSpace(c.ModelFallback.Subtype))
		switch cat {
		case proto.ModelRecoveryReasonSafeguards:
			return true, cmp.Or(c.ModelFallback.Explanation, c.ModelFallback.Text, "provider safety refusal")
		case proto.ModelRecoveryReasonQuota, proto.ModelRecoveryReasonRateLimit,
			proto.ModelRecoveryReasonServer, proto.ModelRecoveryReasonUnavailable:
			// Explicitly non-safety model recovery categories are eligible for provider switches.
		default:
			if strings.Contains(sub, "refusal") {
				return true, cmp.Or(c.ModelFallback.Explanation, c.ModelFallback.Text, "provider safety refusal")
			}
		}
	}
	if sessionTurnErrorCode(c) == proto.TurnErrorModelFallbackUnavailable {
		return true, cmp.Or(c.TurnError, "provider safety refusal fallback unavailable")
	}
	for _, sample := range []string{c.TurnError, c.LastText} {
		if safetyRefusalText(sample) {
			return true, clip(oneLine(sample), 180)
		}
	}
	return false, ""
}

func safetyRefusalText(text string) bool {
	t := strings.ToLower(strings.TrimSpace(text))
	if t == "" {
		return false
	}
	return strings.Contains(t, "safeguards flagged") ||
		(strings.Contains(t, "can't help with this") && strings.Contains(t, "start a new session to continue")) ||
		strings.Contains(t, "safety classifier refused") ||
		strings.Contains(t, "safety_classifier") ||
		strings.Contains(t, "safety refusal") ||
		strings.Contains(t, "content_filter") ||
		strings.Contains(t, `"stop_reason":"refusal"`) ||
		strings.Contains(t, `"stop_reason": "refusal"`)
}

// sessionUnresolvedApproval reports whether session c has an unresolved approval or owner interaction.
func (s *Service) sessionUnresolvedApproval(c proto.Session) bool {
	if c.PendingInteractions > 0 || c.Status == proto.StatusBlocked {
		return true
	}
	if c.MachineID != "" && c.SessionID != "" {
		for _, ix := range s.pendingInteractions() {
			if ix.MachineID == c.MachineID && ix.SessionID == c.SessionID {
				return true
			}
		}
	}
	return false
}

// permissionRank orders permission modes from most restrictive to most permissive so a provider or
// launcher switch never silently or explicitly raises permissions.
func permissionRank(mode string, readonly bool) int {
	m := strings.TrimSpace(mode)
	if readonly && (m == "" || m == "plan") {
		return 0
	}
	switch m {
	case "plan":
		return 0
	case "", "default":
		return 1
	case "auto":
		return 2
	case "acceptEdits":
		return 2
	case "dontAsk", "bypassPermissions":
		return 3
	default:
		return 1
	}
}

type todoPredecessorInfo struct {
	agent        TodoAgent
	session      proto.Session
	hasSess      bool
	planLauncher string
	planPerm     string
	planReadonly bool
}

// todoPredecessor returns the active (or most recently linked) Agent for todo, with its live/decorated
// session snapshot when available, falling back to the to-do's current plan assignment for persisted
// permission/readonly metadata when the live session's permission mode is empty or unavailable (#12980).
func (s *Service) todoPredecessor(ctx context.Context, todo Todo) (todoPredecessorInfo, bool) {
	var picked TodoAgent
	found := false
	for _, a := range todo.Agents {
		if a.active() {
			if !found || !picked.active() || a.LinkedAt.After(picked.LinkedAt) {
				picked, found = a, true
			}
		} else if !found || (!picked.active() && a.LinkedAt.After(picked.LinkedAt)) {
			picked, found = a, true
		}
	}
	if !found {
		return todoPredecessorInfo{}, false
	}
	info := todoPredecessorInfo{agent: picked}
	if c, ok := s.decoratedSession(picked.MachineID, picked.SessionID); ok {
		info.session, info.hasSess = c, true
	} else if c, ok := s.session(ctx, picked.MachineID, picked.SessionID); ok {
		info.session, info.hasSess = c, true
	}
	if strings.TrimSpace(info.session.PermissionMode) == "" || strings.TrimSpace(info.session.Launcher) == "" {
		if p, idx, err := s.currentPlanAssignment(ctx, todo); err == nil && p != nil && idx >= 0 && idx < len(p.Tasks) {
			pt := p.Tasks[idx]
			info.planLauncher = strings.TrimSpace(pt.Launcher)
			if strings.TrimSpace(info.session.PermissionMode) == "" {
				info.planPerm = strings.TrimSpace(cmp.Or(pt.StartPermission, pt.Permission))
				info.planReadonly = pt.Readonly
				if info.planPerm == "" && info.planReadonly {
					info.planPerm = "plan"
				}
			}
		}
	}
	return info, true
}

func (p todoPredecessorInfo) launcher() string {
	if p.hasSess && p.session.Launcher != "" {
		return p.session.Launcher
	}
	if p.planLauncher != "" {
		return p.planLauncher
	}
	if p.hasSess && p.session.Agent != "" {
		return p.session.Agent
	}
	if p.agent.Agent != "" {
		return p.agent.Agent
	}
	return "claude"
}

func (p todoPredecessorInfo) agentKind() string {
	if p.hasSess && p.session.Agent != "" {
		return p.session.Agent
	}
	if p.agent.Agent != "" {
		return p.agent.Agent
	}
	return "claude"
}

func (p todoPredecessorInfo) cwd() string {
	if p.hasSess && p.session.Cwd != "" {
		return p.session.Cwd
	}
	return p.agent.Cwd
}

func (p todoPredecessorInfo) permission() string {
	if p.hasSess {
		if m := strings.TrimSpace(p.session.PermissionMode); m != "" {
			return m
		}
	}
	if p.planPerm != "" {
		return p.planPerm
	}
	if p.planReadonly {
		return "plan"
	}
	return ""
}

type continuationSwitch struct {
	machineChanged  bool
	launcherChanged bool
}

func (c continuationSwitch) any() bool {
	return c.machineChanged || c.launcherChanged
}

// continuationSwitchKind classifies how continuing todo on (targetMachine, targetLauncher, targetAgent)
// differs from its predecessor. Both machine moves and launcher/provider switches require auditable handoffs
// and non-escalation checks.
func (s *Service) continuationSwitchKind(ctx context.Context, todo Todo, targetMachine, targetLauncher, targetAgent string) continuationSwitch {
	pred, ok := s.todoPredecessor(ctx, todo)
	if !ok {
		return continuationSwitch{}
	}
	return pred.switchTo(targetMachine, s.models().StartLauncher(ctx, strings.TrimSpace(targetLauncher)), targetAgent)
}

func (p todoPredecessorInfo) switchTo(machine, launcher, agent string) continuationSwitch {
	return continuationSwitch{
		machineChanged:  machine != "" && p.agent.MachineID != "" && machine != p.agent.MachineID,
		launcherChanged: launcher != p.launcher() || agent != "" && agent != p.agentKind(),
	}
}

// isProviderSwitchContinuation reports whether continuing todo on (targetMachine, targetLauncher)
// moves work to another launcher, provider, or machine relative to its predecessor.
func (s *Service) isProviderSwitchContinuation(ctx context.Context, todo Todo, targetMachine, targetLauncher string) bool {
	return s.continuationSwitchKind(ctx, todo, targetMachine, targetLauncher, "").any()
}

// continuationNeedsOwner keeps implicit health detours and non-supervisory continuations behind
// Start. An authorized supervisor may choose another launcher/provider as well as another owned
// machine: handoffLauncherSwitch records that choice, not a new owner-only decision. This predicate
// never grants execution permission; both planning and dispatch enforce checkContinuationBlockers.
func (task PlanTask) continuationNeedsOwner(orchestrates bool) bool {
	return task.HandoffOperationID != "" && (task.Reroute != nil || !orchestrates)
}

// handoffBlockerError carries a machine-readable refusal code for HTTP callers.
type handoffBlockerError struct {
	code string
	msg  string
	err  error
}

func (e handoffBlockerError) Error() string { return e.msg }
func (e handoffBlockerError) Unwrap() error { return e.err }
func (e handoffBlockerError) Text(l i18n.Lang) string {
	if e.err != nil {
		return i18n.Localize(e.err, l)
	}
	return e.msg
}

// checkContinuationBlockers enforces the safety-refusal, unresolved-approval, unknown-agent-state,
// and non-escalation invariants before a continuation or provider switch may proceed.
func (s *Service) checkContinuationBlockers(ctx context.Context, todo Todo, targetPermission string, targetReadonly, isProviderSwitch bool) error {
	for _, a := range todo.Agents {
		if !a.active() {
			continue
		}
		s.todos.mu.RLock()
		other := s.todos.activeBySession[[2]string{a.MachineID, a.SessionID}]
		s.todos.mu.RUnlock()
		if other != "" && other != todo.ID {
			continue
		}
		if agyCompanionIDRe.MatchString(a.SessionID) && s.otherTodoOwnsNamedSession(ctx, a, todo.ID) {
			continue
		}
		var sess proto.Session
		var has bool
		if c, ok := s.decoratedSession(a.MachineID, a.SessionID); ok {
			sess, has = c, true
		} else if c, ok := s.session(ctx, a.MachineID, a.SessionID); ok {
			sess, has = c, true
		}
		liveRow, isStopped, listed, listErr := s.todoAgentStopPresenceRow(ctx, a)
		if listErr != nil {
			return continuesAgentStateUnknownErr(todo.ID, a.MachineID, a.SessionID, listErr)
		}
		if !has {
			if listed {
				sess, has = liveRow, true
			} else {
				sess = proto.Session{MachineID: a.MachineID, SessionID: a.SessionID}
			}
		}
		if !isStopped && !listed {
			if _, ok := s.device(ctx, a.MachineID); ok {
				if s.probeUnlistedSession(ctx, a.MachineID, a.SessionID, false) != sessionPresenceMissing {
					return continuesAgentStateUnknownErr(todo.ID, a.MachineID, a.SessionID, nil)
				}
			}
		}
		if refused, why := sessionSafetyRefusal(sess); refused {
			return handoffBlockerError{
				code: "safety_refusal",
				msg: fmt.Sprintf("to-do %s is blocked by a provider safety refusal on %s/%s (%s): a safety refusal remains a recorded blocker and cannot trigger a provider switch or replay",
					todo.ID, a.MachineID, short(a.SessionID), why),
			}
		}
		if listed {
			if refused, why := sessionSafetyRefusal(liveRow); refused {
				return handoffBlockerError{
					code: "safety_refusal",
					msg: fmt.Sprintf("to-do %s is blocked by a provider safety refusal on %s/%s (%s): a safety refusal remains a recorded blocker and cannot trigger a provider switch or replay",
						todo.ID, a.MachineID, short(a.SessionID), why),
				}
			}
		}
		if s.sessionUnresolvedApproval(sess) || (listed && s.sessionUnresolvedApproval(liveRow)) {
			return handoffBlockerError{
				code: "unresolved_approval",
				msg: fmt.Sprintf("to-do %s has an unresolved approval or question on %s/%s: resolve it directly with the owner first; switching never grants or dismisses approvals",
					todo.ID, a.MachineID, short(a.SessionID)),
			}
		}
	}
	if isProviderSwitch {
		if pred, ok := s.todoPredecessor(ctx, todo); ok {
			return checkContinuationPermission(todo.ID, pred, targetPermission, targetReadonly)
		}
	}
	return nil
}

func checkContinuationPermission(todoID string, pred todoPredecessorInfo, permission string, readonly bool) error {
	source := cmp.Or(pred.permission(), "default")
	target := strings.TrimSpace(permission)
	if (target != "" || readonly) && permissionRank(target, readonly) > permissionRank(source, pred.planReadonly) {
		return handoffBlockerError{
			code: "permission_escalation",
			msg: fmt.Sprintf("provider switch cannot raise permissions on to-do %s from %q to %q",
				todoID, source, cmp.Or(target, "default")),
		}
	}
	return nil
}
