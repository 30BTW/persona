package nodekit

import (
	"context"
	"encoding/json"
)

type visitorRuntimeKey struct{}

// WithVisitorRuntime notes that the hub sends ctx's start for runtime, which is to run it as a visitor's under the id the
// hub gives.
func WithVisitorRuntime(ctx context.Context, runtime string) context.Context {
	return context.WithValue(ctx, visitorRuntimeKey{}, runtime)
}

// VisitorRuntime is the runtime WithVisitorRuntime noted ("" none).
func VisitorRuntime(ctx context.Context) string {
	runtime, _ := ctx.Value(visitorRuntimeKey{}).(string)
	return runtime
}

// VisitorRefused is why a runtime is not asked for ctx's start or message (visitor: it is a visitor's), nil when it is.
// isolated: the runtime isolates visitors; must: it runs them in no other way. A visitor's new start names the runtime it is
// for (WithVisitorRuntime, WithVisitorBinding). One that does not is for a program of the computer's own, and no runtime runs
// it. unnamed: it need not, as a session that is there, or Pi's companion, which is asked by its launcher's name and has
// checks of its own.
func VisitorRefused(ctx context.Context, visitor, isolated, must, unnamed bool) error {
	switch {
	case !isolated && (VisitorBinding(ctx) != "" || visitor && must):
		return ErrVisitorMismatch
	case visitor && !unnamed && VisitorRuntime(ctx) == "" && VisitorBinding(ctx) == "":
		return ErrVisitorUnnamed
	}
	return nil
}

// OwnersOnly is why a runtime that has no way of its own to run a guest's or a visitor's conversation (Cursor) is not asked
// for one, nil for the owner's. A visitor's start that names no runtime is refused as VisitorRefused does.
func OwnersOnly(ctx context.Context, guest, visitor bool, guests error) error {
	switch {
	case guest || VisitorBinding(ctx) != "":
		return guests
	case visitor && VisitorRuntime(ctx) != "":
		return ErrVisitorMismatch
	case visitor:
		return ErrVisitorUnnamed
	}
	return nil
}

// VisitorElsewhere says whether a visitor's start sent for one runtime would go to runtime, which is another ("" none).
func VisitorElsewhere(ctx context.Context, runtime string) bool {
	want := VisitorRuntime(ctx)
	return want != "" && want != runtime
}

// OwnerSendOnly is why a session.send does not go into a session whose host takes every message as its owner's
// (botmux), nil when it may: one the hub marks a visitor's goes only into a session that is the visitor's, and none
// goes into a guest's conversation or a meeting room's this way (guests and rooms are what refuses them).
func OwnerSendOnly(params json.RawMessage, visitorSession, guest, room bool, guests, rooms error) error {
	var from struct {
		Visitor bool `json:"visitor"`
	}
	if err := json.Unmarshal(params, &from); err != nil {
		return err
	}
	switch {
	case from.Visitor && !visitorSession:
		return ErrVisitorMismatch
	case room:
		return rooms
	case guest:
		return guests
	}
	return nil
}
