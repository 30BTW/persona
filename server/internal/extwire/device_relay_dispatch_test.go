package extwire

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

func TestDeviceRelayCallGateWithdrawsBeforeDispatch(t *testing.T) {
	var gate DeviceRelayCallGate
	var calls, cancels int
	if gate.Cancel(func() { cancels++ }) {
		t.Fatal("cancel before dispatch reported a queued cancel frame")
	}
	if got := gate.Dispatch(func() bool { calls++; return true }); got != DeviceRelayWithdrawn {
		t.Fatalf("dispatch result = %v, want withdrawn", got)
	}
	if calls != 0 || cancels != 0 {
		t.Fatalf("withdrawn call queued frames: calls=%d cancels=%d", calls, cancels)
	}
}

func TestDeviceRelayCallGateOrdersCancelAfterDispatch(t *testing.T) {
	var gate DeviceRelayCallGate
	var order []string
	if got := gate.Dispatch(func() bool { order = append(order, "call"); return true }); got != DeviceRelayDispatched {
		t.Fatalf("dispatch result = %v, want dispatched", got)
	}
	if !gate.Cancel(func() { order = append(order, "cancel") }) {
		t.Fatal("cancel after dispatch did not queue a cancel frame")
	}
	if gate.Cancel(func() { order = append(order, "duplicate") }) {
		t.Fatal("second cancel queued a duplicate frame")
	}
	if len(order) != 2 || order[0] != "call" || order[1] != "cancel" {
		t.Fatalf("frame order = %v, want [call cancel]", order)
	}
}

func TestDeviceRelayCallGateQueueFullSkipsCancel(t *testing.T) {
	var gate DeviceRelayCallGate
	if got := gate.Dispatch(func() bool { return false }); got != DeviceRelayQueueFull {
		t.Fatalf("dispatch result = %v, want queue full", got)
	}
	if gate.Cancel(func() { t.Fatal("cancel queued for an undispatched call") }) {
		t.Fatal("failed dispatch still reported a cancel frame")
	}
	gate.Close()
	if got := gate.Dispatch(func() bool { t.Fatal("dispatch ran after close"); return true }); got != DeviceRelayWithdrawn {
		t.Fatalf("dispatch after queue full and close = %v, want withdrawn", got)
	}
}

func TestDeviceRelayCallGateCloseBeforeDispatch(t *testing.T) {
	var gate DeviceRelayCallGate
	gate.Close()
	gate.Close()
	if got := gate.Dispatch(func() bool { t.Fatal("closed gate dispatched a call frame"); return true }); got != DeviceRelayWithdrawn {
		t.Fatalf("dispatch after close = %v, want withdrawn", got)
	}
	if gate.Cancel(func() { t.Fatal("closed gate queued a cancel frame") }) {
		t.Fatal("cancel after close reported a queued cancel frame")
	}
}

func TestDeviceRelayCallGateCloseAfterDispatch(t *testing.T) {
	var gate DeviceRelayCallGate
	var calls int
	if got := gate.Dispatch(func() bool { calls++; return true }); got != DeviceRelayDispatched {
		t.Fatalf("dispatch result = %v, want dispatched", got)
	}
	gate.Close()
	gate.Close()
	if gate.Cancel(func() { t.Fatal("cancel after close queued a cancel frame") }) {
		t.Fatal("cancel after close reported a queued cancel frame")
	}
	if got := gate.Dispatch(func() bool { calls++; return true }); got != DeviceRelayWithdrawn {
		t.Fatalf("dispatch after close = %v, want withdrawn", got)
	}
	if calls != 1 {
		t.Fatalf("queued call count = %d, want 1", calls)
	}
}

