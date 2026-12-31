package managedworkspace

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

type reclaimStore interface {
	ReclaimCandidates(context.Context, string, taskworkspace.ReclaimWindow) ([]taskworkspace.ReclaimCandidate, error)
	ClaimWorkspaceReclaim(context.Context, taskworkspace.ReclaimCandidate, taskworkspace.ReclaimWindow) (*taskworkspace.Record, []taskworkspace.MergeProof, error)
	SaveWorkspaceReclaim(context.Context, taskworkspace.ReclaimCandidate, taskworkspace.Record) error
	SaveWorkspaceReclaimAt(context.Context, taskworkspace.ReclaimCandidate, taskworkspace.Record, time.Time, bool, bool) error
	TakeWorkspaceMergeProbes(context.Context, taskworkspace.ReclaimCandidate) ([]string, error)
}

// ReclaimWake coalesces task, PR and policy changes while a pass is running.
type ReclaimWake struct {
	once sync.Once
	wake chan struct{}
}

func (w *ReclaimWake) channel() chan struct{} {
	w.once.Do(func() { w.wake = make(chan struct{}, 1) })
	return w.wake
}

func (w *ReclaimWake) Notify() {
	select {
	case w.channel() <- struct{}{}:
	default:
	}
}

func (c Component) RunReclaim(ctx context.Context, wake *ReclaimWake, first time.Duration) {
	if _, ok := c.host.Store().(reclaimStore); ok {
		if _, err := c.retentionSetting(ctx, time.Now()); err != nil {
			c.host.Logf("workspace cleanup retention: %v", err)
		}
	}
	timer := time.NewTimer(first)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake.channel():
		case <-timer.C:
		}
		c.ReclaimClosed(ctx, time.Now())
		timer.Reset(time.Hour)
	}
}

func (c Component) retentionSetting(ctx context.Context, now time.Time) (taskworkspace.RetentionSetting, error) {
	return readRetentionSetting(ctx, c.host.Store(), now)
}

func readRetentionSetting(ctx context.Context, st platform.Store, now time.Time) (taskworkspace.RetentionSetting, error) {
	var saved taskworkspace.RetentionSetting
	if st == nil {
		return saved, errors.New("workspace cleanup needs the Manager store")
	}
	ok, err := st.Setting(ctx, taskworkspace.RetentionSettingKey, &saved)
	if err != nil {
		return saved, err
	}
	if !ok && !now.IsZero() {
		updater, canUpdate := st.(interface {
			UpdateSetting(context.Context, string, func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error)
		})
		if !canUpdate {
			return saved, errors.New("workspace cleanup cannot save its activation time")
		}
		raw, err := updater.UpdateSetting(ctx, taskworkspace.RetentionSettingKey, func(previous json.RawMessage) (json.RawMessage, error) {
			if previous != nil {
				return nil, nil
			}
			return json.Marshal(taskworkspace.RetentionSetting{Since: now.UTC()})
		})
		if err != nil {
			return saved, err
		}
		if err := json.Unmarshal(raw, &saved); err != nil {
			return saved, err
		}
	}
	// Dedicated policy row takes precedence over any legacy fields embedded in the
	// retention row so older Managers rewriting assistant.workspace_cleanup_retention
	// never wipe the newer switches during rolling upgrades or rollback.
	var policy taskworkspace.ReclaimPolicySetting
	if pOK, pErr := st.Setting(ctx, taskworkspace.ReclaimPolicySettingKey, &policy); pErr != nil {
		return saved, pErr
	} else if pOK {
		saved.ReclaimOnPRMerged = policy.ReclaimOnPRMerged
		saved.ReclaimOnArchive = policy.ReclaimOnArchive
	}
	return saved, nil
}

func (c Component) effectiveRetention(ctx context.Context, saved taskworkspace.RetentionSetting) taskworkspace.Retention {
	if saved.Override != "" {
		return saved.Override
	}
	return taskworkspace.RetentionFromLegacy(c.host.Hello(ctx).Assistant.ClosedWorktreeTTLHours)
}

func (c Component) Retention(ctx context.Context) taskworkspace.Retention {
	if c.host.Store() == nil {
		return c.effectiveRetention(ctx, taskworkspace.RetentionSetting{})
	}
	saved, err := c.retentionSetting(ctx, time.Time{})
	if err != nil {
		return ""
	}
	return c.effectiveRetention(ctx, saved)
}

// ReclaimPolicy returns the effective retention and lifecycle switches for /assistant.
func (c Component) ReclaimPolicy(ctx context.Context) (taskworkspace.Retention, bool, bool) {
	if c.host.Store() == nil {
		return c.effectiveRetention(ctx, taskworkspace.RetentionSetting{}), false, false
	}
	saved, err := c.retentionSetting(ctx, time.Time{})
	if err != nil {
		return "", false, false
	}
	return c.effectiveRetention(ctx, saved), saved.ReclaimOnPRMerged, saved.ReclaimOnArchive
}

