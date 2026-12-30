package larkgate

import (
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// EnforceOutboundPreviewReviewFloor requires full-card review for outward lark-cli cards that produce no usable
// preview (multi-call, dynamic, inline preview off) or a truncated/empty body.
func EnforceOutboundPreviewReviewFloor(ix *proto.Interaction) {
	if ix == nil || !ix.OutwardWrite {
		return
	}
	ix.EnforceMessagePreviewReviewFloor()
	if p := ix.MessagePreview; p == nil || p.Truncated || strings.TrimSpace(p.Body) == "" {
		ix.RequiresReview = true
	}
}
