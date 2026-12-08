package modapi

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	// ReviewSharesListToolName is the read-only assistant MCP tool listing external review snapshots.
	ReviewSharesListToolName = "review_shares_list"
	// ReviewCommentsGetToolName is the read-only assistant MCP tool fetching external review feedback.
	ReviewCommentsGetToolName = "review_comments_get"
)

// ReviewCommentsGetRequest configures a review_comments_get query over ReviewSharesPort.
type ReviewCommentsGetRequest struct {
	ID              assistantwire.ReviewShareID
	SectionKey      string
	IncludeComments bool
}

// ReviewSharesPort exposes read-only external snapshot review queries to modules without coupling to hub RPCs.
type ReviewSharesPort interface {
	ListShares(ctx context.Context, req assistantwire.ReviewsListParams) (string, error)
	GetComments(ctx context.Context, req ReviewCommentsGetRequest) (string, error)
}
