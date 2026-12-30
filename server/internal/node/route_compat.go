package node

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
)

// The legacy single-route form carries no epoch. Malformed leases are refused before dispatch.
func (n *Node) admitSession(ctx context.Context, id string, params json.RawMessage) (context.Context, error) {
	if n.logical != nil && !n.logical.Current() {
		return ctx, context.Canceled
	}
	var p struct {
		Route proto.SessionRouteRef   `json:"route"`
		Epoch proto.SessionRouteEpoch `json:"route_epoch"`
	}
	if bytes.Contains(params, []byte(`"route_epoch"`)) && json.Unmarshal(params, &p) != nil {
		return ctx, sessionexec.StaleRoute("", "", proto.SessionRouteRef{})
	}
	if p.Epoch == "" && n.logical == nil {
		return ctx, nil
	}
	a, err := n.execution().Routes().Admit(id, p.Route, p.Epoch)
	if err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, admissionKey{}, a.On(n.logical)), nil
}
