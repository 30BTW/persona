package assistant

import (
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

const compactBoundaryScanPageSize = 2000

// FindCompactBoundary scans transcript pages strictly after afterSeq and
// returns the ID of the first compact boundary (typed metadata or the
// canonical system notice), or "" if none is present yet.
func FindCompactBoundary(afterSeq int, fetchPage func(after, limit int) (items []proto.Item, more bool)) string {
	if fetchPage == nil {
		return ""
	}
	after := afterSeq
	for {
		page, more := fetchPage(after, compactBoundaryScanPageSize)
		for _, it := range page {
			after = max(after, it.Seq)
			if sessionassistant.CompactBoundaryAt(it) {
				return it.ID
			}
		}
		if !more || len(page) == 0 {
			return ""
		}
	}
}
