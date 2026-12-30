package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	channelbook "github.com/nwverse/persona/server/internal/assistant/conversation/channels"
	"github.com/nwverse/persona/server/internal/assistant/convtags"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The channels (docs/extensions/channels.md): the ways of talking to Persona from a chat app — the Feishu bot (feishu*.go) and
// the bots plugins contribute (the channel extension point, channels_plugin.go). A message from a channel goes into the
// conversation the channel talks to, the turn is followed and its answer sent back the same way (channels_runs.go);
// what is asked in a conversation a channel drives goes there too. All of that is the assistant's. The hub keeps the
// transport — the open platform's long connection, pairing, the plugins' programs — hands the assistant what comes in
// (channels.receive, feishu.message, feishu.card_action) and posts what it is given (app.call feishu.*, channels.*).
// While the assistant is not connected the hub answers the owner's messages "the assistant can't be reached right now" itself.

// channels is what the channels are set to and wait for (conversation/channels), made on first use so a Service a test
// builds as a literal has it.
func (s *Service) channels() *channelbook.Book {
	if b := s.channelBook.Load(); b != nil {
		return b
	}
	s.channelBook.CompareAndSwap(nil, channelbook.New(channelHost{s}, time.Now))
	return s.channelBook.Load()
}

// channelHost is what the channels ask of the Service.
type channelHost struct{ s *Service }

func (h channelHost) ChannelStore() channelbook.Store {
	if st := h.s.store(); st != nil {
		return st
	}
	return nil
}
func (h channelHost) Logf(format string, args ...any)       { h.s.logf(format, args...) }
func (h channelHost) BotLang(ctx context.Context) i18n.Lang { return h.s.botLang(ctx) }
func (h channelHost) Canonical(machine string) string       { return h.s.canonical(machine) }
func (h channelHost) RunCtx() context.Context               { return h.s.runCtx() }
func (h channelHost) AdmittedChannel(ctx context.Context, id string) (channel.View, error) {
	if err := h.s.ensureSettingsReadable(ctx); err != nil {
		return channel.View{}, err
	}
	v, _, err := h.s.pluginChannelNow(ctx, id)
	return v, err
}
func (h channelHost) LegacyRuns(ctx context.Context) []*channel.Run {
	return h.s.larkModule().LegacyRuns(ctx)
}
func (h channelHost) Watch(t *channelbook.Turn) { h.s.watchChannelRun(t) }
func (h channelHost) Follow(t *channelbook.Turn, folded []channelbook.Folded) {
	h.s.followChannelRun(t, folded)
}
func (h channelHost) Execute(ctx context.Context, r channelpace.Binding, d *channelbook.Delivery) (*channel.Run, error) {
	return h.s.executeChannelAdmission(ctx, r, d)
}
func (h channelHost) SendNotice(ctx context.Context, id, ref, text, replyTo string) error {
	return h.s.channelSend(ctx, id, ref, text, channel.OutNote, replyTo)
}
func (h channelHost) DefaultTags() channelbook.Tags { return channelTags{h.s} }
func (h channelHost) Changed()                      { h.s.channelsChanged() }
func (h channelHost) RepliesChanged()               { h.s.mcpChanges.Notify() }
func (h channelHost) Tagged(ctx context.Context)    { h.s.publish(ctx) }

// channelTags writes a new conversation's default tags with its delivery, under the lock of the profile's changes.
type channelTags struct{ s *Service }

func (t channelTags) Lock()   { t.s.prefs.change.Lock() }
func (t channelTags) Unlock() { t.s.prefs.change.Unlock() }
func (t channelTags) CommitDefaults(ctx context.Context, st channelbook.AdmissionStore, run *channel.Run, tags []string,
	save func(map[string]int64, convtags.Records) (bool, error)) error {
	return t.s.stageConversationDefaultTagsLocked(ctx, st, run, tags, save)
}

// channelsChanged reports the snapshot again: the hub shows the channels' marks and turns from it.
func (s *Service) channelsChanged() { go s.publish(context.Background()) }

// channelLoop retries queue recovery and restores turns whose watcher was lost.
func (s *Service) channelLoop(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		s.channels().Recover(ctx)
		s.sweepChannelRuns()
		s.channels().SettleWork(ctx, channelPorts{s}, channelPorts{s}.channelsApp)
	}
}
