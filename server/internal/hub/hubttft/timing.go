package hubttft

import (
	"context"
	"log"
	"time"
)

// Timing is one send's phase timings from the hub's receipt on (the hub's send.go, clientops.go): each phase is
// logged as a send_timing line, which telemetry reads for the feedback and execution latencies. A nil Timing marks
// nothing.
type Timing struct {
	log   *log.Logger
	id    string
	start time.Time
}

// NewTiming starts the timing of a send at start: id is the trace its lines carry (proto.SendTraceID of the client's
// message id), log where they are written (nil: nowhere).
func NewTiming(log *log.Logger, id string, start time.Time) *Timing {
	return &Timing{log: log, id: id, start: start}
}

// Mark logs that the send reached phase, ok or not, with the milliseconds since its start.
func (t *Timing) Mark(phase string, ok bool) {
	if t != nil && t.log != nil {
		t.log.Printf("send_timing trace=%s phase=%s elapsed_ms=%d ok=%t", t.id, phase, time.Since(t.start).Milliseconds(), ok)
	}
}

// Start is when the send was received.
func (t *Timing) Start() time.Time { return t.start }

type timingKey struct{}

// WithTiming is ctx carrying the send's t, for the parts of the send that only get the context.
func WithTiming(ctx context.Context, t *Timing) context.Context {
	return context.WithValue(ctx, timingKey{}, t)
}

// TimingOf is the Timing ctx carries, nil without one.
func TimingOf(ctx context.Context) *Timing {
	t, _ := ctx.Value(timingKey{}).(*Timing)
	return t
}
