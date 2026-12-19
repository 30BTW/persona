//persona:layer library
package agentwait

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	agentModesMaxInputBytes = 16 << 10
	agentModesMaxModelLen   = 200
	effortRestoreTimeout    = 5 * time.Second
)

// DecodeAgentModesArgs strictly decodes and validates agent_modes JSON input.
func DecodeAgentModesArgs(args json.RawMessage) (machine, sessionID, model, effort, perm string, err error) {
	var a struct {
		Machine        string `json:"machine"`
		SessionID      string `json:"session_id"`
		Model          string `json:"model"`
		Effort         string `json:"effort"`
		PermissionMode string `json:"permission_mode"`
	}
	if len(args) > agentModesMaxInputBytes {
		return "", "", "", "", "", fmt.Errorf("arguments exceed %d bytes", agentModesMaxInputBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return "", "", "", "", "", fmt.Errorf("arguments: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return "", "", "", "", "", errors.New("arguments: exactly one JSON object is required")
	}
	machine = strings.TrimSpace(a.Machine)
	sessionID = strings.TrimSpace(a.SessionID)
	model = strings.TrimSpace(a.Model)
	effort = strings.TrimSpace(a.Effort)
	perm = strings.TrimSpace(a.PermissionMode)
	if model == "" && effort == "" && perm == "" {
		return "", "", "", "", "", errors.New("at least one of model, effort, or permission_mode is required")
	}
	if model != "" {
		if len(model) > agentModesMaxModelLen {
			return "", "", "", "", "", fmt.Errorf("model exceeds %d bytes", agentModesMaxModelLen)
		}
		if strings.ContainsFunc(model, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return "", "", "", "", "", errors.New("model cannot contain control characters")
		}
	}
	if effort, err = ValidateEffortValue(effort); err != nil {
		return "", "", "", "", "", err
	}
	if perm != "" && !slices.Contains(proto.PermissionModes, perm) {
		return "", "", "", "", "", fmt.Errorf("invalid permission_mode %q", perm)
	}
	return machine, sessionID, model, effort, perm, nil
}

// MarshalAgentModesProposal encodes the canonical approval payload for agent_modes.
func MarshalAgentModesProposal(machineID, sessionID, fromPerm, model, effort, perm string) (json.RawMessage, error) {
	p := map[string]string{"machine": machineID, "session_id": sessionID}
	for _, kv := range [][2]string{{"model", model}, {"effort", effort}, {"permission_mode", perm}} {
		if kv[1] != "" {
			p[kv[0]] = kv[1]
		}
	}
	if perm != "" && fromPerm != "" {
		p["from_permission_mode"] = fromPerm
	}
	return json.Marshal(p)
}

// FormatAgentModesChanges renders a concise summary of mode changes for cards and logs.
func FormatAgentModesChanges(fromPerm, model, effort, perm string) string {
	var parts []string
	if model != "" {
		parts = append(parts, "model="+model)
	}
	if effort != "" {
		parts = append(parts, "effort="+effort)
	}
	if perm != "" {
		if fromPerm != "" {
			parts = append(parts, fmt.Sprintf("permission_mode=%s→%s", fromPerm, perm))
		} else {
			parts = append(parts, "permission_mode="+perm)
		}
	}
	return strings.Join(parts, ", ")
}

// ValidateEffortValue trims raw and checks that it is empty, "auto", or a known effort level.
func ValidateEffortValue(raw string) (string, error) {
	effort := strings.TrimSpace(raw)
	if effort == "" || effort == "auto" || slices.Contains(proto.CodexEffortLevels, effort) {
		return effort, nil
	}
	return "", fmt.Errorf("invalid effort %q", effort)
}

// ModesCapabilityRefusal rejects changes that the session's advertised Capabilities explicitly forbid.
// Nil capability pointers (older nodes) fall through to the node's own session.modes validation.
func ModesCapabilityRefusal(c proto.Session, label, machineName, model, effort, perm string) error {
	caps := c.Capabilities
	if caps == nil {
		return nil
	}
	withReason := func(msg string) error {
		if r := strings.TrimSpace(c.ReadOnlyReason); r != "" {
			return fmt.Errorf("%s (%s). Nothing changed", msg, r)
		}
		return fmt.Errorf("%s. Nothing changed", msg)
	}
	if perm != "" {
		if caps.PermissionModes != 0 {
			if !caps.PermissionModes.Has(perm) {
				return fmt.Errorf("%s on %s does not support permission_mode %q (supported: %s). Nothing changed",
					label, machineName, perm, strings.Join(caps.PermissionModes.List(), ", "))
			}
		} else if caps.Modes != nil && !*caps.Modes {
			return withReason(fmt.Sprintf("%s on %s does not support changing permission_mode via session.modes", label, machineName))
		}
	}
	if model != "" && caps.Model != nil && !*caps.Model {
		return withReason(fmt.Sprintf("%s on %s does not support changing model via session.modes", label, machineName))
	}
	if effort != "" {
		if len(c.Efforts) > 0 && effort != "auto" && !slices.Contains(c.Efforts, effort) {
			return fmt.Errorf("%s on %s does not support effort %q (supported: %s). Nothing changed",
				label, machineName, effort, strings.Join(c.Efforts, ", "))
		}
		if caps.Modes != nil && !*caps.Modes && len(c.Efforts) == 0 && (caps.Model == nil || !*caps.Model) {
			return withReason(fmt.Sprintf("%s on %s does not support changing effort via session.modes", label, machineName))
		}
	}
	return nil
}

// ValidateSendEffort checks whether an effort override on agent_send is allowed for session c.
// It fails closed for exit commands, stopped/offline/resumed sessions, and incompatible capabilities.
func ValidateSendEffort(c proto.Session, label, machineName, effort string, resume, isStopped, isExit bool) error {
	if effort == "" {
		return nil
	}
	if isExit {
		return errors.New("effort cannot be changed when stopping an Agent with /exit or /quit; nothing was sent")
	}
	if isStopped || c.Status == proto.StatusOffline {
		return errors.New("effort on agent_send only adjusts a running Agent; omit effort when resuming or starting an offline Agent")
	}
	if resume {
		return errors.New("effort on agent_send cannot be combined with resume")
	}
	return ModesCapabilityRefusal(c, label, machineName, "", effort, "")
}

func pendingEffortOf(c proto.Session) string {
	if c.PendingEffort == nil {
		return ""
	}
	return strings.TrimSpace(*c.PendingEffort)
}

// NeedsEffortApply reports whether applying effort requires a session.modes RPC on c.
// When a pending effort change is already queued on the session, this always returns true
// so the caller can replace or clear it (choosing the confirmed effort clears pending_effort).
func NeedsEffortApply(c proto.Session, effort string) bool {
	if effort == "" {
		return false
	}
	if pendingEffortOf(c) != "" {
		return true
	}
	if effort != "auto" && c.Effort != "" && strings.EqualFold(strings.TrimSpace(c.Effort), effort) {
		return false
	}
	return true
}

// ApplySendEffort invokes session.modes with the requested effort (and queue_effort: true so busy
// Claude terminal sessions queue the switch rather than refusing) before agent_send dispatches text.
// It rejects deferred stopped-session saves (applied="resume") and fails closed on node errors.
// It returns the receipt suffix, whether session state was mutated, whether the change is queued, and any error.
func ApplySendEffort(
	ctx context.Context,
	call func(ctx context.Context, params map[string]any, out any) error,
	c proto.Session,
	label, machineName, effort string,
) (note string, mutated bool, queued bool, err error) {
	if !NeedsEffortApply(c, effort) {
		return "", false, false, nil
	}
	var reply struct {
		Changed       *bool  `json:"changed"`
		Applied       string `json:"applied"`
		PendingEffort string `json:"pending_effort"`
	}
	params := map[string]any{
		"session_id":   c.SessionID,
		"effort":       effort,
		"queue_effort": true,
	}
	if err := call(ctx, params, &reply); err != nil {
		return "", false, false, fmt.Errorf("%s on %s: %w; nothing was sent", label, machineName, err)
	}
	if reply.Applied == "resume" {
		return "", false, false, fmt.Errorf("%s on %s stopped and deferred effort %s to next start; nothing was sent", label, machineName, effort)
	}
	if reply.PendingEffort != "" {
		return fmt.Sprintf(" Effort %s queued for end of current turn.", reply.PendingEffort), true, true, nil
	}
	if reply.Changed != nil && !*reply.Changed {
		return "", false, false, nil
	}
	return fmt.Sprintf(" Effort set to %s.", effort), true, false, nil
}

// CompensateSendEffort handles confirmed post-modes send failure so neither a confirmed nor a
// queued effort mutation is left silently behind. When the send outcome is known to have failed,
// priorEffort is non-empty, and no intervening owner edit changed the active/pending effort, it
// attempts a bounded restore (with queue_effort: true so choosing the confirmed prior effort clears
// pending_effort). Otherwise it annotates sendErr accurately with the updated or queued effort.
func CompensateSendEffort(
	ctx context.Context,
	call func(ctx context.Context, params map[string]any, out any) error,
	latest proto.Session,
	priorEffort, requestedEffort string,
	queued bool,
	sendErr error,
	unknownOutcome bool,
) error {
	if sendErr == nil {
		return nil
	}
	prior := strings.TrimSpace(priorEffort)
	cur := strings.TrimSpace(latest.Effort)
	curPending := pendingEffortOf(latest)
	canRestore := false
	if !unknownOutcome && prior != "" && !strings.EqualFold(prior, requestedEffort) {
		if queued {
			// Restore/clear pending_effort only if no intervening change replaced it (and confirmed effort hasn't diverged).
			canRestore = (curPending == "" || strings.EqualFold(curPending, requestedEffort)) &&
				(cur == "" || strings.EqualFold(cur, prior) || strings.EqualFold(cur, requestedEffort))
		} else {
			canRestore = curPending == "" && (cur == "" || strings.EqualFold(cur, requestedEffort))
		}
	}
	if canRestore {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), effortRestoreTimeout)
		err := call(rctx, map[string]any{"session_id": latest.SessionID, "effort": prior, "queue_effort": true}, nil)
		cancel()
		if err == nil {
			return sendErr
		}
	}
	if queued {
		return fmt.Errorf("%w (note: effort %s remains queued on the session)", sendErr, requestedEffort)
	}
	return fmt.Errorf("%w (note: session effort was already updated to %s)", sendErr, requestedEffort)
}
