package assistant

import (
	"slices"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// CompactBoundaryAt reports whether an item is a compact boundary (typed
// metadata or the canonical system notice).
func CompactBoundaryAt(it proto.Item) bool {
	return it.Compact != nil || (it.Role == "system" && it.Kind == proto.KindNotice && it.Text == transcript.CompactedNotice)
}

// TagAutomaticCompactItems marks the items whose compact boundary is bound to
// an auto attribution with Trigger="auto". It clones items only when it
// changes them.
func TagAutomaticCompactItems(items []proto.Item, records []recordwire.AutomaticCompact, history string) []proto.Item {
	var cloned bool
	for i, it := range items {
		if !CompactBoundaryAt(it) {
			continue
		}
		bound := slices.ContainsFunc(records, func(r recordwire.AutomaticCompact) bool {
			return r.History == history && r.Boundary != "" && r.Boundary == it.ID
		})
		if !bound {
			continue
		}
		if !cloned {
			items = slices.Clone(items)
			cloned = true
		}
		compact := proto.Compact{}
		if it.Compact != nil {
			compact = *it.Compact
		}
		compact.Trigger = "auto"
		items[i].Compact = &compact
	}
	return items
}
