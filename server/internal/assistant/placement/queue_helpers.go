package placement

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/i18n"
)

// IsMachineResourceGateKey reports whether key identifies a per-machine resource/facts admission refusal
// re-evaluated against machine limits on queue wakeups.
func IsMachineResourceGateKey(key string) bool {
	switch key {
	case "assistant-tasks.admission_procs",
		"assistant-tasks.admission_load",
		"assistant-tasks.admission_memory", "assistant-tasks.admission_memory_total", "assistant-tasks.admission_memory_reserve", "assistant-tasks.admission_host_memory",
		"assistant-tasks.admission_slots",
		"assistant-tasks.admission_swap",
		"assistant-tasks.admission_swap_memory",
		admissionline.FreeDiskKey, admissionline.FreeDiskUnknownKey,
		"assistant-tasks.admission_stale",
		"assistant-tasks.admission_no_metrics",
		"assistant-tasks.admission_no_cores",
		"assistant-tasks.admission_memory_ambiguous",
		admissionline.ResourceLockBusyKey:
		return true
	}
	return false
}

// StandingRevokedError returns the HTTP 422 placement error when standing authorizations forbid placement.
func StandingRevokedError(changedDuringPlacement bool) error {
	msg := "standing authorization was revoked for this computer and directory; owner confirmation is required"
	if changedDuringPlacement {
		msg = "standing authorizations changed during placement; owner confirmation is required"
	}
	return NewHTTPError(http.StatusUnprocessableEntity, "standing_revoked", errors.New(msg), nil)
}

// NormalizeDecision computes canonical (status, choice, target) fields before persisting a placement record.
func NormalizeDecision(status, choice, target, requested, sessionID, errMsg string) (outStatus, outChoice, outTarget string) {
	if sessionID != "" && errMsg == "" && status != "failed" {
		if choice == "" {
			choice = requested
			if target != "" {
				choice = target
			}
		}
		if target == "" {
			target = choice
		}
		return "chosen", choice, target
	}
	// Never persist a confirmed choice without a confirmed session_id.
	if choice != "" {
		if target == "" {
			target = choice
		}
		choice = ""
	}
	if status == "" || status == "chosen" {
		if errMsg != "" {
			return "failed", choice, target
		}
		return "pending", choice, target
	}
	return status, choice, target
}

// EffectiveDecisionStatus derives the UI-visible status from persisted placement fields.
func EffectiveDecisionStatus(status, sessionID, errMsg string) string {
	if status == "failed" {
		return "failed"
	}
	if sessionID != "" && errMsg == "" {
		return "chosen"
	}
	if errMsg != "" {
		return "failed"
	}
	return "pending"
}

// NextFallbackWait computes updated (attempt, queuedAt) when a fallback cycle fails, resetting the 30m clock
// when transitioning out of a CapacityOnly wait.
func NextFallbackWait(prevCapOnly, capOnly bool, attempt int, queuedAt, now time.Time) (int, time.Time) {
	if prevCapOnly && !capOnly {
		return 1, now
	}
	return attempt + 1, queuedAt
}

// ParsePlacementCallerHeaders validates assistant role and extension headers on placement API requests.
func ParsePlacementCallerHeaders(r *http.Request, roleHeader, roleFull, roleExtension, extensionHeader string) (fromExt bool, extID string, err error) {
	role := r.Header.Get(roleHeader)
	if role != "" && role != roleFull && role != roleExtension {
		return false, "", errors.New("read-only role cannot access placement scheduling")
	}
	if role == roleExtension {
		extID = strings.TrimSpace(r.Header.Get(extensionHeader))
		if extID == "" {
			return false, "", errors.New("the extension of this request is unknown")
		}
		return true, extID, nil
	}
	return false, "", nil
}