func TestDeviceRelayCallGateHoldsCloseDuringDispatch(t *testing.T) {
	var gate DeviceRelayCallGate
	started, release := make(chan struct{}), make(chan struct{})
	dispatched, closedDone := make(chan DeviceRelayDispatchResult, 1), make(chan struct{}, 1)
	go func() {
		dispatched <- gate.Dispatch(func() bool {
			close(started)
			select {
			case <-release:
				return true
			case <-time.After(3 * time.Second):
				return false
			}
		})
	}()
	receiveGateResult(t, started)
	closeStarted := make(chan struct{})
	go func() { close(closeStarted); gate.Close(); closedDone <- struct{}{} }()
	receiveGateResult(t, closeStarted)
	select {
	case result := <-dispatched:
		t.Fatalf("dispatch completed before release: %v", result)
	case <-closedDone:
		t.Fatal("close completed during dispatch")
	default:
	}
	close(release)
	if got := receiveGateResult(t, dispatched); got != DeviceRelayDispatched {
		t.Fatalf("dispatch result = %v, want dispatched", got)
	}
	receiveGateResult(t, closedDone)
	if gate.Cancel(func() { t.Fatal("cancel after close queued a frame") }) {
		t.Fatal("cancel after close reported a queued cancel frame")
	}
}

func TestDeviceRelayCallGateHoldsCancelDuringDispatch(t *testing.T) {
	var gate DeviceRelayCallGate
	started, release := make(chan struct{}), make(chan struct{})
	dispatched, cancelled := make(chan DeviceRelayDispatchResult, 1), make(chan bool, 1)
	var mu sync.Mutex
	var order []string
	record := func(name string) { mu.Lock(); order = append(order, name); mu.Unlock() }
	go func() {
		dispatched <- gate.Dispatch(func() bool {
			record("call")
			close(started)
			select {
			case <-release:
				return true
			case <-time.After(3 * time.Second):
				return false
			}
		})
	}()
	receiveGateResult(t, started)
	cancelStarted := make(chan struct{})
	go func() { close(cancelStarted); cancelled <- gate.Cancel(func() { record("cancel") }) }()
	receiveGateResult(t, cancelStarted)
	select {
	case result := <-dispatched:
		t.Fatalf("dispatch completed before release: %v", result)
	case got := <-cancelled:
		t.Fatalf("cancel completed during dispatch: %v", got)
	default:
	}
	close(release)
	if got := receiveGateResult(t, dispatched); got != DeviceRelayDispatched {
		t.Fatalf("dispatch result = %v, want dispatched", got)
	}
	if !receiveGateResult(t, cancelled) {
		t.Fatal("cancel after dispatch did not queue")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(order) != 2 || order[0] != "call" || order[1] != "cancel" {
		t.Fatalf("frame order = %v, want [call cancel]", order)
	}
}

func receiveGateResult[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for relay gate")
		var zero T
		return zero
	}
}

func TestDeviceRelayCallGateProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var gate DeviceRelayCallGate
		var queuedCalls, queuedCancels int
		enqueued, closed := false, false
		for step := range rapid.IntRange(1, 20).Draw(rt, "steps") {
			switch rapid.IntRange(0, 5).Draw(rt, "operation") {
			case 0, 1:
				fail := rapid.Bool().Draw(rt, "queue full")
				sendCalled := false
				got := gate.Dispatch(func() bool {
					sendCalled = true
					if fail {
						return false
					}
					queuedCalls++
					return true
				})
				if closed {
					if got != DeviceRelayWithdrawn || sendCalled {
						rt.Fatalf("step %d dispatch after close = %v (sendCalled=%v), want withdrawn without send", step, got, sendCalled)
					}
					continue
				}
				if enqueued {
					if got != DeviceRelayDispatched || sendCalled {
						rt.Fatalf("step %d repeated dispatch = %v (sendCalled=%v), want dispatched without resend", step, got, sendCalled)
					}
					continue
				}
				if fail {
					if got != DeviceRelayQueueFull || !sendCalled {
						rt.Fatalf("step %d full queue dispatch = %v (sendCalled=%v), want queue full", step, got, sendCalled)
					}
					closed = true
					continue
				}
				if got != DeviceRelayDispatched || !sendCalled {
					rt.Fatalf("step %d dispatch = %v (sendCalled=%v), want dispatched", step, got, sendCalled)
				}
				enqueued = true
			case 2, 3:
				sendCalled := false
				got := gate.Cancel(func() { sendCalled = true; queuedCancels++ })
				want := enqueued && !closed
				if got != want || sendCalled != want {
					rt.Fatalf("step %d cancel = %v (sendCalled=%v), want %v (enqueued=%v closed=%v)", step, got, sendCalled, want, enqueued, closed)
				}
				closed = true
			case 4, 5:
				beforeCalls, beforeCancels := queuedCalls, queuedCancels
				gate.Close()
				if queuedCalls != beforeCalls || queuedCancels != beforeCancels {
					rt.Fatalf("step %d close emitted frames: calls %d->%d cancels %d->%d", step, beforeCalls, queuedCalls, beforeCancels, queuedCancels)
				}
				closed = true
			}
		}
		gate.Close()
		if got := gate.Dispatch(func() bool { rt.Fatal("dispatch ran after final close"); return true }); got != DeviceRelayWithdrawn {
			rt.Fatalf("dispatch after final close = %v, want withdrawn", got)
		}
		if gate.Cancel(func() { rt.Fatal("cancel ran after final close") }) {
			rt.Fatal("cancel after final close reported a queued frame")
		}
		if queuedCalls > 1 || queuedCancels > 1 {
			rt.Fatalf("gate queued too many frames: calls=%d cancels=%d", queuedCalls, queuedCancels)
		}
		if queuedCancels > 0 && queuedCalls != 1 {
			rt.Fatalf("cancel queued without a call frame: calls=%d cancels=%d", queuedCalls, queuedCancels)
		}
	})
}

