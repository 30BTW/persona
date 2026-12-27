package assistantwire

import (
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// WorkspaceRetention is the effective policy on /assistant. Hour values also represent
// existing manager.json settings that predate the presets.
type WorkspaceRetention string

const (
	WorkspaceRetentionOff       WorkspaceRetention = "off"
	WorkspaceRetentionImmediate WorkspaceRetention = "immediate"
	WorkspaceRetentionDefault   WorkspaceRetention = "24h"
	MaxWorkspaceRetentionHours                     = 24 * 365
)

func WorkspaceRetentionFromLegacy(hours *int) WorkspaceRetention {
	if hours == nil {
		return WorkspaceRetentionDefault
	}
	if *hours <= 0 || *hours > MaxWorkspaceRetentionHours {
		return WorkspaceRetentionOff
	}
	return WorkspaceRetention(strconv.Itoa(*hours) + "h")
}

func (r WorkspaceRetention) Grace() (time.Duration, bool) {
	if r == WorkspaceRetentionImmediate {
		return 0, true
	}
	text, ok := strings.CutSuffix(string(r), "h")
	hours, err := strconv.Atoi(text)
	return time.Duration(hours) * time.Hour, ok && err == nil && hours > 0 && hours <= MaxWorkspaceRetentionHours && strconv.Itoa(hours) == text
}

const (
	WorkspaceRetentionSettingKey = "assistant.workspace_cleanup_retention"
	// WorkspaceReclaimPolicySettingKey persists the newer lifecycle boolean switches
	// in a dedicated setting row so older Managers rewriting assistant.workspace_cleanup_retention
	// into the legacy two-field struct cannot erase them during rolling upgrades or rollback.
	WorkspaceReclaimPolicySettingKey = "assistant.workspace_reclaim_policy"
)

// WorkspaceReclaimPolicySetting holds the opt-in lifecycle policy switches stored
// independently of WorkspaceRetentionSetting for rolling-upgrade safety.
type WorkspaceReclaimPolicySetting struct {
	ReclaimOnPRMerged bool `json:"reclaim_on_pr_merged,omitempty"`
	ReclaimOnArchive  bool `json:"reclaim_on_archive,omitempty"`
}

// WorkspaceRetentionSetting keeps the upgrade boundary even when older Managers write
// the general profile. An empty override inherits the legacy configuration.
type WorkspaceRetentionSetting struct {
	Override          WorkspaceRetention `json:"retention,omitempty"`
	Since             time.Time          `json:"effective_since"`
	ReclaimOnPRMerged bool               `json:"reclaim_on_pr_merged,omitempty"`
	ReclaimOnArchive  bool               `json:"reclaim_on_archive,omitempty"`
}

// WorkspacePolicyPatch is a partial update to the persisted workspace cleanup policy.
type WorkspacePolicyPatch struct {
	Retention         *WorkspaceRetention
	ReclaimOnPRMerged *bool
	ReclaimOnArchive  *bool
}

type WorkspaceReclaimWindow struct {
	Setting WorkspaceRetentionSetting
	Cutoff  time.Time
	Now     time.Time
}

func (w WorkspaceReclaimWindow) Includes(closedAt time.Time) bool {
	return !w.Setting.Since.IsZero() && !closedAt.Before(w.Setting.Since) && !closedAt.After(w.Cutoff)
}

// IncludesMerged reports whether a closed task with verified delivery PR merge evidence
// is eligible for automatic reclamation under this window. When reclaim_on_pr_merged is
// enabled, a verified merged closure skips the post-close retention wait while still
// honoring the activation boundary and active policy.
func (w WorkspaceReclaimWindow) IncludesMerged(closedAt time.Time, hasMergedProof bool) bool {
	if w.Includes(closedAt) {
		return true
	}
	if !hasMergedProof || !w.Setting.ReclaimOnPRMerged || w.Setting.Since.IsZero() || w.Cutoff.IsZero() {
		return false
	}
	if closedAt.Before(w.Setting.Since) {
		return false
	}
	return w.Now.IsZero() || !closedAt.After(w.Now)
}

// WorkspaceReclaimSummaryReport aggregates safely reclaimable worktrees across
// online machines owned by the Manager.
type WorkspaceReclaimSummaryReport struct {
	WorktreeCount   int                              `json:"worktree_count"`
	EstimatedBytes  int64                            `json:"estimated_bytes"`
	SizePartial     bool                             `json:"size_partial,omitempty"`
	OnlineMachines  int                              `json:"online_machines"`
	OfflineMachines int                              `json:"offline_machines"`
	ScannedMachines int                              `json:"scanned_machines"`
	Partial         bool                             `json:"partial,omitempty"`
	Cached          bool                             `json:"cached,omitempty"`
	CollectedAt     time.Time                        `json:"collected_at,omitzero"`
	Machines        []WorkspaceReclaimMachineSummary `json:"machines"`
}

// WorkspaceReclaimMachineSummary is one machine's contribution to WorkspaceReclaimSummaryReport.
type WorkspaceReclaimMachineSummary struct {
	MachineID      wireids.MachineID `json:"machine_id"`
	Name           string            `json:"name,omitempty"`
	Reachable      bool              `json:"reachable"`
	WorktreeCount  int               `json:"worktree_count"`
	EstimatedBytes int64             `json:"estimated_bytes"`
	SizePartial    bool              `json:"size_partial,omitempty"`
	Partial        bool              `json:"partial,omitempty"`
	Unavailable    string            `json:"unavailable,omitempty"`
}

// WorkspaceReclaimRunRequest requests a dry-run preview or confirmed safe reclaim
// across all currently ready worktrees on online machines.
type WorkspaceReclaimRunRequest struct {
	DryRun  bool `json:"dry_run,omitempty"`
	Confirm bool `json:"confirm,omitempty"`
}

// WorkspaceReclaimRunReport summarizes a fleet-wide safe worktree reclaim pass.
type WorkspaceReclaimRunReport struct {
	DryRun         bool                             `json:"dry_run"`
	RemovedCount   int                              `json:"removed_count"`
	SkippedCount   int                              `json:"skipped_count"`
	EstimatedBytes int64                            `json:"estimated_bytes"`
	SizePartial    bool                             `json:"size_partial,omitempty"`
	FreedBytes     *int64                           `json:"freed_bytes,omitempty"`
	Partial        bool                             `json:"partial,omitempty"`
	Machines       []WorkspaceReclaimMachineOutcome `json:"machines"`
}

// WorkspaceReclaimMachineOutcome is one machine's result in WorkspaceReclaimRunReport.
type WorkspaceReclaimMachineOutcome struct {
	MachineID      wireids.MachineID `json:"machine_id"`
	Name           string            `json:"name,omitempty"`
	RemovedCount   int               `json:"removed_count"`
	SkippedCount   int               `json:"skipped_count"`
	EstimatedBytes int64             `json:"estimated_bytes"`
	FreedBytes     *int64            `json:"freed_bytes,omitempty"`
	Unavailable    string            `json:"unavailable,omitempty"`
}