// ClassifyBindSessionReply decodes a devices.call session start response into ("chosen"|"pending"|"failed", sessionID, errMsg).
func ClassifyBindSessionReply(out json.RawMessage, callErr error, startUnknown bool) (status, sessionID, errMsg string) {
	var result struct {
		Session struct {
			ID         string `json:"session_id"`
			StartError string `json:"start_error"`
		} `json:"session"`
	}
	if callErr == nil && json.Unmarshal(out, &result) == nil {
		if result.Session.StartError != "" {
			return "failed", "", result.Session.StartError
		}
		if result.Session.ID != "" {
			return "chosen", result.Session.ID, ""
		}
		return "failed", "", "session start returned no session_id"
	}
	if callErr != nil {
		if startUnknown {
			return "pending", "", ""
		}
		return "failed", "", callErr.Error()
	}
	return "failed", "", "session start returned invalid reply"
}

// DecodeAssignAction decodes and validates the pending-placement assign request body.
func DecodeAssignAction(w http.ResponseWriter, r *http.Request) (todoID, machine, reason string, version int, forceMachine bool, forceReason string, ok bool) {
	var in struct {
		Machine      string `json:"machine"`
		Reason       string `json:"reason"`
		Version      int    `json:"version"`
		ForceMachine bool   `json:"force_machine"`
		ForceReason  string `json:"force_reason"`
	}
	todoID, ok = DecodeAction(w, r, &in)
	if !ok {
		return "", "", "", 0, false, "", false
	}
	machine, reason = strings.TrimSpace(in.Machine), strings.TrimSpace(in.Reason)
	if machine == "" {
		apierr.Write(w, http.StatusBadRequest, errors.New("machine is required"))
		return "", "", "", 0, false, "", false
	}
	if in.Version <= 0 {
		apierr.Write(w, http.StatusBadRequest, errors.New("version must be a positive integer"))
		return "", "", "", 0, false, "", false
	}
	return todoID, machine, reason, in.Version, in.ForceMachine, in.ForceReason, true
}

// DecodeDeferAction decodes and validates the pending-placement defer request body.
func DecodeDeferAction(w http.ResponseWriter, r *http.Request) (todoID, reason string, nextAt time.Time, version int, ok bool) {
	var in struct {
		Reason  string    `json:"reason"`
		NextAt  time.Time `json:"next_at"`
		Version int       `json:"version"`
	}
	todoID, ok = DecodeAction(w, r, &in)
	if !ok {
		return "", "", time.Time{}, 0, false
	}
	if reason = strings.TrimSpace(in.Reason); reason == "" {
		apierr.Write(w, http.StatusBadRequest, errors.New("reason is required"))
		return "", "", time.Time{}, 0, false
	}
	if in.Version <= 0 {
		apierr.Write(w, http.StatusBadRequest, errors.New("version must be a positive integer"))
		return "", "", time.Time{}, 0, false
	}
	return todoID, reason, in.NextAt, in.Version, true
}

// CheckPendingWaitVersion validates that a pending queue wait matches expected.
func CheckPendingWaitVersion(pending bool, machine string, curVer, expected int) error {
	if !pending {
		return CASError("already_assigned", expected, 0, machine)
	}
	if curVer <= 0 {
		curVer = 1
	}
	if curVer != expected {
		return CASError("version_mismatch", expected, curVer, "")
	}
	return nil
}

// BuildAssignResponse builds the JSON response map for a committed pending-placement assign call.
func BuildAssignResponse(planID, todoID, machine, cwd, placementID, status string, warnings []string) map[string]any {
	out := map[string]any{
		"assigned": true, "plan_id": planID, "todo_id": todoID, "machine": machine,
		"cwd": cwd, "placement_id": placementID, "placement_status": status,
	}
	if len(warnings) > 0 {
		out["warnings"] = warnings
	}
	return out
}

// ClassifyTargetUnreachable maps an unreachable device state to its HTTP placement error (and timeout flag).
func ClassifyTargetUnreachable(online, timedOut bool, label string, offlineErr, unavailErr error) (isTimeout bool, err error) {
	if timedOut {
		return true, context.DeadlineExceeded
	}
	if online {
		return false, NewHTTPError(http.StatusServiceUnavailable, "node_reconnecting", unavailErr, nil)
	}
	return false, NewHTTPError(http.StatusUnprocessableEntity, "machine_offline", offlineErr, nil)
}