func TestDeviceRelayCancelOutcome(t *testing.T) {
	reason, code, msg := DeviceRelayCancelOutcome(nil, context.DeadlineExceeded)
	if reason != "timeout" || code != "timeout" || msg == "" {
		t.Fatalf("timeout outcome = (%q, %q, %q), want timeout", reason, code, msg)
	}
	for _, tc := range []struct{ parent, call error }{
		{context.Canceled, context.Canceled},
		{context.DeadlineExceeded, context.DeadlineExceeded},
		{nil, context.Canceled},
	} {
		reason, code, msg = DeviceRelayCancelOutcome(tc.parent, tc.call)
		if reason != "caller_cancelled" || code != "cancelled" || msg == "" {
			t.Fatalf("caller cancel (%v, %v) = (%q, %q, %q), want caller_cancelled/cancelled", tc.parent, tc.call, reason, code, msg)
		}
	}
}

func TestParseDeviceRelayParamsAndDeviceLess(t *testing.T) {
	call, err := ParseDeviceRelayCallParams([]byte(`{"device_id":"dev_a","channel":"alpha","timeout_ms":10000,"payload":{"x":1}}`), nil, 128, 15000, 1000, 60000, 512<<10)
	if err != nil || call.DeviceID != "dev_a" || call.TimeoutMs != 10000 || call.DeadlineMs != 8000 || string(call.Payload) != `{"x":1}` {
		t.Fatalf("parse call = %+v, err=%v", call, err)
	}
	if _, err := ParseDeviceRelayCallParams([]byte(`{"device_id":"dev_a","channel":"alpha","timeout_ms":999}`), nil, 128, 15000, 1000, 60000, 512<<10); err == nil {
		t.Fatal("expected invalid_params for timeout < min")
	}
	cancel, err := ParseDeviceRelayCancelParams([]byte(`{"device_id":"dev_a","channel":"alpha","call_id":"dr_1"}`), nil, 128)
	if err != nil || cancel.DeviceID != "dev_a" || cancel.Reason != "caller_cancelled" {
		t.Fatalf("parse cancel = %+v, err=%v", cancel, err)
	}
	if _, err := ParseDeviceRelayCancelParams([]byte(`{"device_id":"dev_a","channel":"alpha"}`), nil, 128); err == nil {
		t.Fatal("expected invalid_params for missing call_id")
	}
	now := time.Now().UTC()
	if !DeviceRelayDeviceLess(false, true, wire.DeviceRelayDevice{DeviceID: "b"}, wire.DeviceRelayDevice{DeviceID: "a", Primary: true}) {
		t.Fatal("real device must sort before simulator")
	}
	if !DeviceRelayDeviceLess(false, false, wire.DeviceRelayDevice{DeviceID: "b", Primary: true}, wire.DeviceRelayDevice{DeviceID: "a", LastSeen: now.Add(time.Minute)}) {
		t.Fatal("primary device must sort before non-primary")
	}
	if !DeviceRelayDeviceLess(false, false, wire.DeviceRelayDevice{DeviceID: "b", LastSeen: now.Add(time.Second)}, wire.DeviceRelayDevice{DeviceID: "a", LastSeen: now}) {
		t.Fatal("newer last_seen must sort first")
	}
}

