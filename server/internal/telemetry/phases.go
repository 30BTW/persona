package telemetry

import (
	"context"
	"strconv"
	"sync/atomic"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/nwverse/persona/server/internal/causaltrace"
)

// The work behind a request, as child spans (#38442), so a slow answer says where its time went:
//
//   - Relayed: the manager's own span for a request it answers for the hub, the child of the hub's span for it (the
//     hub's causal trace hands that span on, causaltrace.RequestSlot.Follow). A request the hub left untraced (one
//     that is not from the user's own full device, over its budget, or its page did not sample) hands on an
//     unsampled trace, and the manager records none either.
//   - ListPhase and ListLookup: the main phases of building one of the large lists (todos, inbox, tasks, sessions).
//   - DBQuery and DBAcquire: each database query, and each wait for a pool connection.
//
// A phase is a span only inside a span being recorded, so work no request traced (a background loop) leaves none.
// Attributes are counts, closed sets and a table's name: never an id, a statement, a parameter or a value.

// The lists whose builds have phase spans (ListPhase), and the phases.
const (
	ListBoard    = "board"
	ListInbox    = "inbox"
	ListSessions = "sessions"
	ListTasks    = "tasks"
	ListTodos    = "todos"

	// PhaseBuild is building the list's answer, the phases below its parts.
	PhaseBuild = "list.build"
	// PhaseSettings is reading the settings a list is built with.
	PhaseSettings = "list.settings"
	// PhaseCollect is collecting the list's rows from memory and the store.
	PhaseCollect = "list.collect"
	// PhaseProject is projecting the rows into what the app is answered.
	PhaseProject = "list.project"
	// PhaseLock is waiting for the lock the list's state is read under.
	PhaseLock = "list.lock"
	// PhaseRevision is validating the lightweight revision before hydrating or building.
	PhaseRevision = "list.revision"
	// PhaseEncode is encoding the response or serving it from the encoding cache.
	PhaseEncode = "list.encode"

	// The ways a lookup of a list's answer ends (ListLookup): taken from the cache, built by this request, or the
	// request gone while it waited. A build another request had started is waited for first (single flight), so the
	// lookup span's length is that wait.
	LookupHit       = "hit"
	LookupBuilt     = "built"
	LookupCancelled = "cancelled"
)

var (
	spanRelayedUnmatched = listedSpan("relayed.unmatched")
	spanListLookup       = listedSpan("list.lookup")
	_                    = listedSpan(PhaseBuild)
	_                    = listedSpan(PhaseSettings)
	_                    = listedSpan(PhaseCollect)
	_                    = listedSpan(PhaseProject)
	_                    = listedSpan(PhaseLock)
	_                    = listedSpan(PhaseRevision)
	_                    = listedSpan(PhaseEncode)
	spanDBQuery          = listedSpan("db.query")
	spanDBAcquire        = listedSpan("db.acquire")

	keyList      = listed(key{name: "persona.list", kind: kindEnum, values: []string{ListBoard, ListInbox, ListSessions, ListTasks, ListTodos}})
	keyListRows  = listed(key{name: "persona.list.rows", kind: kindInt})
	keyListCache = listed(key{name: "persona.list.cache", kind: kindEnum, values: []string{LookupBuilt, LookupCancelled, LookupHit}})
	// a query's operation and its first table as the caller parsed them from the statement ("unknown" when it could
	// not), never the statement; the rows it returned or changed
	keyDBOperation = listed(key{name: "db.operation.name", kind: kindEnum, values: []string{"begin", "commit", "copy",
		"delete", "insert", "lock", "other", "pragma", "rollback", "savepoint", "select", "set", "truncate", "update", "with"}})
	keyDBTable = listed(key{name: "db.collection.name", kind: kindToken})
	keyDBRows  = listed(key{name: "db.response.returned_rows", kind: kindInt})
)

// SampledSpanID is the id of ctx's span when it is valid and sampled (the hub's span for a request it traces,
// Request), in hex; "" otherwise. The hub's causal trace hands it on (causaltrace.RequestSlot.Follow), so a manager's
// span for the request is that span's child.
func SampledSpanID(ctx context.Context) string {
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() && sc.IsSampled() {
		return sc.SpanID().String()
	}
	return ""
}

// relayedKey marks the context of a Relayed span, so RelayedRoute names that span and no other.
type relayedKey struct{}

// relayedSpan holds the Relayed span and whether an inner route already named it (first-writer-wins).
type relayedSpan struct {
	span  trace.Span
	named atomic.Bool
}