// RetentionEdit prepares the retention row on the same store as the profile that will commit it.
// Unlike a reclaim pass it never writes the activation time separately.
func (c Component) RetentionEdit(ctx context.Context, st platform.Store, value taskworkspace.Retention, now time.Time) (taskworkspace.RetentionSetting, error) {
	return c.PolicyEdit(ctx, st, taskworkspace.PolicyPatch{Retention: &value}, now)
}

// PolicyEdit prepares the workspace cleanup retention and dedicated policy rows on the
// same store as the profile that commits them. Policy booleans are written into their own
// key (assistant.workspace_reclaim_policy) while assistant.workspace_cleanup_retention
// retains only the two legacy fields for rolling-upgrade compatibility with older Managers.
func (c Component) PolicyEdit(ctx context.Context, st platform.Store, patch taskworkspace.PolicyPatch, now time.Time) (taskworkspace.RetentionSetting, error) {
	saved, err := readRetentionSetting(ctx, st, time.Time{})
	if err != nil {
		return saved, err
	}
	if _, enabled := c.effectiveRetention(ctx, saved).Grace(); saved.Since.IsZero() || (patch.Retention != nil && !enabled) {
		saved.Since = now.UTC()
	}
	if patch.Retention != nil {
		saved.Override = *patch.Retention
	}
	if patch.ReclaimOnPRMerged != nil {
		saved.ReclaimOnPRMerged = *patch.ReclaimOnPRMerged
	}
	if patch.ReclaimOnArchive != nil {
		saved.ReclaimOnArchive = *patch.ReclaimOnArchive
	}
	return saved, nil
}

// PolicyRows prepares the exact setting keys to write atomically for a workspace policy patch.
func (c Component) PolicyRows(ctx context.Context, st platform.Store, patch taskworkspace.PolicyPatch, now time.Time) (map[string]any, error) {
	saved, err := c.PolicyEdit(ctx, st, patch, now)
	if err != nil {
		return nil, err
	}
	rows := map[string]any{}
	writePolicy := patch.ReclaimOnPRMerged != nil || patch.ReclaimOnArchive != nil
	if patch.Retention != nil {
		rows[taskworkspace.RetentionSettingKey] = taskworkspace.RetentionSetting{
			Override: saved.Override,
			Since:    saved.Since,
		}
		// Migrate legacy embedded switches (written before assistant.workspace_reclaim_policy
		// existed) before stripping them from assistant.workspace_cleanup_retention.
		if !writePolicy && (saved.ReclaimOnPRMerged || saved.ReclaimOnArchive) {
			hasPolicy, err := st.Setting(ctx, taskworkspace.ReclaimPolicySettingKey, &taskworkspace.ReclaimPolicySetting{})
			if err != nil {
				return nil, err
			}
			writePolicy = !hasPolicy
		}
	}
	if writePolicy {
		rows[taskworkspace.ReclaimPolicySettingKey] = taskworkspace.ReclaimPolicySetting{
			ReclaimOnPRMerged: saved.ReclaimOnPRMerged,
			ReclaimOnArchive:  saved.ReclaimOnArchive,
		}
		if patch.Retention == nil {
			// Ensure the activation timestamp exists when enabling policy switches before
			// an explicit retention edit has written the retention row.
			ok, err := st.Setting(ctx, taskworkspace.RetentionSettingKey, &taskworkspace.RetentionSetting{})
			if err != nil {
				return nil, err
			}
			if !ok {
				rows[taskworkspace.RetentionSettingKey] = taskworkspace.RetentionSetting{Since: saved.Since}
			}
		}
	}
	return rows, nil
}

// ReclaimClosed runs the automatic sweep over closed managed workspaces and,
// when enabled, safely reclaimable Persona/herdr-owned linked worktrees.
func (c Component) ReclaimClosed(ctx context.Context, now time.Time) {
	st, ok := c.host.Store().(reclaimStore)
	if !ok {
		return
	}
	saved, err := c.retentionSetting(ctx, now)
	if err != nil {
		c.host.Logf("workspace cleanup retention: %v", err)
		return
	}
	window := taskworkspace.ReclaimWindow{Setting: saved, Now: now}
	if grace, enabled := c.effectiveRetention(ctx, saved).Grace(); enabled {
		window.Cutoff = now.Add(-grace)
	}
	candidates, err := st.ReclaimCandidates(ctx, c.host.ManagerIdentity(), window)
	if err != nil {
		c.host.Logf("closed workspace lookup: %v", err)
		return
	}
	for _, candidate := range candidates {
		if ctx.Err() != nil {
			return
		}
		if err := c.reclaimClosed(ctx, st, candidate, window, now); err != nil {
			r, _ := candidate.Snapshot()
			c.host.Logf("closed workspace %s retained: %v", r.OperationID, err)
		}
	}
	c.ReclaimOwnedWorktrees(ctx, now)
}