func TestParseDeviceRelayCallPayloadValidation(t *testing.T) {
	t.Run("normal object preserves typed payload and marshals in outbound frame", func(t *testing.T) {
		call, err := ParseDeviceRelayCallParams([]byte(`{"device_id":"dev_a","channel":"alpha","payload": {"op":"ping","nested":{"ok":true}} }`), nil, 128, 15000, 1000, 60000, 512<<10)
		if err != nil {
			t.Fatalf("parse valid object payload: %v", err)
		}
		var typed wire.DeviceRelayPayload = call.Payload
		if string(typed) != `{"op":"ping","nested":{"ok":true}}` {
			t.Fatalf("payload = %q, want compact trimmed object", string(typed))
		}
		encoded, err := json.Marshal(DeviceRelayCallFrame{
			Type:       DeviceRelayFrameCall,
			Channel:    call.Channel,
			CallID:     "dr_typed",
			DeadlineMs: call.DeadlineMs,
			Payload:    call.Payload,
		})
		if err != nil {
			t.Fatalf("marshal outbound frame: %v", err)
		}
		var decoded struct {
			Payload struct {
				Op     string `json:"op"`
				Nested struct {
					OK bool `json:"ok"`
				} `json:"nested"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(encoded, &decoded); err != nil {
			t.Fatalf("unmarshal outbound frame: %v", err)
		}
		if decoded.Payload.Op != "ping" || !decoded.Payload.Nested.OK {
			t.Fatalf("decoded frame payload = %+v, want op=ping nested.ok=true", decoded.Payload)
		}
	})

	for _, tc := range []struct {
		name string
		raw  string
	}{
		{name: "omitted payload defaults to empty object", raw: `{"device_id":"dev_a","channel":"alpha"}`},
		{name: "null payload defaults to empty object", raw: `{"device_id":"dev_a","channel":"alpha","payload":null}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			call, err := ParseDeviceRelayCallParams([]byte(tc.raw), nil, 128, 15000, 1000, 60000, 512<<10)
			if err != nil {
				t.Fatalf("parse empty payload: %v", err)
			}
			if string(call.Payload) != "{}" {
				t.Fatalf("payload = %q, want {}", string(call.Payload))
			}
		})
	}

	for _, tc := range []struct {
		name     string
		raw      string
		maxBytes int
	}{
		{name: "array payload rejected", raw: `{"device_id":"dev_a","channel":"alpha","payload":[1,2]}`, maxBytes: 512 << 10},
		{name: "string payload rejected", raw: `{"device_id":"dev_a","channel":"alpha","payload":"hello"}`, maxBytes: 512 << 10},
		{name: "number payload rejected", raw: `{"device_id":"dev_a","channel":"alpha","payload":42}`, maxBytes: 512 << 10},
		{name: "boolean payload rejected", raw: `{"device_id":"dev_a","channel":"alpha","payload":true}`, maxBytes: 512 << 10},
		{name: "malformed json payload rejected", raw: `{"device_id":"dev_a","channel":"alpha","payload":{"x":}}`, maxBytes: 512 << 10},
		{name: "oversized payload rejected", raw: `{"device_id":"dev_a","channel":"alpha","payload":{"k":"0123456789"}}`, maxBytes: 12},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseDeviceRelayCallParams([]byte(tc.raw), nil, 128, 15000, 1000, 60000, tc.maxBytes)
			if err == nil {
				t.Fatalf("expected invalid_params error for %s", tc.name)
			}
			var rpcErr *rpc.Error
			if !errors.As(err, &rpcErr) || rpcErr.Code != "invalid_params" {
				t.Fatalf("error = %v, want rpc invalid_params", err)
			}
		})
	}

	t.Run("normalize rejects invalid json object syntax", func(t *testing.T) {
		if _, err := NormalizeDeviceRelayObject(json.RawMessage(`{"broken":`), 1024, true); err == nil {
			t.Fatal("expected error for malformed JSON object")
		}
		got, err := NormalizeDeviceRelayObject(json.RawMessage("   "), 1024, true)
		if err != nil || string(got) != "{}" {
			t.Fatalf("blank payload with defaultEmpty = (%q, %v), want ({}, nil)", string(got), err)
		}
	})
}

