package telemetry

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/nwverse/persona/server/internal/causaltrace"
)

// A request the manager answers for the hub is a server span in the trace the hub's call carried, named by the route
// that answered it; a list build's lookup, build and phases, and a database query and wait inside it, are its children
// with counts, closed sets and a table's name only (#38442).
func TestARelayedRequestAndTheWorkBehindIt(t *testing.T) {
	exp := traced(t, sdktrace.ParentBased(sdktrace.TraceIDRatioBased(0)))
	ctx, done := Relayed(context.Background(), "00-"+pageTrace+"-"+pageSpan+"-01")
	RelayedRoute(ctx, "GET /api/v1/todos")
	ListLookup(ctx, ListTodos)(LookupBuilt)
	bctx, built := ListPhase(ctx, ListTodos, PhaseBuild)
	cctx, collected := ListPhase(bctx, ListTodos, PhaseCollect)
	_, acquired := DBAcquire(cctx)
	acquired(false)
	_, ended := DBQuery(cctx)
	ended("select", "todos", 12, false)
	collected(12)
	built(-1)
	done(200)

	spans := map[string]tracetest.SpanStub{}
	for _, s := range exp.GetSpans() {
		spans[s.Name] = s
	}
	relayed, lookup, build, collect, query, acquire := spans["GET /api/v1/todos"], spans[spanListLookup], spans[PhaseBuild],
		spans[PhaseCollect], spans[spanDBQuery], spans[spanDBAcquire]
	if len(spans) != 6 || relayed.SpanContext.TraceID().String() != pageTrace || relayed.Parent.SpanID().String() != pageSpan ||
		relayed.SpanKind != trace.SpanKindServer || !hasAttr(relayed.Attributes, attribute.String(keyRoute.name, "/api/v1/todos")) ||
		!hasAttr(relayed.Attributes, attribute.Int(keyStatus.name, 200)) {
		t.Fatalf("spans %v; the relayed request's %+v", exp.GetSpans(), relayed)
	}
	if lookup.Parent.SpanID() != relayed.SpanContext.SpanID() || !hasAttr(lookup.Attributes, attribute.String(keyListCache.name, LookupBuilt)) ||
		!hasAttr(lookup.Attributes, attribute.String(keyList.name, ListTodos)) {
		t.Errorf("list.lookup: parent %v, attributes %v", lookup.Parent.SpanID(), lookup.Attributes)
	}
	if build.Parent.SpanID() != relayed.SpanContext.SpanID() || len(build.Attributes) != 1 {
		t.Errorf("list.build: parent %v, attributes %v (no rows said)", build.Parent.SpanID(), build.Attributes)
	}
	if collect.Parent.SpanID() != build.SpanContext.SpanID() || !hasAttr(collect.Attributes, attribute.Int(keyListRows.name, 12)) {
		t.Errorf("list.collect: parent %v, attributes %v", collect.Parent.SpanID(), collect.Attributes)
	}
	if query.Parent.SpanID() != collect.SpanContext.SpanID() || len(query.Attributes) != 3 ||
		!hasAttr(query.Attributes, attribute.String(keyDBOperation.name, "select")) ||
		!hasAttr(query.Attributes, attribute.String(keyDBTable.name, "todos")) ||
		!hasAttr(query.Attributes, attribute.Int64(keyDBRows.name, 12)) {
		t.Errorf("db.query: parent %v, attributes %v", query.Parent.SpanID(), query.Attributes)
	}
	if acquire.Parent.SpanID() != collect.SpanContext.SpanID() {
		t.Errorf("db.acquire: parent %v", acquire.Parent.SpanID())
	}
	for _, name := range []string{"GET /api/v1/todos", spanRelayedUnmatched, spanListLookup, PhaseBuild, PhaseSettings,
		PhaseCollect, PhaseProject, PhaseLock, spanDBQuery, spanDBAcquire} {
		if got := NewEgress().SpanName(name); got != name {
			t.Errorf("%s leaves as %s", name, got)
		}
	}
}

// Without a traced request there is no span: no trace carried, a pattern without a method, work outside a request.
// DBQuery's end is nil then, so the caller does not read its statement.
func TestNoSpanWithoutATracedRequest(t *testing.T) {
	if ctx, done := Relayed(context.Background(), "00-"+pageTrace+"-"+pageSpan+"-01"); trace.SpanFromContext(ctx).IsRecording() {
		t.Error("a span while traces are off")
	} else {
		done(200)
	}
	exp := traced(t, sdktrace.AlwaysSample())
	for _, carried := range []string{"", "00-" + pageTrace + "-" + pageSpan, "00-" + pageTrace + "-0000000000000000-01"} {
		ctx, done := Relayed(context.Background(), carried)
		if _, end := DBQuery(ctx); end != nil {
			t.Errorf("%q: a query span", carried)
		}
		ListLookup(ctx, ListInbox)(LookupHit)
		_, phase := ListPhase(ctx, ListInbox, PhaseCollect)
		phase(3)
		_, acquired := DBAcquire(ctx)
		acquired(true)
		done(200)
	}
	RelayedRoute(context.Background(), "GET /api/v1/inbox")
	if spans := exp.GetSpans(); len(spans) != 0 {
		t.Fatalf("spans %v", spans)
	}
	ctx, done := Relayed(context.Background(), "00-"+pageTrace+"-"+pageSpan+"-01")
	RelayedRoute(ctx, "/api/v1/inbox") // no method: not a route the span can be named by
	done(503)
	if spans := exp.GetSpans(); len(spans) != 1 || spans[0].Name != spanRelayedUnmatched || spans[0].Status.Code.String() != "Error" {
		t.Errorf("spans %v", spans)
	}
}

