package telemetry

import (
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"testing"
	"time"

	coltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

// The hub's send gives its call to the node a traceparent (SendTrace) once it went ahead, and the node's span of the
// send starts under it: one trace, message.node a child of message.send, with the node's phases on the way as integer
// attributes, ended by input_written. One that ends before input_written leaves failed. No parent, a malformed one or
// an unsampled one starts nothing, and a nil nodeSend records nothing.
func TestNodeSendContinuesTheHubsSend(t *testing.T) {
	quietEnv(t)
	rc, url := newReceiver(t)
	r := Start("persona-node", "v1", map[string]string{envEndpoint: url, envSampler: "parentbased_always_on"}, nil, t.Logf)
	if r == nil {
		t.Fatal("did not start")
	}
	key := new(int)
	if got := SendTrace(key); got != "" {
		t.Errorf("a send not followed has trace %q", got)
	}
	SendPhase(key, SendOrigin{}, phaseReceived, 0, true)
	if got := SendTrace(key); got != "" {
		t.Errorf("a send that did not go ahead has trace %q", got)
	}
	SendPhase(key, SendOrigin{}, phaseDispatched, 5*time.Millisecond, true)
	parent := SendTrace(key)
	if !regexp.MustCompile(`^00-[0-9a-f]{32}-[0-9a-f]{16}-01$`).MatchString(parent) {
		t.Fatalf("SendTrace = %q, want a sampled traceparent", parent)
	}
	ms := time.Millisecond
	t0 := time.Now()
	delivered := startNodeSend(parent, t0)
	delivered.phase("assistant_received", 0, true) // the start, not an attribute
	delivered.phase("typing_locked", 3*ms, true)
	delivered.phase("start_attempt_failed", 4*ms, false)
	delivered.phase(phaseInputWritten, 6*ms, false) // a write that failed: the attempt goes on
	delivered.phase(phaseInputWritten, 9*ms, true)
	delivered.phase("process_ready", 12*ms, true) // after the end
	delivered.end(t0.Add(20*ms), false)           // ended already
	refused := startNodeSend(parent, t0)
	refused.phase("typing_locked", ms, true)
	refused.phase("start_failed", 2*ms, false) // not one of the span's phases
	refused.end(t0.Add(2*ms), false)
	for _, p := range []string{"", "00-" + parent[3:52] + "-00", "garbage", "00-" + parent[3:35] + "-0000000000000000-01"} {
		if s := startNodeSend(p, t0); s != nil {
			t.Errorf("startNodeSend(%q) started a span", p)
		}
	}
	var none *nodeSend
	none.phase(phaseInputWritten, ms, true)
	none.end(t0, true)
	SendPhase(key, SendOrigin{}, phaseDelivered, 30*ms, true)
	r.Stop()

	rc.mu.Lock()
	defer rc.mu.Unlock()
	spans := map[string][]*tracepb.Span{}
	for _, body := range rc.bodies["/v1/traces"] {
		var req coltrace.ExportTraceServiceRequest
		if err := proto.Unmarshal(body, &req); err != nil {
			t.Fatal(err)
		}
		for _, rs := range req.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				for _, s := range ss.Spans {
					spans[s.Name] = append(spans[s.Name], s)
				}
			}
		}
	}
	if len(spans[spanSend]) != 1 || len(spans[spanNode]) != 2 {
		t.Fatalf("%d message.send, %d message.node spans; want 1, 2", len(spans[spanSend]), len(spans[spanNode]))
	}
	send := spans[spanSend][0]
	if got := hex.EncodeToString(send.TraceId) + "-" + hex.EncodeToString(send.SpanId); got != parent[3:52] {
		t.Errorf("message.send is %s, the node was given %s", got, parent[3:52])
	}
	got := map[string]string{}
	for _, s := range spans[spanNode] {
		if string(s.TraceId) != string(send.TraceId) || string(s.ParentSpanId) != string(send.SpanId) {
			t.Errorf("message.node is not under message.send")
		}
		line := fmt.Sprintf("%d ms, status %v:", (s.EndTimeUnixNano-s.StartTimeUnixNano)/uint64(ms), s.Status.GetCode())
		for _, a := range s.Attributes {
			value := any(a.Value.GetIntValue())
			if v := a.Value.GetStringValue(); v != "" {
				value = v
			}
			line += fmt.Sprintf(" %s=%v", a.Key, value)
		}
		got[map[bool]string{true: "delivered", false: "refused"}[len(s.Attributes) > 2]] = line
	}
	want := map[string]string{
		"delivered": "9 ms, status STATUS_CODE_UNSET: persona.node.t.typing_locked=3 persona.node.t.start_attempt_failed=4 " +
			"persona.node.t.input_written=9 persona.send.outcome=ok",
		"refused": "2 ms, status STATUS_CODE_ERROR: persona.node.t.typing_locked=1 persona.send.outcome=failed",
	}
	for k := range want {
		if got[k] != want[k] {
			t.Errorf("%s: %s\nwant %s", k, got[k], want[k])
		}
	}
}

// A mark is the node's send_timing line as it was before the span: the send's trace id, the phase, the milliseconds
// since the node received it and ok. Without telemetry there is no span, and ending it does nothing.
func TestNodeSendTimingLogsTheSendTimingLine(t *testing.T) {
	quietEnv(t)
	var lines []string
	logf := func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	before := time.Now()
	timing := BeginNodeSend(logf, "a1b2c3d4e5f60718", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	if timing.Start().Before(before) || timing.Start().After(time.Now()) || timing.span != nil {
		t.Errorf("Start %v, span %v: want when Begin ran and no span with telemetry off", timing.Start(), timing.span)
	}
	timing.Mark("assistant_received", true)
	timing.Mark(phaseInputWritten, false)
	timing.End(errors.New("refused"))
	if len(lines) != 2 ||
		!regexp.MustCompile(`^send_timing trace=a1b2c3d4e5f60718 phase=assistant_received elapsed_ms=\d+ ok=true$`).MatchString(lines[0]) ||
		!regexp.MustCompile(`^send_timing trace=a1b2c3d4e5f60718 phase=input_written elapsed_ms=\d+ ok=false$`).MatchString(lines[1]) {
		t.Errorf("logged %q", lines)
	}
}