func TestDeviceRelayAutoCancelOrigin(t *testing.T) {
	now := time.Now().UTC()
	origin := relayPolicyTestOrigin("mgr-a", "health", "dev_phone", HubDeviceRelayCall, 42, now)
	support := &wire.DeviceRelayOriginSupport{Version: 1, Required: true}
	before := time.Now().UTC()
	got := DeviceRelayAutoCancelOrigin(&origin, support, DeviceRelayCancelOriginTTL)
	after := time.Now().UTC()
	if got == nil {
		t.Fatal("protected bound call lost its cancel origin binding")
	}
	if got == &origin || origin.Operation != HubDeviceRelayCall {
		t.Fatalf("cancel origin mutated the call origin: got=%+v origin=%+v", got, origin)
	}
	if got.Operation != HubDeviceRelayCancel || got.Version != origin.Version || got.ManagerID != origin.ManagerID ||
		got.InstallationID != origin.InstallationID || got.InstallationGeneration != origin.InstallationGeneration ||
		got.Channel != origin.Channel || got.DeviceID != origin.DeviceID || got.Scope != origin.Scope {
		t.Fatalf("cancel origin identity = %+v, want cancel copy of %+v", got, origin)
	}
	if got.IssuedAt.Before(before) || got.IssuedAt.After(after) || got.ExpiresAt.Sub(got.IssuedAt) != DeviceRelayCancelOriginTTL {
		t.Fatalf("cancel origin window = %v..%v, want ttl %v", got.IssuedAt, got.ExpiresAt, DeviceRelayCancelOriginTTL)
	}
	if DeviceRelayAutoCancelOrigin(&origin, nil, DeviceRelayCancelOriginTTL) != nil {
		t.Fatal("legacy device without origin support received a cancel binding")
	}
	if DeviceRelayAutoCancelOrigin(nil, support, DeviceRelayCancelOriginTTL) != nil {
		t.Fatal("unbound call received a cancel binding")
	}
	if DeviceRelayAutoCancelOrigin(&origin, &wire.DeviceRelayOriginSupport{Version: 2}, DeviceRelayCancelOriginTTL) != nil {
		t.Fatal("unsupported origin version received a cancel binding")
	}
}

func TestDeviceRelayAutoCancelOriginProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		channel := rapid.SampledFrom([]string{"alpha", "health", "device-relay"}).Draw(rt, "channel")
		originPresent := rapid.Bool().Draw(rt, "origin present")
		var origin *wire.DeviceRelayOriginBinding
		if originPresent {
			value := relayPolicyTestOrigin("mgr-"+fmt.Sprint(rapid.IntRange(1, 9).Draw(rt, "manager")), channel, "dev_phone", HubDeviceRelayCall, int64(rapid.IntRange(1, 1000).Draw(rt, "generation")), time.Now().UTC())
			origin = &value
		}
		support := rapid.SampledFrom([]*wire.DeviceRelayOriginSupport{nil, {Version: 1}, {Version: 1, Required: true}, {Version: 2}}).Draw(rt, "support")
		ttl := time.Duration(rapid.IntRange(1, 60).Draw(rt, "ttl")) * time.Second
		before := time.Now().UTC()
		got := DeviceRelayAutoCancelOrigin(origin, support, ttl)
		after := time.Now().UTC()
		want := origin != nil && support != nil && support.Version == DeviceRelayOriginVersion
		if (got != nil) != want {
			rt.Fatalf("origin=%v support=%+v got=%+v, want bound=%v", origin, support, got, want)
		}
		if !want {
			return
		}
		if got.Operation != HubDeviceRelayCancel || got.ManagerID != origin.ManagerID || got.InstallationID != origin.InstallationID ||
			got.InstallationGeneration != origin.InstallationGeneration || got.Channel != origin.Channel || got.DeviceID != origin.DeviceID || got.Scope != origin.Scope {
			rt.Fatalf("cancel origin = %+v, want identity from %+v with cancel operation", got, origin)
		}
		if got.IssuedAt.Before(before) || got.IssuedAt.After(after) || got.ExpiresAt.Sub(got.IssuedAt) != ttl {
			rt.Fatalf("cancel origin window = %v..%v, want ttl %v", got.IssuedAt, got.ExpiresAt, ttl)
		}
	})
}