// The hub's span for a request it traces is what the request's causal slot hands on (hubhealth.TraceRequest: Request,
// then RequestSlot.Follow), so the manager's span for the request is that span's child. A request the hub does not
// trace hands on an unsampled trace, and the manager records nothing for it (#38442).
func TestTheManagersSpanIsTheHubRequestsChild(t *testing.T) {
	exp := traced(t, sdktrace.ParentBased(sdktrace.TraceIDRatioBased(0)))
	slotted := func(traceparent string) (*causaltrace.RequestSlot, context.Context) {
		ctx, slot := causaltrace.BeginRequest(context.Background())
		slot.AdoptTrusted(traceparent, "", sendRoute)
		return slot, ctx
	}
	slot, ctx := slotted("00-" + pageTrace + "-" + pageSpan + "-01")
	r, done := Request(pageRequest("00-"+pageTrace+"-"+pageSpan+"-01").WithContext(ctx), "device-1", sendRoute)
	slot.Follow(SampledSpanID(r.Context()))
	_, relayedDone := Relayed(context.Background(), causaltrace.TraceparentOf(r.Context()))
	relayedDone(200)
	done(200)
	spans := exp.GetSpans()
	if len(spans) != 2 || spans[0].Name != spanRelayedUnmatched || spans[1].Name != sendRoute ||
		spans[0].Parent.SpanID() != spans[1].SpanContext.SpanID() || spans[0].SpanContext.TraceID().String() != pageTrace {
		t.Fatalf("spans %v", spans)
	}

	// no own device (Request leaves it untraced), and a page that did not sample: nothing on either side
	for _, c := range []struct{ device, traceparent string }{{"", "00-" + pageTrace + "-" + pageSpan + "-01"},
		{"device-1", "00-" + pageTrace + "-" + pageSpan + "-00"}} {
		slot, ctx := slotted(c.traceparent)
		r, done := Request(pageRequest(c.traceparent).WithContext(ctx), c.device, sendRoute)
		slot.Follow(SampledSpanID(r.Context()))
		_, relayedDone := Relayed(context.Background(), causaltrace.TraceparentOf(r.Context()))
		relayedDone(200)
		done(200)
	}
	if spans := exp.GetSpans(); len(spans) != 2 {
		t.Errorf("an untraced request left spans: %v", spans)
	}
}

// RelayedRoute is first-writer-wins: invalid patterns do not lock out naming, the first valid inner route pattern
// wins, and outer wrappers calling RelayedRoute later cannot overwrite the span name or http.route.
func TestRelayedRouteFirstWriterWins(t *testing.T) {
	exp := traced(t, sdktrace.ParentBased(sdktrace.TraceIDRatioBased(0)))
	ctx, done := Relayed(context.Background(), "00-"+pageTrace+"-"+pageSpan+"-01")
	RelayedRoute(ctx, "")
	RelayedRoute(ctx, "/")
	RelayedRoute(ctx, "GET /api/v1/todos/{id}")
	RelayedRoute(ctx, "GET /api/v1/outer/{id}")
	done(200)

	spans := exp.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("got %d spans, want 1", len(spans))
	}
	if spans[0].Name != "GET /api/v1/todos/{id}" {
		t.Errorf("span name = %q, want GET /api/v1/todos/{id}", spans[0].Name)
	}
	if !hasAttr(spans[0].Attributes, attribute.String(keyRoute.name, "/api/v1/todos/{id}")) {
		t.Errorf("attributes = %v, want http.route=/api/v1/todos/{id}", spans[0].Attributes)
	}
}