func (c Component) reclaimClosed(ctx context.Context, st reclaimStore, candidate taskworkspace.ReclaimCandidate, window taskworkspace.ReclaimWindow, now time.Time) error {
	r, closedAt := candidate.Snapshot()
	if r.ReclaimClaim != nil && r.ReclaimClaim.Attempt < 0 {
		if now.Sub(r.ReclaimClaim.StartedAt) < 2*time.Minute || !c.storageNodeReachable(ctx, r.Plan.Source.MachineID) {
			return nil
		}
		_, err := c.finishSelectedStorage(ctx, st, candidate, nil, true)
		return err
	}
	hasMergedProof := len(r.DeliveryMerges) > 0
	abort := !window.IncludesMerged(closedAt, hasMergedProof)
	if abort && r.ReclaimClaim == nil {
		return nil
	}
	source := r.Plan.Source
	const pendingStart = "task_starting"
	if r.ReclaimDeferred(closedAt, now) {
		// A start can finish without releasing a persisted lease.
		if r.ReclaimError == nil || r.ReclaimError.Code != "worktree_in_use" ||
			r.ReclaimError.Reason != pendingStart || c.host.TaskStartOnWay(source.TodoID) {
			return nil
		}
	}
	problem := func(code string) *taskworkspace.Problem {
		return taskworkspace.Failure(code, taskworkspace.ReclaimMethod, r.OperationID, "", r.Plan.RootPath)
	}
	skip := func(p *taskworkspace.Problem) error {
		return st.SaveWorkspaceReclaimAt(ctx, candidate, taskworkspace.Record{Error: p}, now, false, false)
	}
	skipStart := func() error {
		p := problem("worktree_in_use")
		p.Reason = pendingStart
		return skip(p)
	}
	if device, ok := c.host.Device(ctx, source.MachineID); !ok || !device.Reachable {
		return skip(problem("node_unavailable"))
	}
	capability, err := c.Capabilities(ctx, source.MachineID, r.OperationID, r.Plan.RootPath)
	if err != nil || !capability.SafeReclaim || capability.Capability != taskworkspace.Capability {
		if err != nil {
			return skip(err.(*taskworkspace.Problem))
		}
		return skip(problem("unsupported"))
	}
	inspected, inspectDrift := false, false
	if r.ReclaimClaim == nil {
		if !r.OnlyLaunchUses() {
			return skip(problem("worktree_in_use"))
		}
		if c.host.TaskStartOnWay(source.TodoID) {
			return skipStart()
		}
		// Establish that the operation has a physical receipt before fencing
		// reopening. The actual safety checks happen during the removal RPC.
		seen, err := c.call(ctx, "inspect", r.Request())
		if err != nil {
			return skip(err.(*taskworkspace.Problem))
		}
		// Keep workspace_drift eligible for reclaim so reclaimCheckouts can still reconcile externally deleted
		// checkouts as removed, while non-recoverable inspect errors skip before claiming and count to dead-letter.
		if seen.Error != nil && seen.Error.Code != "workspace_drift" {
			return skip(seen.Error)
		}
		inspected = true
		inspectDrift = seen.Error != nil && seen.Error.Code == "workspace_drift"
		if seen.NodeOperationID != r.OperationID || seen.WorkspaceID != r.WorkspaceID || seen.InputDigest != r.InputDigest || seen.Plan.Digest != r.Plan.Digest {
			return skip(problem("identity_mismatch"))
		}
		if reader, ok := c.host.(interface {
			ObserveWorkspaceMerge(context.Context, string, string)
		}); ok {
			urls, err := st.TakeWorkspaceMergeProbes(ctx, candidate)
			if err != nil {
				return err
			}
			for _, url := range urls {
				reader.ObserveWorkspaceMerge(ctx, source.TodoID, url)
			}
		}
	}
	var merges []taskworkspace.MergeProof
	if !abort {
		if c.host.TaskStartOnWay(source.TodoID) {
			return skipStart()
		}
		claimed, evidence, err := st.ClaimWorkspaceReclaim(ctx, candidate, window)
		if err != nil {
			return err
		}
		r, merges = *claimed, evidence
		candidate = taskworkspace.NewReclaimCandidate(r, closedAt)
	}
	if r.ReclaimClaim == nil {
		return nil
	}
	req := r.Request()
	req.Reclaim = &taskworkspace.ReclaimRequest{Attempt: r.ReclaimClaim.Attempt, Abort: abort, Merges: merges, ReconcileLaunches: !abort}
	result, err := c.call(ctx, taskworkspace.ReclaimMethod, req)
	if err != nil {
		result.Error = err.(*taskworkspace.Problem)
	} else if result.ReclaimAttempt != req.Reclaim.Attempt && result.Error == nil {
		result.Error = problem("operation_unknown")
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return st.SaveWorkspaceReclaimAt(saveCtx, candidate, result, now, inspected, inspectDrift)
}
