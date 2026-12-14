package imessage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/nwverse/persona/server/extensions/imessage/reader"
	"github.com/nwverse/persona/server/internal/imessagewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The node's side (docs/plans/plan-connectors.md "Third form: node as a local `connector`"): the hub asks, the node of
// this Mac reads its Messages, read-only. Only the hub asks — these are hub → node RPCs; the node socket of hooks and
// MCP does not route here — and nothing is logged: no number, no message. The node reaches ServeLocal through its port
// (internal/node/imessageport), which the node's composition root fills.

var messagesReader = sync.OnceValue(func() *reader.Reader {
	home, _ := os.UserHomeDir()
	exe, _ := os.Executable()
	// A resident node is started by launchd and has no ssh in its environment: Full Disk Access is then its own.
	via := "launchd"
	if os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_CLIENT") != "" {
		via = "ssh"
	}
	return reader.New(home, "", via, exe)
})

// ServeLocal answers the hub's connector.* RPCs on this computer (imessagewire.LocalConnector).
func ServeLocal(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if runtime.GOOS != "darwin" {
		return serveLocalConnector(ctx, nil, false, method, params)
	}
	return serveLocalConnector(ctx, messagesReader(), true, method, params)
}

func localReadScope(mac bool, method, id, keep string) error {
	switch method {
	case imessagewire.MethodChats, imessagewire.MethodOlder, imessagewire.MethodChanges, imessagewire.MethodSearch:
	default:
		return &rpc.Error{Message: "unknown method " + method}
	}
	if !mac || id != ID {
		return &rpc.Error{Message: "no connector " + id + " on this machine"}
	}
	if keep != "" && keep != KeepContacts && keep != KeepAll {
		return &rpc.Error{Message: "invalid parameters"}
	}
	return nil
}

// serveLocalConnector answers connector.list, .chats, .older, .changes and .search with r (mac: this is a Mac).
func serveLocalConnector(ctx context.Context, r *reader.Reader, mac bool, method string, params json.RawMessage) (any, error) {
	var p struct {
		ID     string `json:"id"`
		Chat   string `json:"chat"`
		Before string `json:"before"`
		Limit  int    `json:"limit"`
		Cursor string `json:"cursor"`
		Query  string `json:"query"`
		Days   int    `json:"days"` // connector.changes: where the first page starts; connector.search: how far back
		Keep   string `json:"keep"` // contacts (default) | all
	}
	if raw := bytes.TrimSpace(params); len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, &rpc.Error{Message: "invalid parameters"}
		}
	}
	if method == imessagewire.MethodList {
		list := []imessagewire.ReaderEntry{}
		if mac {
			st := r.Status(ctx)
			list = append(list, imessagewire.ReaderEntry{ID: ID, ReaderStatus: imessagewire.ReaderStatus{
				State: imessagewire.ReaderState(st.State), Error: imessagewire.ReaderError(st.Error), Guide: st.Guide, Via: st.Via,
			}})
		}
		return map[string]any{"connectors": list}, nil
	}
	if err := localReadScope(mac, method, p.ID, p.Keep); err != nil {
		return nil, err
	}
	if p.Days <= 0 {
		p.Days = 30 // the first page of changes: a month back
		if method == imessagewire.MethodSearch {
			p.Days = 365
		}
	} else if p.Days > 36500 {
		p.Days = 36500
	}
	since := time.Now().AddDate(0, 0, -p.Days)
	var res any
	var err error
	switch method {
	case imessagewire.MethodChats: // keep is empty for the app's own view: every conversation
		res, err = r.Chats(ctx, p.Limit, p.Before, p.Keep)
	case imessagewire.MethodOlder:
		res, err = r.Messages(ctx, p.Chat, p.Limit, p.Before, p.Keep)
	case imessagewire.MethodChanges:
		res, err = r.Changes(ctx, p.Cursor, p.Limit, since, p.Keep)
	case imessagewire.MethodSearch:
		var hits []reader.Hit
		hits, err = r.Search(ctx, p.Query, p.Limit, since, p.Keep)
		res = map[string]any{"hits": hits}
	}
	switch {
	case errors.Is(err, reader.ErrNoPermission):
		return nil, &rpc.Error{Code: proto.CodeNoPermission, Message: string(r.Status(ctx).Error)}
	case errors.Is(err, reader.ErrNoChat):
		return nil, &rpc.Error{Code: proto.CodeNoChat, Message: "no such conversation"}
	case err != nil:
		return nil, err
	}
	return res, nil
}
