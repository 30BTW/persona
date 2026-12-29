// Package sourceguard adapts the shared same-source guard to the manager.
//
//persona:layer library
package sourceguard

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extmgr/sourcechat"
	"github.com/nwverse/persona/server/internal/proto"
)

// PeerResolver maps a larkx direct-chat id to the peer user id.
type PeerResolver = sourcechat.PeerResolver

// Refusal runs the guard and returns the model-facing result when blocked.
func Refusal(ctx context.Context, store sourcechat.Store, peer PeerResolver, machine, session, name string, args json.RawMessage) (proto.ToolResult, bool, string, json.RawMessage) {
	if store == nil {
		return proto.ToolResult{}, false, name, args
	}
	if peer == nil {
		if database, ok := store.(*db.DB); ok {
			peer = database.LarkxPeerUserForChat
		}
	}
	decision := sourcechat.NewGuard(store, peer).Check(ctx, machine, session, name, args)
	if decision.Blocked() {
		return proto.TextResult(decision.Text(), true), true, decision.Name(), decision.Args()
	}
	return proto.ToolResult{}, false, decision.Name(), decision.Args()
}
