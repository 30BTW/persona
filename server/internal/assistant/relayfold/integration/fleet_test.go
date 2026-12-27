package integration_test

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// assistantDir is where the assistant's own conversations run on the node.
const assistantDir = "/home/drill/.persona/assistant"

// fleet is the node as the manager's own devices show it, which a card an Agent raises needs.
type fleet struct {
	*devices.Devices
	p *process
}

func (f *fleet) summary() devices.Summary {
	return devices.Summary{ID: "server", Name: "server", Home: "/home/drill", Online: true, Reachable: true}
}
func (f *fleet) Handler(next http.Handler) http.Handler { return next }
func (f *fleet) Has(id string) bool                     { return id == "server" }
func (f *fleet) Canonical(id string) string             { return id }
func (f *fleet) List() []devices.Summary                { return []devices.Summary{f.summary()} }
func (f *fleet) ConnectedNodeIDs() []string             { return []string{"server"} }
func (f *fleet) Summary(id string) (devices.Summary, bool) {
	return f.summary(), f.Has(id)
}
func (f *fleet) Shown(id string) (devices.Shown, bool) {
	return devices.Shown{Listed: f.Has(id)}, f.Has(id)
}
func (f *fleet) Sessions(id string) ([]proto.Session, bool) {
	if !f.Has(id) {
		return nil, false
	}
	return f.p.node.list(), true
}
func (f *fleet) AppendSessions(dst []proto.Session, id string) ([]proto.Session, bool) {
	list, ok := f.Sessions(id)
	return append(dst, list...), ok
}
func (f *fleet) SessionsWhere(id string, keep func(*proto.Session) bool) (out []proto.Session, ok bool) {
	list, ok := f.Sessions(id)
	for i := range list {
		if keep(&list[i]) {
			out = append(out, list[i])
		}
	}
	return out, ok
}
func (f *fleet) Session(id, session string) (proto.Session, bool) {
	list, _ := f.Sessions(id)
	for _, c := range list {
		if c.SessionID == session {
			return c, true
		}
	}
	return proto.Session{}, false
}

func (f *fleet) CallNode(_ context.Context, _, method string, params json.RawMessage) (json.RawMessage, error) {
	f.p.calls.Add(1)
	defer f.p.calls.Add(1)
	if f.p.dead.Load() {
		return nil, rpc.ErrClosed
	}
	out, err := f.p.node.call(method, params)
	if f.p.dead.Load() {
		return nil, rpc.ErrClosed
	}
	return out, err
}
