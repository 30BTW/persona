package runtimeextras

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type agyMigrateCtxKey struct{}

type agyMigrateRequest struct {
	present  bool
	invalid  bool
	authMode string
}

// WithAgyMigrateAuthMode extracts an optional explicit native Antigravity sign-in migration target
// (`migrate_auth_mode`) from raw JSON-RPC params and stores it on ctx (#36259). Absent, null, or empty
// strings leave ctx unchanged; non-string or unknown values are marked invalid so downstream checks fail closed.
func WithAgyMigrateAuthMode(ctx context.Context, rawParams json.RawMessage) context.Context {
	if len(rawParams) == 0 || !bytes.Contains(rawParams, []byte(`"migrate_auth_mode"`)) {
		return ctx
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(rawParams, &fields) != nil {
		return ctx
	}
	raw, ok := fields["migrate_auth_mode"]
	if !ok {
		return ctx
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ctx
	}
	var s string
	if json.Unmarshal(trimmed, &s) != nil {
		return context.WithValue(ctx, agyMigrateCtxKey{}, agyMigrateRequest{present: true, invalid: true})
	}
	if strings.TrimSpace(s) == "" {
		return ctx
	}
	canonical, valid := panebind.ParseNativeAuthMode(s)
	if !valid {
		return context.WithValue(ctx, agyMigrateCtxKey{}, agyMigrateRequest{present: true, invalid: true})
	}
	return context.WithValue(ctx, agyMigrateCtxKey{}, agyMigrateRequest{present: true, authMode: canonical})
}

// HasAgyMigrateAuthMode reports whether ctx carries an explicit migrate_auth_mode request (valid or invalid).
func HasAgyMigrateAuthMode(ctx context.Context) bool {
	req, _ := ctx.Value(agyMigrateCtxKey{}).(agyMigrateRequest)
	return req.present
}

func agyMigrateBadRequest() error {
	return &rpc.Error{
		Code:    "bad_request",
		Message: "Invalid Antigravity native auth mode for sign-in migration",
		Data:    json.RawMessage(`{"delivered":"none","retryable":false}`),
	}
}

func agyMigrateMismatch() error {
	return &rpc.Error{
		Code:    proto.CodeAgyChannelMismatch,
		Message: "Native Antigravity sign-in migration only applies to native Antigravity conversations",
		Data:    json.RawMessage(`{"delivered":"none","retryable":false}`),
	}
}

// AgyNativeMigrateChannel is the channel of an Antigravity runtime send: ch, or, when ctx carries an explicit native
// sign-in migration, that one. Managed launchers, isolated profiles, non-Antigravity targets, and forbidden callers fail
// closed before anything reaches the companion (#36259).
func AgyNativeMigrateChannel(ctx context.Context, isAgy, forbidden bool, ch *panebind.ChannelSpec) (*panebind.ChannelSpec, error) {
	req, _ := ctx.Value(agyMigrateCtxKey{}).(agyMigrateRequest)
	if !req.present {
		return ch, nil
	}
	if req.invalid {
		return nil, agyMigrateBadRequest()
	}
	if !isAgy || forbidden || ch != nil {
		return nil, agyMigrateMismatch()
	}
	spec, ok := panebind.NewNativeMigrateChannelSpec(req.authMode)
	if !ok {
		return nil, agyMigrateBadRequest()
	}
	return spec, nil
}

// AgyAssistantChannel is AgyNativeMigrateChannel for an assistant conversation's turn (#36259). native: the turn leaves
// the account it was routed to, since omitting the channel keeps a warm worker on its previous one.
func AgyAssistantChannel(ctx context.Context, isAgy, startedNew, noOwnerData, launcherChanged bool, agyChannel *panebind.ChannelSpec) (ch *panebind.ChannelSpec, native bool, err error) {
	ch, err = AgyNativeMigrateChannel(ctx, isAgy, startedNew || noOwnerData, agyChannel)
	return ch, err == nil && ch == nil && isAgy && !startedNew && launcherChanged, err
}
