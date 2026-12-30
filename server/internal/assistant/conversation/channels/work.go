package channels

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

// WorkHost is what sending an answer of a conversation that still supervises work asks of the assistant.
type WorkHost interface {
	PluginView(ctx context.Context, id string) (channel.View, bool, error)
	// WorkPending reports whether the conversation still supervises open work.
	WorkPending(ctx context.Context, session string) bool
}

type workFlow struct {
	askSlots
	WorkHost
}

func (w workFlow) WorkBookLocked() *channelpace.WorkReceipts { return &w.b.st.WorkReceipts }

// SendPieces sends reply to channel id and keeps the receipt of a request whose work goes on (channelpace.SendPieces).
func (b *Book) SendPieces(ctx context.Context, h WorkHost, call channelroute.ChannelsCall, id string, reply channel.SendParams, session string, card proto.ToneCardRef,
	collect func(channel.View, string) (string, []channel.Blob, []channel.Blob), current func() bool, into func(map[string]any) bool) error {
	return channelpace.SendPieces(ctx, workFlow{askSlots{b: b}, h}, call, id, reply, session, card, collect, current, into)
}

// SettleWork tells the channels of the receipts kept whose conversation supervises nothing any more.
func (b *Book) SettleWork(ctx context.Context, h WorkHost, call channelroute.ChannelsCall) {
	channelpace.SettleWork(ctx, workFlow{askSlots{b: b}, h}, call)
}
