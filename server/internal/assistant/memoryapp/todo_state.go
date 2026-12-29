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
	"github.com/nwverse/persona/server/internal/proto"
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

type recallEntryKey struct {
	source string
	id     string
}

// RecallTodoIndex indexes server-side to-do close conditions by authenticated
// source extension and entry ID without cross-source deduplication. Built once
// per trusted snapshot and safe for concurrent read-only lookups.
type RecallTodoIndex struct {
	bySourceID map[recallEntryKey][]*proto.AssistantEntryWhen
	byID       map[string][]*proto.AssistantEntryWhen
}

var emptyRecallTodoIndex = &RecallTodoIndex{}

func indexRecallTodoEntry(dst **RecallTodoIndex, e Entry) {
	if e.when == nil || e.when.End == nil || e.when.End.Event != "todo_closed" {
		return
	}
	idx := *dst
	if idx == nil {
		idx = &RecallTodoIndex{
			bySourceID: make(map[recallEntryKey][]*proto.AssistantEntryWhen),
			byID:       make(map[string][]*proto.AssistantEntryWhen),
		}
		*dst = idx
	}
	source := strings.TrimSpace(e.source)
	id := e.ID()
	if id != "" {
		k := recallEntryKey{source: source, id: id}
		idx.bySourceID[k] = append(idx.bySourceID[k], e.when)
		idx.byID[id] = append(idx.byID[id], e.when)
	}
	if raw := e.record.ID; raw != "" && raw != id {
		k := recallEntryKey{source: source, id: raw}
		idx.bySourceID[k] = append(idx.bySourceID[k], e.when)
		idx.byID[raw] = append(idx.byID[raw], e.when)
	}
}

// NewRecallTodoIndex constructs a read-only (source, entryID) to-do index from
// trusted entries without cross-source deduplication.
func NewRecallTodoIndex(entries []Entry) *RecallTodoIndex {
	var idx *RecallTodoIndex
	for _, e := range entries {
		indexRecallTodoEntry(&idx, e)
	}
	if idx == nil {
		return emptyRecallTodoIndex
	}
	return idx
}

// ResolveRecallTodoIndex returns indexed when already pre-built on a cached
// batch, falling back to indexing fallback entries when constructed directly.
func ResolveRecallTodoIndex(indexed *RecallTodoIndex, fallback []Entry) *RecallTodoIndex {
	if indexed != nil {
		return indexed
	}
	return NewRecallTodoIndex(fallback)
}

// Allows checks indexed server-side to-do close conditions for a memory.recall
// item identified by its authenticated source extension and entry ID. Empty
// item IDs fail closed. When source is empty, all sources matching rawID are
// checked fail-closed.
func (idx *RecallTodoIndex) Allows(source string, itemID wire.MemoryRecallItemID, todoState func(string) int) bool {
	rawID := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(itemID)), ExtensionEntryIDPrefix))
	if rawID == "" {
		return false
	}
	if idx == nil || len(idx.byID) == 0 {
		return true
	}
	source = strings.TrimSpace(source)
	var conds []*proto.AssistantEntryWhen
	if source != "" {
		conds = idx.bySourceID[recallEntryKey{source: source, id: rawID}]
	} else {
		conds = idx.byID[rawID]
	}
	for _, w := range conds {
		if !todoWhenAllows(w, todoState) {
			return false
		}
	}
	return true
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

// RecallTodoIndexGuard builds a per-item admission predicate for direct recall
// that loads a pre-indexed (source, entryID) to-do index lazily once per recall
// call and evaluates each item in O(1) against live tri-state to-do state. Any
// context cancellation or failed trusted-index load fails closed.
func RecallTodoIndexGuard(
	loadIndex func(context.Context) (*RecallTodoIndex, bool),
	todoState func(context.Context, string) int,
) func(context.Context, string, wire.MemoryRecallItemID) bool {
	var (
		loaded   bool
		idx      *RecallTodoIndex
		loadOK   bool
		todoSeen map[string]int
	)
	return func(ctx context.Context, source string, itemID wire.MemoryRecallItemID) bool {
		if ctx != nil && ctx.Err() != nil {
			return false
		}
		if !loaded {
			loaded = true
			if loadIndex != nil {
				idx, loadOK = loadIndex(ctx)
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
		return idx.Allows(source, itemID, state)
	}
}

// RecallTodoGuard builds a per-item admission predicate for unified recall that
// loads server-side trusted entries lazily once per recall call, indexes them
// by (source, entryID), and checks each item against live tri-state to-do
// state. Any context cancellation or failed trusted-entry load fails closed.
func RecallTodoGuard(
	loadEntries func(context.Context) ([]Entry, bool),
	todoState func(context.Context, string) int,
) func(context.Context, string, wire.MemoryRecallItemID) bool {
	var loadIndex func(context.Context) (*RecallTodoIndex, bool)
	if loadEntries != nil {
		loadIndex = func(ctx context.Context) (*RecallTodoIndex, bool) {
			entries, ok := loadEntries(ctx)
			if !ok {
				return nil, false
			}
			return NewRecallTodoIndex(entries), true
		}
	}
	return RecallTodoIndexGuard(loadIndex, todoState)
}

// UnifiedRecall applies turn provenance, screens the outbound query, and runs
// memrecall.ExecuteUnifiedRecall. When check is true (assistant.memory_applicability
// enabled), server-side to-do tri-state admission runs before rendering and
// accounting; when check is false, the one-step rollback contract skips extra
// trusted-read and to-do filtering.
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
	check bool,
	loadIndex func(context.Context, Scene) (*RecallTodoIndex, bool),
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
		WithProjects(scene.Projects())
	if check {
		in = in.WithItemAllowed(RecallTodoIndexGuard(func(rctx context.Context) (*RecallTodoIndex, bool) {
			if loadIndex == nil {
				return nil, false
			}
			return loadIndex(rctx, turnScene)
		}, todoState))
	}
	return memrecall.ExecuteUnifiedRecall(ctx, caller, ledger, dedup, in, isUnsupported, norm)
}

// ToolErrorRecall runs memrecall.ExecuteToolErrorRecall. When check is true
// (assistant.memory_applicability enabled), server-side to-do tri-state
// admission runs before rendering or session deduplication accounting.
func ToolErrorRecall(
	ctx context.Context,
	caller memrecall.RecallCaller,
	ledger *memrecall.TurnRecallLedger,
	scene Scene,
	session, toolScope, errorSig string,
	ownership memrecall.SpaceOwnership,
	check bool,
	loadIndex func(context.Context, Scene) (*RecallTodoIndex, bool),
	todoState func(context.Context, string) int,
) assistantwire.ToolErrorRecallReply {
	errScene := scene.WithQuery(strings.TrimSpace(toolScope + " " + errorSig))
	in := memrecall.NewToolErrorInput(true, wire.MemoryBriefSessionID(session), toolScope, errorSig, ownership).
		WithProjects(scene.Projects())
	if check {
		in = in.WithItemAllowed(RecallTodoIndexGuard(func(rctx context.Context) (*RecallTodoIndex, bool) {
			if loadIndex == nil {
				return nil, false
			}
			return loadIndex(rctx, errScene)
		}, todoState))
	}
	return memrecall.ExecuteToolErrorRecall(ctx, caller, ledger, in)
}
