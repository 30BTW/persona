package transcript

import (
	"crypto/sha256"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// ResumeWindow accepts a bounded suffix without the delivery ID only if
// the latest ordinary prompt is an unambiguous match for the admitted input.
// An earlier identical prompt must not win the normal first-match scan.
func ResumeWindow(items []proto.Item, id string, hash []byte, admitted time.Time) ([]proto.Item, bool) {
	if IsSystemTurnID(id) || len(hash) != sha256.Size || admitted.IsZero() {
		return nil, false
	}
	earliest := admitted.Add(-serverRestartKillSkew)
	match, latest := -1, -1
	for i, it := range items {
		if it.Role != "user" || it.ToolUseID != "" || (it.Kind != proto.KindText && it.Kind != proto.KindImage) ||
			it.From != "" || it.Injected != nil || prompts.ItemSource(it) != nil || prompts.ParseInjected(it.Text) != nil {
			continue
		}
		latest = i
		if it.ClientMsgID != "" || it.Kind != proto.KindText || it.FullSize > 0 ||
			!it.TS.IsZero() && it.TS.Before(earliest) || !matchesTurnTextHash(it.Text, hash) {
			continue
		}
		if match >= 0 {
			return nil, false
		}
		match = i
	}
	if match < 0 || match != latest {
		return nil, false
	}
	return items[match:], true
}
