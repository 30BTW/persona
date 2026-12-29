package agentexec

import (
	"context"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhost"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Binding keeps subsequent operations on the adapter and route that own the session.
type Binding struct {
	SessionID wireids.SessionID
	Launcher  string
	Adapter   AdapterKey
	Route     proto.SessionRouteRef
}

// SessionBinding is the binding of a call that needs the session alone: the driver it is made on is the owner's already.
func SessionBinding(id string) Binding { return Binding{SessionID: wireids.SessionID(id)} }

// Delivery identifies one input across retries, including a start's first message.
type Delivery struct {
	ClientMsgID wireids.ClientMsgID
	Text        string
	Images      []proto.Image
}

type StartParams struct {
	SessionID wireids.SessionID
	Dir       string
	Execution proto.ExecutionSpec
	Initial   Delivery
}

type Starter interface {
	Start(context.Context, LaunchPlan, StartParams) (Binding, error)
}

type Sender interface {
	// Send puts one message to the session, once: it says how far the message got, not how the turn ended. The error is
	// the owner's or the connection's own, unchanged; after it the message may have arrived, unless the error says not.
	// An answer the request's Reading does not accept is an error too, beside what could be read of it.
	Send(context.Context, Binding, SendRequest) (SendAnswer, error)
}

// InterruptOutcome is how far an accepted interrupt got. The zero value is no outcome: the interrupt failed.
type InterruptOutcome uint8

const (
	// InterruptRequested: the owner took the request and says nothing about the turn.
	InterruptRequested InterruptOutcome = iota + 1
	// InterruptCancelling: the owner is ending the turn, which has not ended yet.
	InterruptCancelling
	// InterruptSettled: the turn has ended.
	InterruptSettled
	// InterruptNotRunning: no turn was running, so the owner did nothing.
	InterruptNotRunning
)

// InterruptRequest says who asked for an interrupt. The zero value is a program that gives no source or reason.
type InterruptRequest struct {
	// Interactive: a person asked, so the owner may answer before the turn ended.
	Interactive bool
	// Source and Reason name the initiator in the owner's logs. The caller has already cleaned them; they are passed on
	// as they are, and an empty one is not sent.
	Source, Reason string
}

type Interrupter interface {
	// Interrupt stops the session's current turn. The error is the owner's or the connection's own, unchanged.
	Interrupt(context.Context, Binding, InterruptRequest) (InterruptOutcome, error)
}

type Discoverer interface {
	Discover(context.Context) ([]proto.Session, error)
}

type HistoryReader interface {
	ReadHistory(context.Context, proto.ItemsWindowRequest) (proto.ItemsWindow, error)
}

type ModelCatalog interface {
	Models(context.Context, LaunchPlan) (proto.LauncherModels, error)
}

type UsageReader interface {
	ReadUsage(context.Context, proto.Launcher) ([]proto.UsageNodeAccount, error)
}

// ProfileDirSource answers the profile directory that owns a local terminal session's usage-limit
// quota. The source itself decides which reported agent names it accepts; the common quota flow
// only iterates sources and never branches on an agent name. known is false for agents and
// sessions the source does not own. The returned agent key and directory feed the opaque scope key.
type ProfileDirSource interface {
	ProfileDir(sessionID, agent string) (agentKey, dir string, known bool)
}

type HookInstaller interface {
	InstallHooks(context.Context, proto.Launcher) error
}

type Checkpointer interface {
	Checkpoint(context.Context, Binding) (sessionhost.Hosted, error)
}

type Restorer interface {
	Restore(context.Context, sessionhost.Hosted) (Binding, error)
}
