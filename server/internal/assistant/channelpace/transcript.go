package channelpace

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Transcript is a conversation's transcript as the assistant reads it, over the hub's bus (channel.ReadTurn's source).
type Transcript struct {
	call             func(ctx context.Context, machine, method string, params, out any) error
	machine, session string
}

// NewTranscript reads session on machine through call.
func NewTranscript(call func(ctx context.Context, machine, method string, params, out any) error, machine, session string) Transcript {
	return Transcript{call: call, machine: machine, session: session}
}

// ItemsAfter is channel.ItemSource's.
func (t Transcript) ItemsAfter(ctx context.Context, after int) ([]proto.Item, bool, int, string, error) {
	var res struct {
		Items     []proto.Item `json:"items"`
		MoreAfter bool         `json:"more_after"`
		ToSeq     int          `json:"to_seq"`
		History   string       `json:"history"`
	}
	err := t.call(ctx, t.machine, assistantwire.DeviceSessionItems, map[string]any{"session_id": t.session, "after_seq": after, "lazy_images": true}, &res)
	return res.Items, res.MoreAfter, res.ToSeq, res.History, err
}

// Full is channel.ItemSource's.
func (t Transcript) Full(ctx context.Context, id string) (proto.Item, error) {
	var full proto.Item
	err := t.call(ctx, t.machine, "session.item", map[string]any{"session_id": t.session, "item_id": id}, &full)
	return full, err
}

// ReadTurn is what r's conversation answered after its base, and whether that was for r's destination alone.
func (t Transcript) ReadTurn(ctx context.Context, r *channel.Run) (channel.Reading, error) {
	rd, err := channel.ReadTurn(ctx, t, r)
	if err == nil && rd.Found {
		err = channel.OpenedElsewhere(ctx, t, r, &rd)
	}
	return rd, err
}

// MessageIn: snap's message is in its conversation now (false when that can't be read).
func (t Transcript) MessageIn(ctx context.Context, snap channel.Run) bool {
	items, _, toSeq, history, err := t.ItemsAfter(ctx, snap.Base)
	if err != nil {
		return false
	}
	if snap.Head || len(snap.MsgIDs) == 0 && snap.Probe == "" {
		return len(items) > 0 // a new conversation's first message: in once it has anything
	}
	if _, ok := snap.Find(items, nil); ok || snap.Base <= 0 || len(snap.MsgIDs) == 0 {
		return ok
	}
	historyChanged := snap.BaseHistory != "" && history != "" && history != snap.BaseHistory
	shrunk := toSeq > 0 && toSeq < snap.Base
	if !historyChanged && !shrunk {
		return false
	}
	return len(channel.LocateItemsByMsgID(ctx, t, snap.MsgIDs)) > 0
}

// EmptyAnswer tells a channel of a turn that ended without words, with why it stopped when the conversation says.
func EmptyAnswer(l i18n.Lang, stopped string) string {
	if stopped = strings.TrimSpace(stopped); stopped != "" {
		return i18n.T(l, "assistant-channels_runs.no_text_stopped", i18n.Args{"reason": stopped})
	}
	return i18n.T(l, "assistant-channels_runs.no_text")
}
