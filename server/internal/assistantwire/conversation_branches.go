package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// RouteConversationBranch serves read-only historical branch snapshots on demand (#18238).
const RouteConversationBranch = "GET /api/v1/assistant/conversations/{mid}/{sid}/branches/{branch_id}"

// Node RPC methods invoked by the Assistant Manager for conversation rewind and history branches (#18238).
const (
	DeviceSessionRewind        = "session.rewind"
	DeviceSessionItem          = "session.item"
	DeviceSessionBranches      = "session.branches"
	DeviceSessionBranchSubtree = "session.branch_subtree"
)

func init() {
	Routes = append(Routes, RouteConversationBranch)
}

// ConversationBranchResponse is the wire response for GET /api/v1/assistant/conversations/{mid}/{sid}/branches/{branch_id}.
type ConversationBranchResponse struct {
	BranchID           proto.BranchID      `json:"branch_id"`
	GroupID            proto.BranchGroupID `json:"group_id"`
	AnchorItemID       proto.ItemID        `json:"anchor_item_id"`
	ReplacedItemID     proto.ItemID        `json:"replaced_item_id"`
	SupersededByItemID proto.ItemID        `json:"superseded_by_item_id,omitempty"`
	VersionIndex       int                 `json:"version_index"`
	Total              int                 `json:"total,omitempty"`
	ReturnVersionIndex int                 `json:"return_version_index,omitempty"`
	Kind               proto.BranchKind    `json:"kind"`
	Source             proto.BranchSource  `json:"source"`
	ReadOnly           bool                `json:"read_only"`
	Partial            bool                `json:"partial"`
	ItemCount          int                 `json:"item_count"`
	CreatedAt          time.Time           `json:"created_at,omitzero"`
	Items              []proto.Item        `json:"items"`
	Feed               []FeedItem          `json:"feed"`
}
