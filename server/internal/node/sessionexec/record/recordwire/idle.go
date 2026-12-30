//persona:layer contract
package recordwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// IdleCompactionState is the persisted user-idle clock and unattended
// compaction attempt latch for a main or leader conversation.
type IdleCompactionState struct {
	Policy           assistantwire.IdleCompaction `json:"policy"`
	Since            time.Time                    `json:"since"`
	Tokens           int                          `json:"tokens"`
	Attempted        bool                         `json:"attempted"`
	AttemptStartedAt time.Time                    `json:"attempt_started_at,omitzero"`
	Retried          bool                         `json:"retried,omitempty"`
}

// AgyIdleMarker is one persisted Antigravity idle-compaction watermark
// (unreadable row time or successful compacted row time).
type AgyIdleMarker struct {
	RowUpdatedAt time.Time `json:"row_updated_at,omitzero"`
}
