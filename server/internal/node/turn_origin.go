package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// tagTurnOrigin applies the same botmux and echo ClientMsgID/Source bindings to TurnOrigin's items that session.items
// applies to its paged items, without mutating image payloads (TurnOrigin carries metadata-only light items).
func (n *Node) tagTurnOrigin(ctx context.Context, sid string, f *transcript.File, origin *proto.TurnOrigin) *proto.TurnOrigin {
	if origin == nil || !origin.Complete {
		return origin
	}
	tag := func(items []proto.Item) []proto.Item {
		if len(items) == 0 {
			return nil
		}
		items = n.applyBotmuxTurns(ctx, sid, f, items, false)
		return n.echoes.tag(sid, echoInTranscript, items)
	}
	cp := origin.Clone()
	if cp.Opening != nil {
		tagged := tag([]proto.Item{*cp.Opening})
		if len(tagged) > 0 {
			op := tagged[0]
			cp.Opening = &op
		}
	}
	cp.UserItems = tag(cp.UserItems)
	cp.BriefItems = tag(cp.BriefItems)
	return cp
}
