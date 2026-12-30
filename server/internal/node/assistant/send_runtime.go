package assistant

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/telemetry"
)

// Route is the way to a runtime as its connection has it now, and how long one message may take on it.
type Route struct {
	driver  agentexec.Sender
	timeout time.Duration
}

func NewRoute(driver agentexec.Sender, timeout time.Duration) Route {
	return Route{driver: driver, timeout: timeout}
}

func (r Route) send(ctx context.Context, b agentexec.Binding, req agentexec.SendRequest) (said agentexec.SendAnswer, err error) {
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	err = telemetry.NodeSendOf(ctx).Runtime(func() (map[string]float64, error) {
		var err error
		said, err = r.driver.Send(ctx, b, req)
		return said.Timing, err
	})
	return said, err
}

// RuntimeEffects is what the node changes before a message goes to a runtime another time. An error means it does not go.
type RuntimeEffects interface {
	// PutOpeningOff has the runtime go on with the opening it runs on, which was busy with it, and gives the message as it
	// goes in then.
	PutOpeningOff(ctx context.Context, req agentexec.SendRequest) (agentexec.SendRequest, Route, error)
	// DropAutoMode has the conversation ask for nothing, on a runtime that has no automatic mode. granted is false when
	// the runtime is not one it may do that on: nothing changed.
	DropAutoMode(ctx context.Context) (route Route, granted bool, err error)
}

// runtimeCarrier is a conversation an agent runtime runs.
type runtimeCarrier struct {
	effects  RuntimeEffects
	route    Route
	agy      bool
	launcher string
	opening  bool // the message brings a new opening, which may wait until the runtime is idle
	dropAuto bool // the conversation may go on without the automatic mode
}

// ThroughRuntime has the request's message go over route. opening: it brings a new opening, which may be put off;
// dropAuto: the conversation may do without the automatic mode.
func (t *Target) ThroughRuntime(effects RuntimeEffects, route Route, agy bool, launcher string, opening, dropAuto bool) {
	t.in.carrier = runtimeCarrier{effects: effects, route: route, agy: agy, launcher: launcher, opening: opening, dropAuto: dropAuto}
}

// send puts the message to the runtime, and again only where the runtime said that it did not take it: once without the
// new opening, when it was busy, and once without the automatic mode, when it has none. Each is allowed anew first.
func (c runtimeCarrier) send(ctx context.Context, t Target, r agentexec.SendRequest) (agentexec.SendAnswer, error) {
	b, effects := agentexec.SessionBinding(string(t.Binding().SessionID)), c.effects
	said, err := c.route.send(ctx, b, r)
	if err != nil && c.opening && runtimeextras.RPCCode(err) == assistantwire.CodeConversationBusy &&
		sessionexec.ConfirmedNotDelivered(runtimeextras.NormalizeAgyPreExecError(c.agy, err, cmp.Or(c.launcher, "agy"))) {
		var route Route
		if r, route, err = effects.PutOpeningOff(ctx, r); err != nil {
			return agentexec.SendAnswer{}, err
		}
		said, err = route.send(ctx, b, r)
	}
	if err != nil && c.dropAuto && r.Mode == "auto" && autoModeRefused(err) {
		route, granted, refused := effects.DropAutoMode(ctx)
		if refused != nil {
			return agentexec.SendAnswer{}, refused
		}
		if granted {
			r.Mode = proto.ModeBypass
			said, err = route.send(ctx, b, r)
		}
	}
	return said, err
}

// autoModeRefused: the runtime took nothing of the message because it has no automatic mode. Words alone do not say so
// when the error itself says that the message may have arrived.
func autoModeRefused(err error) bool {
	var coded *rpc.Error
	if errors.As(err, &coded) {
		if evidence := sessionexec.DeliveredOf(coded); evidence != "" && evidence != sessionexec.DeliveredNone {
			return false
		}
	}
	return runtimeextras.IsAgyAutoModeUnavailableErr(err)
}
