package telemetry

import (
	"context"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// phaseInputWritten is the node's phase that ends its span of a send: the Agent has the message.
const phaseInputWritten = "input_written"

// NodeSendTiming is a send's phase timings on the node (assistantSend in internal/node/assistant.go), as the hub has
// its own in hub/hubttft: each phase is logged as a send_timing line, and while traces are sent and the hub's call
// carried its trace, it is also a phase of the node's span of the send (nodeSend). The same marks feed both: there is
// no second clock.
type NodeSendTiming struct {
	logf  func(string, ...any)
	id    string
	start time.Time
	span  *nodeSend
}

// BeginNodeSend starts the timing of a send now: id is the trace its lines carry (proto.SendTraceID of the client's
// message id), logf where they go, and parent the traceparent the hub's call carried (rpc.CallerTrace; "" for none).
func BeginNodeSend(logf func(string, ...any), id, parent string) NodeSendTiming {
	start := time.Now()
	return NodeSendTiming{logf: logf, id: id, start: start, span: startNodeSend(parent, start)}
}

// Mark notes that the send reached phase, ok or not, with the time since the node received it: in the log, and on the
// send's span.
func (t NodeSendTiming) Mark(phase string, ok bool) {
	elapsed := time.Since(t.start)
	t.logf("send_timing trace=%s phase=%s elapsed_ms=%d ok=%t", t.id, phase, elapsed.Milliseconds(), ok)
	t.span.phase(phase, elapsed, ok)
}

// Start is when the node received the send.
func (t NodeSendTiming) Start() time.Time { return t.start }

// End ends the send's span now if the Agent's input was never written: err is how the send ended, nil when it went
// through all the same (nothing to write, or the Agent had it another way).
func (t NodeSendTiming) End(err error) { t.span.end(time.Now(), err == nil) }

// nodeSend is the node's span of one send the hub handed it, message.node: from the node receiving it
// (assistant_received) to the Agent's input being written (input_written), under the hub's message.send, whose
// traceparent the hub's call carried. Each phase on the way (nodePhaseKeys) is an integer attribute, its milliseconds
// since the node received the send; a phase reached twice keeps the later. A nil *nodeSend records nothing.
type nodeSend struct {
	span  trace.Span
	start time.Time
	ended atomic.Bool
}

// startNodeSend starts the node's span of a send at start, under parent: the traceparent the hub's call carried. It is
// nil while traces are off, when parent is "" or not a traceparent (the node starts no trace of its own for a send),
// when the sampler does not record it (the hub's span was not sampled), and when the node has no Collector of its own
// and its manager is not asking for its spans (relay.go).
func startNodeSend(parent string, start time.Time) *nodeSend {
	r := current.Load()
	if r == nil || r.tracer == nil || parent == "" || r.relayOnly && !nodeRelay.armed() { // nowhere it would go
		return nil
	}
	ctx := propagation.TraceContext{}.Extract(context.Background(), propagation.MapCarrier{"traceparent": parent})
	if !trace.SpanContextFromContext(ctx).IsValid() {
		return nil
	}
	_, span := r.tracer.Start(ctx, spanNode, trace.WithTimestamp(start), trace.WithSpanKind(trace.SpanKindServer))
	if !span.IsRecording() {
		return nil
	}
	return &nodeSend{span: span, start: start}
}

// phase notes that the send reached phase, ok or not, elapsed after the node received it. An input_written that went
// through ends the span; a phase that is not one of the span's is left to the send_timing line.
func (s *nodeSend) phase(phase string, elapsed time.Duration, ok bool) {
	if s == nil || s.ended.Load() {
		return
	}
	name, listed := nodePhaseKeys[phase]
	if !listed {
		return
	}
	s.span.SetAttributes(attribute.Int64(name, elapsed.Milliseconds()))
	if phase == phaseInputWritten && ok {
		s.end(s.start.Add(elapsed), true)
	}
}

// end ends the span at at unless it ended already: ok when the send went through, failed otherwise.
func (s *nodeSend) end(at time.Time, ok bool) {
	if s == nil || s.ended.Swap(true) {
		return
	}
	outcome(s.span, ok)
	s.span.End(trace.WithTimestamp(at))
}

// traceparent is sc as a W3C traceparent, "" unless it is valid and sampled: a span under an unsampled one would not
// be sent either. No propagator is set for the process (nothing the server sends out carries a trace); this one only
// writes Persona's own RPC field.
func traceparent(sc trace.SpanContext) string {
	if !sc.IsValid() || !sc.IsSampled() {
		return ""
	}
	carrier := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(trace.ContextWithSpanContext(context.Background(), sc), carrier)
	return carrier.Get("traceparent")
}