// Relayed starts the manager's span for a request it answers for the hub: a server span, the child of the span
// traceparent names (the hub's call's, rpc.CallerTrace), when traces are sent and it names a sampled one. It is
// relayed.unmatched until
// RelayedRoute names it "<METHOD> <route>". Otherwise ctx comes back as it was and done does nothing. done ends the
// span with the response's status.
func Relayed(ctx context.Context, traceparent string) (context.Context, func(status int)) {
	run := current.Load()
	if run == nil || run.tracer == nil {
		return ctx, untraced
	}
	parent, ok := remoteParent([]string{traceparent})
	if !ok || !parent.IsSampled() { // a request the hub left untraced: none here either
		return ctx, untraced
	}
	ctx, span := run.tracer.Start(trace.ContextWithRemoteSpanContext(ctx, parent), spanRelayedUnmatched,
		trace.WithSpanKind(trace.SpanKindServer))
	return context.WithValue(ctx, relayedKey{}, &relayedSpan{span: span}), func(status int) {
		span.SetAttributes(attribute.Int(keyStatus.name, status))
		if status >= 500 {
			span.SetStatus(codes.Error, "")
		}
		span.End()
	}
}

// RelayedRoute names ctx's Relayed span by the first valid route pattern that answered it ("GET /api/v1/todos", a
// ServeMux pattern with its method); a pattern without a method names none, and later outer calls do not overwrite
// an inner handler's route name.
func RelayedRoute(ctx context.Context, pattern string) {
	rs, ok := ctx.Value(relayedKey{}).(*relayedSpan)
	method, route, found := cutMethod(pattern)
	if !ok || !found || !rs.span.IsRecording() || rs.named.Swap(true) {
		return
	}
	rs.span.SetName(method + " " + route)
	rs.span.SetAttributes(attribute.String(keyRoute.name, route))
}

// cutMethod splits a ServeMux pattern into its method and its path ("GET", "/api/v1/todos").
func cutMethod(pattern string) (string, string, bool) {
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; {
		case c == ' ':
			return pattern[:i], pattern[i+1:], i > 0 && i+1 < len(pattern) && pattern[i+1] == '/'
		case c < 'A' || c > 'Z':
			return "", "", false
		}
	}
	return "", "", false
}

// child starts a span named name under ctx's span when that one is being recorded; nil when it is not.
func child(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	parent := trace.SpanFromContext(ctx)
	run := current.Load()
	if !parent.IsRecording() || run == nil || run.tracer == nil {
		return ctx, nil
	}
	return run.tracer.Start(ctx, name, trace.WithAttributes(attrs...))
}

// childList avoids allocating an attributes slice when OTel tracing is inactive.
func childList(ctx context.Context, name, list string) (context.Context, trace.Span) {
	parent := trace.SpanFromContext(ctx)
	run := current.Load()
	if !parent.IsRecording() || run == nil || run.tracer == nil {
		return ctx, nil
	}
	return run.tracer.Start(ctx, name, trace.WithAttributes(attribute.String(keyList.name, list)))
}

type listKey struct{}

var (
	noopPhase  = func(int) {}
	noopLookup = func(string) {}
	noopLock   = func() {}
)

// WithList binds the active list name (ListTodos, ListTasks, ListBoard, ...) onto ctx so
// shared helpers such as lock waits attribute their spans to the caller's list.
func WithList(ctx context.Context, list string) context.Context {
	if ctx == nil || list == "" {
		return ctx
	}
	if existing, ok := ctx.Value(listKey{}).(string); ok && existing == list {
		return ctx
	}
	return context.WithValue(ctx, listKey{}, list)
}

// ListFromContext returns the active list name from ctx, or fallback when none is set.
func ListFromContext(ctx context.Context, fallback string) string {
	if ctx != nil {
		if list, ok := ctx.Value(listKey{}).(string); ok && list != "" {
			return list
		}
	}
	return fallback
}

// ListPhase starts the span of one phase (PhaseBuild, PhaseSettings…) of building list (ListTodos…), under ctx's
// active OTel span and/or CausalTrace span. end ends it with the rows the phase saw; a negative count says none.
func ListPhase(ctx context.Context, list, phase string) (context.Context, func(rows int)) {
	ctx, span := childList(ctx, phase, list)
	ctx, endCausal := causaltrace.StartChildSpan(ctx, list, phase)
	if span == nil && endCausal == nil {
		return ctx, noopPhase
	}
	ctx = WithList(ctx, list)
	return ctx, func(rows int) {
		if span != nil {
			if rows >= 0 {
				span.SetAttributes(attribute.Int(keyListRows.name, rows))
			}
			span.End()
		}
		if endCausal != nil {
			if rows >= 0 {
				if tag, ok := causaltrace.NewTag("rows", strconv.Itoa(rows)); ok {
					endCausal(nil, "", tag)
					return
				}
			}
			endCausal(nil, "")
		}
	}
}

