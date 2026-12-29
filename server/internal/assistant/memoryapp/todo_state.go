package memoryapp

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/statestore"
	"github.com/nwverse/persona/server/internal/db"
)

// TodoStateLookup returns a delivery-time to-do lookup that reads the store at
// the context and time of each send.
func TodoStateLookup(store any, loc func(context.Context) *time.Location) func(context.Context, string) int {
	return func(ctx context.Context, ref string) int {
		return TodoState(ctx, store, ref, time.Now().In(loc(ctx)))
	}
}

// TodoState maps a referenced to-do to the applicability tri-state using the
// same canonical restore and legacy recovery rules as the hub's to-do view.
// Missing rows, failed reads, failed restores and unrecognized states are
// unknown so callers fail closed.
func TodoState(ctx context.Context, store any, ref string, now time.Time) int {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return TodoStateUnknown
	}
	st, ok := store.(interface {
		ReadTodoState(context.Context, string) (db.TodoStateRow, error)
	})
	if !ok {
		return TodoStateUnknown
	}
	row, err := st.ReadTodoState(ctx, ref)
	if err != nil {
		return TodoStateUnknown
	}
	if row.State == (db.TodoStateRecord{}) && row.Legacy == (db.TodoStateLegacy{}) {
		return TodoStateUnknown
	}
	display, err := statestore.ReadDisplay(row, ref, now)
	if err != nil {
		return TodoStateUnknown
	}
	switch display.Lifecycle {
	case "open", "someday":
		return TodoStateOpen
	case "closed", "cancelled", "delivered":
		return TodoStateClosed
	default:
		return TodoStateUnknown
	}
}