// ListPhase, ListLookupCtx, and ListLock emit CausalTrace child spans under an active manager bus/http.request
// span even when OTel tracing is disabled or unsampled, and emit both OTel and CausalTrace spans when both are on.
func TestListPhasesBridgeToCausalTraceIndependentlyOfOTel(t *testing.T) {
	// 1. OTel disabled, CausalTrace active: full phase tree lands in the local CausalTrace ring.
	ring := causaltrace.NewRing(32)
	reqCtx, endReq := causaltrace.StartSpan(context.Background(), ring, causaltrace.ProcessManager, "assistant", "bus", "http.request", "", "lin_board_1")
	reqTC, _ := causaltrace.FromContext(reqCtx)

	revCtx, endRev := ListPhase(reqCtx, ListBoard, PhaseRevision)
	ListLock(revCtx, "", "view_book")()
	endRev(-1)

	lookupCtx, endLookup := ListLookupCtx(reqCtx, ListBoard)
	ListLock(lookupCtx, "", "projection_cache")()
	endLookup(LookupBuilt)

	buildCtx, endBuild := ListPhase(reqCtx, ListBoard, PhaseBuild)
	_, endSettings := ListPhase(buildCtx, ListBoard, PhaseSettings)
	endSettings(-1)
	collectCtx, endCollect := ListPhase(buildCtx, ListBoard, PhaseCollect)
	ListLock(collectCtx, "", "todo_book")()
	endCollect(5)
	_, endProject := ListPhase(buildCtx, ListBoard, PhaseProject)
	endProject(5)
	endBuild(5)

	encCtx, endEncode := ListPhase(reqCtx, ListBoard, PhaseEncode)
	ListLock(encCtx, "", "board_cache")()
	endEncode(-1)
	endReq(nil, "")

	causalSpans, truncated := ring.Query(reqTC.TraceID(), 64)
	if truncated {
		t.Fatalf("unexpectedly truncated causal spans")
	}
	wantMethods := map[string]int{
		"http.request": 1,
		PhaseRevision:  1,
		spanListLookup: 1,
		PhaseBuild:     1,
		PhaseSettings:  1,
		PhaseCollect:   1,
		PhaseProject:   1,
		PhaseEncode:    1,
		PhaseLock:      4,
	}
	gotMethods := map[string]int{}
	bySpanID := map[string]causaltrace.Span{}
	for _, s := range causalSpans {
		gotMethods[s.Method()]++
		bySpanID[s.SpanID()] = s
	}
	for method, wantCount := range wantMethods {
		if gotMethods[method] != wantCount {
			t.Errorf("causal method %s count = %d, want %d", method, gotMethods[method], wantCount)
		}
	}
	// Verify parent-child hierarchy: every phase/lock child links back to bus/http.request and carries component=board.
	lockTargets := map[string]bool{}
	for _, s := range causalSpans {
		if s.Method() == "http.request" {
			continue
		}
		if s.Component() != ListBoard {
			t.Errorf("span %s component = %q, want %q", s.Method(), s.Component(), ListBoard)
		}
		if _, hasParent := bySpanID[s.ParentSpanID()]; !hasParent {
			t.Errorf("span %s has orphan parent %q", s.Method(), s.ParentSpanID())
		}
		if s.Method() == PhaseLock {
			for _, tag := range s.Tags() {
				if tag.Key() == "lock" {
					lockTargets[tag.Value()] = true
				}
			}
		}
	}
	for _, target := range []string{"view_book", "projection_cache", "todo_book", "board_cache"} {
		if !lockTargets[target] {
			t.Errorf("missing list.lock target %q in %v", target, lockTargets)
		}
	}

	// 2. Both OTel and CausalTrace active: both receive allowlisted spans.
	exp := traced(t, sdktrace.ParentBased(sdktrace.TraceIDRatioBased(0)))
	bothRing := causaltrace.NewRing(16)
	otelCtx, doneRelayed := Relayed(context.Background(), "00-"+pageTrace+"-"+pageSpan+"-01")
	RelayedRoute(otelCtx, "GET /api/v1/modules/task-workspace/board")
	bothCtx, endBoth := causaltrace.StartSpan(otelCtx, bothRing, causaltrace.ProcessManager, "assistant", "bus", "http.request", "", "lin_both")
	bothTC, _ := causaltrace.FromContext(bothCtx)

	rctx, endR := ListPhase(bothCtx, ListBoard, PhaseRevision)
	ListLock(rctx, ListBoard, "view_book")()
	endR(-1)
	_, endE := ListPhase(bothCtx, ListBoard, PhaseEncode)
	endE(3)
	endBoth(nil, "")
	doneRelayed(200)

	otelNames := map[string]bool{}
	for _, s := range exp.GetSpans() {
		otelNames[s.Name] = true
		if s.Name == PhaseRevision || s.Name == PhaseEncode || s.Name == PhaseLock {
			if !hasAttr(s.Attributes, attribute.String(keyList.name, ListBoard)) {
				t.Errorf("OTel span %s missing persona.list=board: %v", s.Name, s.Attributes)
			}
		}
	}
	for _, want := range []string{"GET /api/v1/modules/task-workspace/board", PhaseRevision, PhaseLock, PhaseEncode} {
		if !otelNames[want] {
			t.Errorf("missing OTel span %q in %v", want, otelNames)
		}
		if got := NewEgress().SpanName(want); got != want {
			t.Errorf("egress dropped allowlisted span %q -> %q", want, got)
		}
	}
	if !NewEgress().String(keyList.name, ListBoard) {
		t.Errorf("egress rejected persona.list=%s", ListBoard)
	}
	bothCausal, _ := bothRing.Query(bothTC.TraceID(), 16)
	if len(bothCausal) != 4 {
		t.Fatalf("bothRing spans = %d, want 4 (http.request + revision + lock + encode)", len(bothCausal))
	}
}