// ListLookupCtx starts the span of looking list's answer up and returns a child context so nested lock waits
// attach under list.lookup. end ends it with how it ended (LookupHit, LookupBuilt, LookupCancelled).
func ListLookupCtx(ctx context.Context, list string) (context.Context, func(how string)) {
	ctx, span := childList(ctx, spanListLookup, list)
	ctx, endCausal := causaltrace.StartChildSpan(ctx, list, spanListLookup)
	if span == nil && endCausal == nil {
		return ctx, noopLookup
	}
	ctx = WithList(ctx, list)
	var ended atomic.Bool
	return ctx, func(how string) {
		if !ended.CompareAndSwap(false, true) {
			return
		}
		if span != nil {
			span.SetAttributes(attribute.String(keyListCache.name, how))
			span.End()
		}
		if endCausal != nil {
			if tag, ok := causaltrace.NewTag("cache", how); ok {
				endCausal(nil, "", tag)
				return
			}
			endCausal(nil, "")
		}
	}
}

// ListLookup starts the span of looking list's answer up: a cache, after waiting for a build of it another request
// started. end ends it with how it ended (LookupHit, LookupBuilt, LookupCancelled).
func ListLookup(ctx context.Context, list string) func(how string) {
	_, span := childList(ctx, spanListLookup, list)
	endCausal := causaltrace.StartChildLeafSpan(ctx, list, spanListLookup)
	if span == nil && endCausal == nil {
		return noopLookup
	}
	var ended atomic.Bool
	return func(how string) {
		if !ended.CompareAndSwap(false, true) {
			return
		}
		if span != nil {
			span.SetAttributes(attribute.String(keyListCache.name, how))
			span.End()
		}
		if endCausal != nil {
			if tag, ok := causaltrace.NewTag("cache", how); ok {
				endCausal(nil, "", tag)
				return
			}
			endCausal(nil, "")
		}
	}
}

// ListLock starts a PhaseLock span measuring lock-acquisition wait time for list. Call the returned callback
// immediately after acquiring the lock. target is an optional low-cardinality lock label recorded on the
// CausalTrace span; an empty list inherits ListFromContext(ctx, ListTodos).
func ListLock(ctx context.Context, list, target string) func() {
	parent := trace.SpanFromContext(ctx)
	run := current.Load()
	otelOn := parent.IsRecording() && run != nil && run.tracer != nil
	causalOn := causaltrace.HasActiveSpan(ctx)
	if !otelOn && !causalOn {
		return noopLock
	}
	if list == "" {
		list = ListFromContext(ctx, ListTodos)
	}
	var span trace.Span
	if otelOn {
		_, span = run.tracer.Start(ctx, PhaseLock, trace.WithAttributes(attribute.String(keyList.name, list)))
	}
	var endCausal func(error, string, ...causaltrace.Tag)
	if causalOn {
		endCausal = causaltrace.StartChildLeafSpan(ctx, list, PhaseLock)
	}
	if span == nil && endCausal == nil {
		return noopLock
	}
	return func() {
		if span != nil {
			span.End()
		}
		if endCausal != nil {
			if target != "" {
				if tag, ok := causaltrace.NewTag("lock", target); ok {
					endCausal(nil, "", tag)
					return
				}
			}
			endCausal(nil, "")
		}
	}
}

// DBQuery starts the span of one database query under ctx's span when that one is being recorded; end is nil
// otherwise, so the caller need not read the statement at all. end ends the span with the query's operation and first
// table as the caller parsed them from its statement ("unknown" when it could not; the statement itself is never
// passed), the rows it returned or changed, and whether it failed.
func DBQuery(ctx context.Context) (context.Context, func(operation, table string, rows int64, failed bool)) {
	ctx, span := child(ctx, spanDBQuery)
	if span == nil {
		return ctx, nil
	}
	return ctx, func(operation, table string, rows int64, failed bool) {
		span.SetAttributes(attribute.String(keyDBOperation.name, operation), attribute.String(keyDBTable.name, table),
			attribute.Int64(keyDBRows.name, rows))
		if failed {
			span.SetStatus(codes.Error, "")
		}
		span.End()
	}
}

// DBAcquire starts the span of waiting for a database pool's connection under ctx's span when that one is being
// recorded; end ends it, failed when no connection came.
func DBAcquire(ctx context.Context) (context.Context, func(failed bool)) {
	ctx, span := child(ctx, spanDBAcquire)
	if span == nil {
		return ctx, func(bool) {}
	}
	return ctx, func(failed bool) {
		if failed {
			span.SetStatus(codes.Error, "")
		}
		span.End()
	}
}
