package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// MemoryDreamProgressRecord and the intent and receipt records are the persisted settings
// contract. The public history projects only the fields in MemoryDreamStatus.
type MemoryDreamProgressRecord struct {
	Machine   string
	Session   string
	Seq       int
	History   string
	CheckedAt time.Time
}

type MemoryDreamStyleEntityID string

type MemoryDreamStyleEntityKind string

const (
	MemoryDreamStyleChat   MemoryDreamStyleEntityKind = "chats"
	MemoryDreamStylePerson MemoryDreamStyleEntityKind = "people"
)

type MemoryDreamChangeIntent struct {
	Before, After, Summary string
	Sources                []MemoryDreamSource

	Progress      *MemoryDreamProgressRecord
	Cwd, Revision string

	StyleKind                     MemoryDreamStyleEntityKind
	StyleRevision                 string
	StyleID                       MemoryDreamStyleEntityID
	StyleWatermark, StyleOldestID int64
	StyleCutoff                   time.Time
}

type MemoryDreamRunIntent struct {
	ID        MemoryDreamOperationID
	Kind      MemoryDreamKind
	StartedAt time.Time
	Change    *MemoryDreamChangeIntent
}

type MemoryDreamRunReceipt struct {
	MemoryDreamRunIntent
	State      MemoryDreamState
	Reason     MemoryDreamReason
	FinishedAt time.Time
	Undo       MemoryDreamUndo
}

type MemoryDreamWriteState string

const (
	MemoryDreamWriteApplied   MemoryDreamWriteState = "applied"
	MemoryDreamWriteUnchanged MemoryDreamWriteState = "unchanged"
	MemoryDreamWriteUndone    MemoryDreamWriteState = "undone"
	MemoryDreamWriteConflict  MemoryDreamWriteState = "conflict"
	MemoryDreamWriteMissing   MemoryDreamWriteState = "missing"
)

type MemoryDreamWriteResult struct {
	State MemoryDreamWriteState `json:"state"`
}

// These snapshots and receipts cross the node memory RPC and assistant session read.
type MemoryDreamSnapshot struct {
	Note          *string `json:"note"`
	Body          string  `json:"body"`
	Index         string  `json:"index"`
	Transactional bool    `json:"transactional"`
	Revision      string  `json:"revision"`
}

type MemoryDreamTranscriptPage struct {
	Items   []proto.Item `json:"items"`
	History string       `json:"history"`
}

// The style worker keeps a separate watermark for each eligible contact or conversation.
type MemoryDreamStyleEntityCheckpoint struct {
	LastProcessedID int64     `json:"last_processed_id"`
	UpdatedAt       time.Time `json:"updated_at"`
}

type MemoryDreamStyleCheckpoint struct {
	CheckedAt time.Time                                   `json:"checked_at,omitzero"`
	Entities  map[string]MemoryDreamStyleEntityCheckpoint `json:"entities,omitempty"`
}