// ClassifyLocalWorkspaceFailure maps CheckCandidateWorkspaceLocal's failKey to its HTTP placement error.
func ClassifyLocalWorkspaceFailure(failKey, label, cwd string, scratchErr func() error) error {
	switch failKey {
	case "scratch_unsupported":
		return NewHTTPError(http.StatusUnprocessableEntity, "scratch_unsupported", scratchErr(), nil)
	case "directory_unknown":
		return NewHTTPError(http.StatusUnprocessableEntity, "directory_unknown", fmt.Errorf("computer %q has not reported a home directory to expand %q", label, cwd), nil)
	case "assistant_workspace":
		return NewHTTPError(http.StatusUnprocessableEntity, "agent_assistant_workspace", i18n.Err("rpc-errors.agent_assistant_workspace"), nil)
	}
	return nil
}

// ClampSweepWake folds both retryWait and optional un-capped deadline bounds into nextWake.
func ClampSweepWake(nextWake, maxWait, retryWait time.Duration, capOnly bool, queuedAt, now time.Time) time.Duration {
	if retryWait > 0 {
		nextWake = ClampWake(nextWake, retryWait)
	}
	if !capOnly {
		nextWake = ClampWake(nextWake, maxWait-now.Sub(queuedAt))
	}
	return nextWake
}

// ClassifyResolveWorkspace extracts the rpc.Error Code when present and delegates to ClassifyResolveWorkspaceError.
func ClassifyResolveWorkspace(ctx context.Context, machineID string, budget time.Duration, err error, extractCode func(error) string) (timedOut bool, out error) {
	code := ""
	if extractCode != nil {
		code = extractCode(err)
	}
	return ClassifyResolveWorkspaceError(ctx, machineID, budget, err, code)
}

// RetryMissingLauncherTargets selects candidates whose only structural exclusion is "launcher_missing"
// (allowing capacity-only hits alongside it) and clears their "launcher_missing" hit before Pass 2.
func RetryMissingLauncherTargets(visit func(func(machine string, hits []string, clearMissing func()))) map[string]bool {
	var retry map[string]bool
	visit(func(machine string, hits []string, clearMissing func()) {
		hasMissing := false
		var other []string
		for _, k := range hits {
			if k == "launcher_missing" {
				hasMissing = true
			} else {
				other = append(other, k)
			}
		}
		if hasMissing && (len(other) == 0 || admissionline.PlacementCapacityOnly(map[string][]string{machine: other}, "")) {
			if retry == nil {
				retry = make(map[string]bool)
			}
			retry[machine] = true
			clearMissing()
		}
	})
	return retry
}

// ClassifyResolveWorkspaceError maps resolveTaskWorkspace failure (timeout vs scratch_unsupported vs workspace_unavailable).
func ClassifyResolveWorkspaceError(ctx context.Context, machineID string, budget time.Duration, err error, code string) (timedOut bool, out error) {
	if timeout := AssignRPCError(ctx, machineID, budget, err); timeout != nil {
		return true, timeout
	}
	if code != "scratch_unsupported" {
		code = "workspace_unavailable"
	}
	return false, NewHTTPError(http.StatusUnprocessableEntity, code, err, nil)
}

// WakeSignal coalesces notifications onto a lazily allocated 1-buffered channel.
type WakeSignal struct {
	mu sync.Mutex
	ch chan struct{}
}

// Chan returns the lazily allocated 1-buffered notification channel.
func (w *WakeSignal) Chan() chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ch == nil {
		w.ch = make(chan struct{}, 1)
	}
	return w.ch
}

// Signal sends a non-blocking wake notification.
func (w *WakeSignal) Signal() {
	select {
	case w.Chan() <- struct{}{}:
	default:
	}
}
