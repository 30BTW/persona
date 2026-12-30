package turnread

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// FetchLastTurns reads the latest turns of machine/sid, strips any proven-neutral
// trailing server-restart notice (backfilling earlier pages when needed), and splits
// the result into the earlier and latest turn.
func FetchLastTurns(ctx context.Context, base platform.Base, machine, sid string, turns int) ([]proto.Item, []proto.Item, error) {
	var res struct {
		Items      []proto.Item `json:"items"`
		History    string       `json:"history"`
		HasMore    bool         `json:"has_more"`
		MoreBefore bool         `json:"more_before"`
		More       bool         `json:"more"`
		Partial    bool         `json:"partial"`
		Fallback   bool         `json:"fallback"`
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := base.Call(cctx, machine, assistantwire.DeviceSessionItems, map[string]any{"session_id": sid, "turns": turns}, &res); err != nil {
		return nil, nil, err
	}
	items := res.Items
	if !res.Partial && !res.Fallback {
		items = ResolveNeutralServerRestart(cctx, base, machine, sid, nil, res.Items, res.HasMore || res.MoreBefore || res.More, res.History)
	}
	// The judgment must read the same answer that the native end closed.
	earlier, last := SplitLastTurn(transcript.WithoutCompletionPlaceholders(items))
	return earlier, last, nil
}

// ResolveNeutralServerRestart drops a trailing server-restart notice after a closed turn
// only when the full session transcript (backfilling earlier pages via before_seq when
// needed) and session row prove nothing was running when the restart arrived. Any load
// error, partial page, history change, lack of progress, or page-limit hit keeps items intact.
func ResolveNeutralServerRestart(ctx context.Context, base platform.Base, machine, sid string, row *proto.Session, items []proto.Item, hasMore bool, history string) []proto.Item {
	if !transcript.HasTrailingServerRestartNoticeAfterTurnEnd(items) {
		return items
	}
	if row == nil {
		if c, ok := base.Session(ctx, machine, sid); ok {
			row = &c
		}
	}
	return transcript.ResolveNeutralServerRestart(ctx, items, hasMore, history, row, func(bctx context.Context, beforeSeq int) ([]proto.Item, bool, string, error) {
		var earlier struct {
			Items      []proto.Item `json:"items"`
			History    string       `json:"history"`
			HasMore    bool         `json:"has_more"`
			MoreBefore bool         `json:"more_before"`
			More       bool         `json:"more"`
			Partial    bool         `json:"partial"`
			Fallback   bool         `json:"fallback"`
		}
		if err := base.Call(bctx, machine, assistantwire.DeviceSessionItems, map[string]any{
			"session_id": sid, "turns": 10, "before_seq": beforeSeq, "lazy_images": true,
		}, &earlier); err != nil {
			return nil, false, "", err
		}
		if earlier.Partial || earlier.Fallback {
			return nil, false, "", errors.New("partial or fallback earlier transcript page")
		}
		return earlier.Items, earlier.HasMore || earlier.MoreBefore || earlier.More, earlier.History, nil
	})
}
