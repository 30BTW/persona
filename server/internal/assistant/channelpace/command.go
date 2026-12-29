package channelpace

import (
	"context"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
)

// CommandPort is what a plugin channel's commands need of the root besides botcard.CommandData. It reuses RoutePort for
// target resolution and adds the few state/hub effects /stop needs. Delivery-aware routing and checkpointing stay in
// ReceiveHooks because they name the frozen channelDelivery type.
type CommandPort interface {
	RoutePort
	// Runs are channel id's runs now (copies).
	Runs(id string) []channel.Run
	ThreadBindingCurrent(Binding) bool
	InterruptSession(ctx context.Context, machine, session string) error
	// StartRun has r, a run of the channel b is of, followed and answered; not once b is no longer current.
	StartRun(b Binding, r *channel.Run)
	StopMatchingRun(ctx context.Context, b Binding, id, session string) error
	ChannelsChanged()
	Typing(ctx context.Context, id string, on bool)
}

// pluginCommands are every switch of the shared commands: a plugin channel has them all, since only its owner's messages
// reach a command (Receive).
var pluginCommands = assistantwire.FeishuFeatures{Main: true, Agents: true}

// pluginMessage is a message of a plugin's channel as the shared commands see it (botcard.CommandHost): answers are text.
type pluginMessage struct {
	p       CommandPort
	binding Binding
	message channel.Message
	hooks   ReceiveHooks
	plugin  func() (channel.View, error)
}

func (m *pluginMessage) Target(ctx context.Context) (t assistantwire.ChatTarget, resolved assistantwire.ChatResolved, err error) {
	v, err := m.plugin()
	if err != nil {
		return t, resolved, fmt.Errorf("%w: %w", botcard.ErrCommandAborted, NewRetry(err))
	}
	rt, err := Route(ctx, m.p, m.binding, v, channel.Message{})
	if !m.p.ThreadBindingCurrent(m.binding) {
		return t, resolved, fmt.Errorf("%w: %w", botcard.ErrCommandAborted, ErrAdmissionChanged)
	}
	if err != nil {
		return t, resolved, err
	}
	resolved = assistantwire.ChatResolved{Machine: rt.Machine(), MachineName: rt.MachineName(), Session: rt.Session(), Label: rt.Label(), Main: rt.Main(), IsNew: rt.IsNew()}
	// A plugin channel keeps an agent as any other conversation: whose it is, the conversation says.
	t = assistantwire.ChatTarget{Kind: assistantwire.ChatPersona, MachineID: resolved.Machine, SessionID: resolved.Session.SessionID}
	switch {
	case rt.Main():
		t.Kind = assistantwire.ChatMain
	case !rt.IsNew() && !resolved.Session.Assistant:
		t.Kind = assistantwire.ChatAgent
	}
	return t, resolved, nil
}

func (m *pluginMessage) Route(ctx context.Context, t assistantwire.ChatTarget) error {
	to := botcard.ChannelTargetFromChat(t)
	if to.Kind == channel.TargetAgent {
		to.Kind = channel.TargetConversation
	}
	// The hook owns the root binding and may reset a thread generation. The refreshed value goes into this snapshot, so
	// the currency checks after the command see the identity the root has now.
	refreshed, err := m.hooks.applyRoute(to)
	if err != nil {
		if !m.hooks.inDelivery {
			m.Reply(ctx, i18n.T(m.p.BotLang(ctx), "http-status.unavailable"))
		}
		return err
	}
	m.binding = refreshed
	return nil
}

func (m *pluginMessage) Follow(_ context.Context, r *channel.Run) {
	v, _ := m.plugin() // read: Once came first
	id := m.binding.Channel()
	r.ID, r.Channel, r.ReplyTo, r.Ext = id+"_"+m.message.ID, id, m.message.ID, m.message.PluginRunExt(v)
	m.p.StartRun(m.binding, r)
}

func (m *pluginMessage) InThread() bool                            { return m.binding.IsThread() }
func (m *pluginMessage) Draw(context.Context, string, string) bool { return false }
func (m *pluginMessage) Reply(_ context.Context, text string)      { m.hooks.commandReply(text) }
func (m *pluginMessage) Waiting() channel.Waiting                  { return m.p.Waiting(m.binding.Channel()) }

func (m *pluginMessage) Once(context.Context) error {
	if _, err := m.plugin(); err != nil { // Follow needs to know what the channel is: the message waits for that
		return fmt.Errorf("%w: %w", botcard.ErrCommandAborted, NewRetry(err))
	}
	if m.hooks.commandCheckpoint == nil {
		return nil
	}
	return m.hooks.commandCheckpoint()
}

func (m *pluginMessage) TurnPending(machine, session string) bool {
	return session != "" && PendingTurn(m.p.Runs(m.binding.Channel()), machine, session)
}

func (m *pluginMessage) Stop(ctx context.Context, rt assistantwire.ChatResolved) (string, error) {
	id, session := m.binding.Channel(), rt.Session.SessionID
	err := m.p.InterruptSession(ctx, rt.Machine, session)
	_, message := StopNotice(m.p.BotLang(ctx), rt.Label, err)
	if err != nil {
		return message, err
	}
	if err := m.p.StopMatchingRun(ctx, m.binding, id, session); err != nil {
		return "", err
	}
	m.p.ChannelsChanged()
	m.p.Typing(ctx, id, false)
	return message, nil
}

var _ botcard.CommandHost = (*pluginMessage)(nil)
