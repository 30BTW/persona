package taskworkspace

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

type Retention = assistantwire.WorkspaceRetention
type RetentionSetting = assistantwire.WorkspaceRetentionSetting
type ReclaimWindow = assistantwire.WorkspaceReclaimWindow
type MergeProof = repositorywire.WorkspaceMergeProof
type ReclaimClaim = repositorywire.WorkspaceReclaimClaim
type ReclaimRequest = repositorywire.WorkspaceReclaimRequest

const (
	RetentionOff        = assistantwire.WorkspaceRetentionOff
	RetentionImmediate  = assistantwire.WorkspaceRetentionImmediate
	RetentionSettingKey = assistantwire.WorkspaceRetentionSettingKey
	MaxRetentionHours   = assistantwire.MaxWorkspaceRetentionHours
	ReclaimMethod       = "reclaim"
)

func RetentionFromLegacy(hours *int) Retention {
	return assistantwire.WorkspaceRetentionFromLegacy(hours)
}

// ReclaimCandidate is a workspace revision tied to one completion.
type ReclaimCandidate struct {
	record   Record
	closedAt time.Time
}

func NewReclaimCandidate(record Record, closedAt time.Time) ReclaimCandidate {
	return ReclaimCandidate{record: record, closedAt: closedAt}
}

func (c ReclaimCandidate) Snapshot() (Record, time.Time) { return c.record, c.closedAt }
