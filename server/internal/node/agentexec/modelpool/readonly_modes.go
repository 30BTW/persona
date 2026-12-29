package modelpool

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// errReadonlyRestart is why a queued permission restart of a read-only dispatch is dropped, in the node's log.
var errReadonlyRestart = errors.New("the session was dispatched read-only; write access needs a continuation of its task with readonly: false")

// ModeChangeRefusal is why session id may not change to permission mode, or nil. It is asked before the model changes
// and before a stopped session keeps the pick, so a refused request changes nothing. A guest's own policy judges its modes.
// readonly asks about the session's own dispatch only: UpdateModes is what also looks at its parent and fork source.
func ModeChangeRefusal(ctx context.Context, p interface {
	Refuse(code, message string, data json.RawMessage) error
	RefuseI18n(ctx context.Context, code, key string, data json.RawMessage) error
}, id, mode string, guest bool, visitor, router, readonly func(id string) bool) error {
	switch {
	case mode == "":
		return nil
	case mode != proto.ModeDefault && visitor(id):
		return p.Refuse("visitor_session", "visitor sessions cannot escalate permission mode", nil)
	case mode != proto.ModeDefault && router(id):
		return p.Refuse(assistantwire.CodeRouterPermissionUnsupported, "router sessions cannot escalate permission mode", nil)
	case !guest && readonly(id):
		return ReadonlyModesRefused(ctx, p)
	}
	return nil
}

// ReadonlyModesRefused refuses a permission change of a session that was dispatched read-only, before anything changes.
// Its dispatch_readonly lets the hub word it in the reader's language, so no other refusal may carry it (#46122).
func ReadonlyModesRefused(ctx context.Context, p interface {
	RefuseI18n(ctx context.Context, code, key string, data json.RawMessage) error
}) error {
	return p.RefuseI18n(ctx, proto.CodeModesUnsupported, "rpc-errors.session_modes_readonly",
		rawJSON(refusalData{Delivered: "none", Reason: "session_modes_unavailable", DispatchReadonly: true}))
}

// RestartRefusal is why a queued permission restart must not run: guestErr for a guest conversation, otherwise the
// session's read-only dispatch.
func RestartRefusal(guest bool, guestErr error) error {
	if guest {
		return guestErr
	}
	return errReadonlyRestart
}
