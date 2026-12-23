package assembly

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/machinehandoff"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// MachineHandoffPorts are the fleet, feed and to-do-handoff questions the machine handoff asks of the root. The
// exported alias names an unexported constructor record, keeping the composition API explicit without adding an
// exported-field record to the domain ratchet.
type MachineHandoffPorts = machineHandoffPorts

type machineHandoffPorts struct {
	Store             func() platform.Store
	Logf              func(format string, args ...any)
	Device            func(ctx context.Context, id string) (assistantwire.Device, bool)
	DeviceList        func(ctx context.Context) []assistantwire.Device
	SameMachine       func(a, b string) bool
	Handle            func(pattern string, fn http.HandlerFunc)
	Wake              func() chan struct{}
	FeedItem          func(ctx context.Context, id string) (*assistantwire.FeedItem, error)
	DecoratedSession  func(machine, sid string) (proto.Session, bool)
	AppendFeedItem    func(ctx context.Context, id string, once bool, conversation, kind, ref string, body any, at time.Time) (assistantwire.FeedItem, bool, error)
	BroadcastFeedItem func(ctx context.Context, conversation string, item assistantwire.FeedItem)
	EnsureTodosLoaded func(ctx context.Context) error
	HandoffTodo       func(machine, session string) (id, title string, ok bool)
	HandoffByOp       func(ctx context.Context, todoID, operationID string) (*assistantwire.TodoContextHandoff, error)
	ExecuteHandoff    func(ctx context.Context, todoID, opID, target string, source assistantwire.SessionRef) (*assistantwire.TodoContextHandoff, string, error)
	Main              func(ctx context.Context) (string, error)
}

// NewMachineHandoff constructs the stateless machine handoff on the root's narrow ports.
func NewMachineHandoff(p MachineHandoffPorts) *machinehandoff.Component {
	return machinehandoff.New(machineHandoffHost{machineHandoffPorts: p})
}

type machineHandoffHost struct{ machineHandoffPorts }

var _ machinehandoff.Host = machineHandoffHost{}

func (h machineHandoffHost) Store() platform.Store { return h.machineHandoffPorts.Store() }

func (h machineHandoffHost) Logf(format string, args ...any) {
	h.machineHandoffPorts.Logf(format, args...)
}

func (h machineHandoffHost) Device(ctx context.Context, id string) (assistantwire.Device, bool) {
	return h.machineHandoffPorts.Device(ctx, id)
}

func (h machineHandoffHost) DeviceList(ctx context.Context) []assistantwire.Device {
	return h.machineHandoffPorts.DeviceList(ctx)
}

func (h machineHandoffHost) SameMachine(a, b string) bool {
	return h.machineHandoffPorts.SameMachine(a, b)
}

func (h machineHandoffHost) Handle(pattern string, fn http.HandlerFunc) {
	h.machineHandoffPorts.Handle(pattern, fn)
}

func (h machineHandoffHost) Wake() chan struct{} { return h.machineHandoffPorts.Wake() }

func (h machineHandoffHost) FeedItem(ctx context.Context, id string) (*assistantwire.FeedItem, error) {
	return h.machineHandoffPorts.FeedItem(ctx, id)
}

func (h machineHandoffHost) DecoratedSession(machine, sid string) (proto.Session, bool) {
	return h.machineHandoffPorts.DecoratedSession(machine, sid)
}

func (h machineHandoffHost) AppendFeedItem(ctx context.Context, id string, once bool, conversation, kind, ref string, body any, at time.Time) (assistantwire.FeedItem, bool, error) {
	return h.machineHandoffPorts.AppendFeedItem(ctx, id, once, conversation, kind, ref, body, at)
}

func (h machineHandoffHost) BroadcastFeedItem(ctx context.Context, conversation string, item assistantwire.FeedItem) {
	h.machineHandoffPorts.BroadcastFeedItem(ctx, conversation, item)
}

func (h machineHandoffHost) EnsureTodosLoaded(ctx context.Context) error {
	return h.machineHandoffPorts.EnsureTodosLoaded(ctx)
}

func (h machineHandoffHost) HandoffTodo(machine, session string) (id, title string, ok bool) {
	return h.machineHandoffPorts.HandoffTodo(machine, session)
}

func (h machineHandoffHost) HandoffByOp(ctx context.Context, todoID, operationID string) (*assistantwire.TodoContextHandoff, error) {
	return h.machineHandoffPorts.HandoffByOp(ctx, todoID, operationID)
}

func (h machineHandoffHost) ExecuteHandoff(ctx context.Context, todoID, opID, target string, source assistantwire.SessionRef) (*assistantwire.TodoContextHandoff, string, error) {
	return h.machineHandoffPorts.ExecuteHandoff(ctx, todoID, opID, target, source)
}

func (h machineHandoffHost) Main(ctx context.Context) (string, error) {
	return h.machineHandoffPorts.Main(ctx)
}
