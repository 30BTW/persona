package memoryapp

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistant/todo/statestore"
	"github.com/nwverse/persona/server/internal/assistantwire"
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

// RecallTodoAllows checks server-side trusted validity conditions for a
// memory.recall item identified by its authenticated source extension and
// entry ID. Empty item IDs fail closed. Matching entries carrying a
// todo_closed condition pass only when todoState confirms TodoStateOpen;
// non-todo-bound entries are unaffected.
func RecallTodoAllows(entries []Entry, source string, itemID wire.MemoryRecallItemID, todoState func(string) int) bool {
	source = strings.TrimSpace(source)
	rawID := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(itemID)), ExtensionEntryIDPrefix))
	if rawID == "" {
		return false
	}
	for _, e := range entries {
		if source != "" && strings.TrimSpace(e.source) != source {
			continue
		}
		if e.ID() != rawID && e.record.ID != rawID {
			continue
		}
		if !todoWhenAllows(e.when, todoState) {
			return false
		}
	}
	return true
}

// RecallTodoGuard builds a per-item admission predicate for unified recall that
// loads server-side trusted entries lazily once per recall call and checks each
// item with RecallTodoAllows against live tri-state to-do state. Any context
// cancellation or failed trusted-entry load fails closed.
func RecallTodoGuard(
	loadEntries func(context.Context) ([]Entry, bool),
	todoState func(context.Context, string) int,
) func(context.Context, string, wire.MemoryRecallItemID) bool {
	var (
		loaded   bool
		entries  []Entry
		loadOK   bool
		todoSeen map[string]int
	)
	return func(ctx context.Context, source string, itemID wire.MemoryRecallItemID) bool {
		if ctx != nil && ctx.Err() != nil {
			return false
		}
		if !loaded {
			loaded = true
			if loadEntries != nil {
				entries, loadOK = loadEntries(ctx)
			}
		}
		if !loadOK {
			return false
		}
		var state func(string) int
		if todoState != nil {
			state = func(ref string) int {
				if ctx != nil && ctx.Err() != nil {
					return TodoStateUnknown
				}
				if todoSeen == nil {
					todoSeen = make(map[string]int)
				}
				if v, ok := todoSeen[ref]; ok {
					return v
				}
				v := todoState(ctx, ref)
				todoSeen[ref] = v
				return v
			}
		}
		return RecallTodoAllows(entries, source, itemID, state)
	}
}

// UnifiedRecall applies turn provenance, screens the outbound query, and runs
// memrecall.ExecuteUnifiedRecall with server-side to-do tri-state admission
// before rendering and accounting.
func UnifiedRecall(
	ctx context.Context,
	enabled bool,
	caller memrecall.RecallCaller,
	ledger *memrecall.TurnRecallLedger,
	dedup *memrecall.TurnDedup,
	scene Scene,
	session, query, space string,
	ownership memrecall.SpaceOwnership,
	queryAllowed func(query, space string) bool,
	loadEntries func(context.Context, Scene) ([]Entry, bool),
	todoState func(context.Context, string) int,
	isUnsupported func(error) bool,
	norm func(string) string,
) memrecall.UnifiedRecallOutcome {
	own, turnQuery := ApplyTurnProvenance(ownership, query)
	if queryAllowed != nil && !queryAllowed(turnQuery, space) {
		return memrecall.UnifiedRecallOutcome{}
	}
	turnScene := scene.WithQuery(turnQuery)
	in := memrecall.NewUnifiedRecallInput(enabled, wire.MemoryBriefSessionID(session), turnQuery, own).
		WithProjects(scene.Projects()).
		WithItemAllowed(RecallTodoGuard(func(rctx context.Context) ([]Entry, bool) {
			if loadEntries == nil {
				return nil, false
			}
			return loadEntries(rctx, turnScene)
		}, todoState))
	return memrecall.ExecuteUnifiedRecall(ctx, caller, ledger, dedup, in, isUnsupported, norm)
}

// ToolErrorRecall runs memrecall.ExecuteToolErrorRecall with server-side to-do
// tri-state admission before rendering or session deduplication accounting.
func ToolErrorRecall(
	ctx context.Context,
	caller memrecall.RecallCaller,
	ledger *memrecall.TurnRecallLedger,
	scene Scene,
	session, toolScope, errorSig string,
	ownership memrecall.SpaceOwnership,
	loadEntries func(context.Context, Scene) ([]Entry, bool),
	todoState func(context.Context, string) int,
) assistantwire.ToolErrorRecallReply {
	errScene := scene.WithQuery(strings.TrimSpace(toolScope + " " + errorSig))
	in := memrecall.NewToolErrorInput(true, wire.MemoryBriefSessionID(session), toolScope, errorSig, ownership).
		WithProjects(scene.Projects()).
		WithItemAllowed(RecallTodoGuard(func(rctx context.Context) ([]Entry, bool) {
			if loadEntries == nil {
				return nil, false
			}
			return loadEntries(rctx, errScene)
		}, todoState))
	return memrecall.ExecuteToolErrorRecall(ctx, caller, ledger, in)
}
