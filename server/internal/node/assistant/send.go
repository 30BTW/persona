package assistant

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec"
)

// carrier is what has the conversation a request sends to: how one message goes to it, and what became of that.
type carrier interface {
	send(ctx context.Context, t Target, req agentexec.SendRequest) (agentexec.SendAnswer, error)
}

var _ agentexec.Sender = Target{}

// errNoCarrier is a request that was never given what has its conversation.
var errNoCarrier = errors.New("the request has nothing to send through")

// Opened binds the request to conversation id, which a runtime opened for it.
func (t Target) Opened(id string) { t.bindTo(id, nil) }

// WentOnWith binds the request to p, which it started, took from the warm spares or found once it had the
// conversation's locks. nil: the process it had is gone, and it may start another.
func (t Target) WentOnWith(id string, p *Process) { t.bindTo(id, p) }

// superseded: another process has the conversation than the one the request goes on with. One that ended, or that went to
// the next connection, is still the request's: its own pipe says what becomes of the message.
func (t Target) superseded() bool {
	now := t.owner.Session(string(t.bound.binding.SessionID))
	return now != nil && now != t.bound.ref.p
}

// Send puts the request's message to the conversation it is bound to, through what the request was given for it. No
// message of the assistant's goes out any other way, and whether one goes out again is decided here too. An error's
// evidence of delivery is the carrier's own.
func (t Target) Send(ctx context.Context, _ agentexec.Binding, req agentexec.SendRequest) (agentexec.SendAnswer, error) {
	if t.in.carrier == nil {
		return agentexec.SendAnswer{}, errNoCarrier
	}
	if t.superseded() {
		return agentexec.SendAnswer{}, notSent(ctx)
	}
	return t.in.carrier.send(ctx, t, req)
}

// notSent refuses a message whose conversation another process has by now. Nothing of it went out.
func notSent(ctx context.Context) error {
	return Refusal("not_delivered", i18n.T(i18n.From(ctx), "node-assistant-start.not_delivered"), "")
}
