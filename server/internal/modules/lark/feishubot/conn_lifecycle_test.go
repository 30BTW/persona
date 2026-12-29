package feishubot

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"
)

func TestConnDataHandlesNilLogfAndCanceledContext(t *testing.T) {
	t.Run("nil logf does not panic on handler error, handler panic, or write error", func(t *testing.T) {
		frame := &Frame{
			Method:  frameData,
			Headers: []Header{{Key: "type", Value: "event"}, {Key: "message_id", Value: "m1"}},
			Payload: []byte(`{"header":{"event_id":"e1"}}`),
		}

		// Handler error + write error with nil logf.
		cErr := NewConn(nil, func(context.Context, []byte) (any, error) {
			return nil, errors.New("boom")
		}, nil)
		cErr.data(context.Background(), frame, func(*Frame) error {
			return errors.New("write failed")
		})

		// Handler panic with nil logf.
		cPanic := NewConn(nil, func(context.Context, []byte) (any, error) {
			panic("handler boom")
		}, nil)
		cPanic.data(context.Background(), frame, func(*Frame) error { return nil })
	})

	t.Run("canceled context skips single-part event handler and response write", func(t *testing.T) {
		var handled, written atomic.Bool
		c := NewConn(nil, func(context.Context, []byte) (any, error) {
			handled.Store(true)
			return map[string]any{"ok": true}, nil
		}, nil)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		for _, headers := range [][]Header{
			{{Key: "type", Value: "event"}, {Key: "message_id", Value: "m-single"}},
			{{Key: "type", Value: "event"}, {Key: "message_id", Value: "m-sum1"}, {Key: "sum", Value: "1"}, {Key: "seq", Value: "0"}},
			{{Key: "type", Value: "card"}, {Key: "message_id", Value: "m-card"}},
		} {
			c.data(ctx, &Frame{Method: frameData, Headers: headers, Payload: []byte(`{}`)}, func(*Frame) error {
				written.Store(true)
				return nil
			})
		}
		if handled.Load() || written.Load() {
			t.Fatalf("canceled conn.data still executed handler=%v write=%v", handled.Load(), written.Load())
		}
	})

	t.Run("nil now hook does not panic in combine or sweepParts", func(t *testing.T) {
		c := &Conn{parts: map[string]*partial{}}
		if got := c.combine(context.Background(), "m1", 2, 0, []byte("part0")); got != nil {
			t.Fatalf("unexpected complete payload %q", string(got))
		}
		c.sweepParts()
	})
}

func TestRapidConnDataCanceledContextNeverDispatches(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		typ := rapid.SampledFrom([]string{"event", "card"}).Draw(rt, "type")
		sum := rapid.SampledFrom([]string{"", "1", "2"}).Draw(rt, "sum")
		headers := []Header{{Key: "type", Value: typ}, {Key: "message_id", Value: "mid"}}
		if sum != "" {
			headers = append(headers, Header{Key: "sum", Value: sum}, Header{Key: "seq", Value: "0"})
		}
		var called atomic.Bool
		var logf func(string, ...any)
		if rapid.Bool().Draw(rt, "hasLogf") {
			logf = func(string, ...any) {}
		}
		c := NewConn(nil, func(context.Context, []byte) (any, error) {
			called.Store(true)
			return nil, nil
		}, logf)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		c.data(ctx, &Frame{Method: frameData, Headers: headers, Payload: []byte(`{}`)}, func(*Frame) error {
			called.Store(true)
			return nil
		})
		if called.Load() {
			rt.Fatalf("canceled ctx dispatched handler or write for type=%q sum=%q", typ, sum)
		}
	})
}
