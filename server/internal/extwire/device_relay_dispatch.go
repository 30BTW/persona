package extwire

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	// DeviceRelayFrameCall is the wire frame type for dispatching a device relay call.
	DeviceRelayFrameCall = "device_relay_call"
	// DeviceRelayFrameCancel is the wire frame type for cancelling an in-flight device relay call.
	DeviceRelayFrameCancel = "device_relay_cancel"
)

// DeviceRelayRegisterMessage is the inbound device frame that registers a relay channel.
type DeviceRelayRegisterMessage struct {
	Channel         string                         `json:"channel"`
	ProtocolVersion int                            `json:"protocol_version"`
	DeviceID        wire.DeviceRelayDeviceID       `json:"device_id"`
	DeviceName      string                         `json:"device_name"`
	Platform        string                         `json:"platform"`
	AppVersion      string                         `json:"app_version"`
	Meta            wire.DeviceRelayMeta           `json:"meta"`
	OriginBinding   *wire.DeviceRelayOriginSupport `json:"origin_binding"`
}

// DeviceRelayUnregisterMessage is the inbound device frame that unregisters a relay channel.
type DeviceRelayUnregisterMessage struct {
	Channel string `json:"channel"`
}

// DeviceRelayResultMessage is the inbound device frame carrying a completed relay call result.
type DeviceRelayResultMessage struct {
	Channel string                 `json:"channel"`
	CallID  wire.DeviceRelayCallID `json:"call_id"`
	OK      bool                   `json:"ok"`
	Result  wire.DeviceRelayResult `json:"result"`
	Error   *wire.DeviceRelayError `json:"error"`
}

// DeviceRelayCallFrame is the outbound frame that dispatches one call to a device relay channel.
type DeviceRelayCallFrame struct {
	Type          string                         `json:"type"`
	Channel       string                         `json:"channel"`
	CallID        wire.DeviceRelayCallID         `json:"call_id"`
	DeadlineMs    int                            `json:"deadline_ms"`
	OriginBinding *wire.DeviceRelayOriginBinding `json:"origin_binding,omitempty"`
	Payload       wire.DeviceRelayPayload        `json:"payload"`
}

// DeviceRelayCancelFrame is the outbound frame that cancels one in-flight call on a device relay channel.
type DeviceRelayCancelFrame struct {
	Type          string                         `json:"type"`
	Channel       string                         `json:"channel"`
	CallID        wire.DeviceRelayCallID         `json:"call_id"`
	Reason        string                         `json:"reason"`
	OriginBinding *wire.DeviceRelayOriginBinding `json:"origin_binding,omitempty"`
}

// DeviceRelayCallGate serializes one relay call's dispatch and cancel frames so the device outbound queue
// never receives a cancel frame before its call frame. The zero value is ready to dispatch.
type DeviceRelayCallGate struct {
	mu       sync.Mutex
	enqueued bool
	closed   bool
}

// DeviceRelayDispatchResult is the outcome of dispatching a relay call frame.
type DeviceRelayDispatchResult uint8

const (
	// DeviceRelayDispatched means the call frame was queued.
	DeviceRelayDispatched DeviceRelayDispatchResult = iota
	// DeviceRelayWithdrawn means a cancel or close arrived before dispatch and neither frame should be queued.
	DeviceRelayWithdrawn
	// DeviceRelayQueueFull means the call frame could not be queued.
	DeviceRelayQueueFull
)

// Dispatch queues the call frame unless a cancel already withdrew it. The send callback runs under the gate
// so a cancel arriving during dispatch queues strictly after the call frame.
func (g *DeviceRelayCallGate) Dispatch(send func() bool) DeviceRelayDispatchResult {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return DeviceRelayWithdrawn
	}
	if g.enqueued {
		return DeviceRelayDispatched
	}
	if !send() {
		g.closed = true
		return DeviceRelayQueueFull
	}
	g.enqueued = true
	return DeviceRelayDispatched
}

// Cancel queues the cancel frame only after a dispatched call frame and at most once. Before dispatch it
// withdraws the call so neither frame is queued. It reports whether the cancel frame was queued.
func (g *DeviceRelayCallGate) Cancel(send func()) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.enqueued || g.closed {
		g.closed = true
		return false
	}
	g.closed = true
	send()
	return true
}

// Close marks the gate closed without queueing any frame. Before dispatch it withdraws the call so the
// call frame is never queued; after dispatch it prevents any later cancel frame from being queued.
func (g *DeviceRelayCallGate) Close() {
	g.mu.Lock()
	g.closed = true
	g.mu.Unlock()
}

// DeviceRelayAutoCancelOrigin returns the origin binding for a call cancelled automatically by timeout or
// caller context. It reissues the verified installation identity for a cancel frame only when the call was
// bound and the target channel negotiated origin binding; legacy calls and devices keep a nil binding.
func DeviceRelayAutoCancelOrigin(origin *wire.DeviceRelayOriginBinding, support *wire.DeviceRelayOriginSupport, ttl time.Duration) *wire.DeviceRelayOriginBinding {
	if origin == nil || !deviceRelayOriginSupported(support) {
		return nil
	}
	cancel := *origin
	cancel.Operation = HubDeviceRelayCancel
	return DeviceRelayFrameOriginWhen(&cancel, true, ttl)
}

// DeviceRelayCancelOutcome classifies whether an automatic cancellation came from the call timeout
// or from caller context cancellation.
func DeviceRelayCancelOutcome(parentErr, callErr error) (reason, code, msg string) {
	if parentErr == nil && errors.Is(callErr, context.DeadlineExceeded) {
		return "timeout", "timeout", "timed out waiting for target device"
	}
	return "caller_cancelled", "cancelled", "device relay call cancelled"
}

// ParsedDeviceRelayCall is a validated device relay call request.
type ParsedDeviceRelayCall struct {
	DeviceID      wireids.DeviceID
	Channel       string
	CallID        wire.DeviceRelayCallID
	TimeoutMs     int
	DeadlineMs    int
	Payload       wire.DeviceRelayPayload
	OriginBinding *wire.DeviceRelayOriginRequest
}

// ParseDeviceRelayCallParams validates a device relay call request and derives its timeout and deadline.
func ParseDeviceRelayCallParams(raw json.RawMessage, origin *wire.DeviceRelayOriginBinding, maxFieldBytes, defaultTimeoutMs, minTimeoutMs, maxTimeoutMs, maxPayloadBytes int) (ParsedDeviceRelayCall, error) {
	var p wire.DeviceRelayCallParams
	if err := DecodeStrictDeviceRelayJSON(raw, &p); err != nil {
		return ParsedDeviceRelayCall{}, &rpc.Error{Code: "invalid_params", Message: err.Error()}
	}
	rawDeviceID := strings.TrimSpace(string(p.DeviceID))
	if rawDeviceID == "" || len(rawDeviceID) > maxFieldBytes || !ValidDeviceRelayChannel(p.Channel) {
		return ParsedDeviceRelayCall{}, &rpc.Error{Code: "invalid_params", Message: "device_id and valid channel are required"}
	}
	if err := CheckDeviceRelayOriginTarget(origin, HubDeviceRelayCall, p.Channel, rawDeviceID); err != nil {
		return ParsedDeviceRelayCall{}, err
	}
	timeoutMs := cmp.Or(p.TimeoutMs, defaultTimeoutMs)
	if timeoutMs < minTimeoutMs || timeoutMs > maxTimeoutMs {
		return ParsedDeviceRelayCall{}, &rpc.Error{Code: "invalid_params", Message: "timeout_ms must be 0 or in [1000, 60000]"}
	}
	deadlineMs := timeoutMs
	if timeoutMs > 2_000 {
		deadlineMs = max(1_000, timeoutMs-2_000)
	}
	payload, err := NormalizeDeviceRelayObject(json.RawMessage(p.Payload), maxPayloadBytes, true)
	if err != nil {
		return ParsedDeviceRelayCall{}, &rpc.Error{Code: "invalid_params", Message: "payload: " + err.Error()}
	}
	callID := strings.TrimSpace(string(p.CallID))
	if len(callID) > maxFieldBytes {
		return ParsedDeviceRelayCall{}, &rpc.Error{Code: "invalid_params", Message: "call_id too long"}
	}
	return ParsedDeviceRelayCall{DeviceID: wireids.DeviceID(rawDeviceID), Channel: p.Channel, CallID: wire.DeviceRelayCallID(callID), TimeoutMs: timeoutMs, DeadlineMs: deadlineMs, Payload: wire.DeviceRelayPayload(payload), OriginBinding: p.OriginBinding}, nil
}

// ParsedDeviceRelayCancel is a validated device relay cancel request.
type ParsedDeviceRelayCancel struct {
	DeviceID      wireids.DeviceID
	Channel       string
	CallID        wire.DeviceRelayCallID
	Reason        string
	OriginBinding *wire.DeviceRelayOriginRequest
}

// ParseDeviceRelayCancelParams validates a device relay cancel request.
func ParseDeviceRelayCancelParams(raw json.RawMessage, origin *wire.DeviceRelayOriginBinding, maxFieldBytes int) (ParsedDeviceRelayCancel, error) {
	var p wire.DeviceRelayCancelParams
	if err := DecodeStrictDeviceRelayJSON(raw, &p); err != nil {
		return ParsedDeviceRelayCancel{}, &rpc.Error{Code: "invalid_params", Message: err.Error()}
	}
	rawDeviceID, callID := strings.TrimSpace(string(p.DeviceID)), strings.TrimSpace(string(p.CallID))
	if rawDeviceID == "" || len(rawDeviceID) > maxFieldBytes || callID == "" || len(callID) > maxFieldBytes || !ValidDeviceRelayChannel(p.Channel) {
		return ParsedDeviceRelayCancel{}, &rpc.Error{Code: "invalid_params", Message: "valid device_id, channel, and call_id are required"}
	}
	if err := CheckDeviceRelayOriginTarget(origin, HubDeviceRelayCancel, p.Channel, rawDeviceID); err != nil {
		return ParsedDeviceRelayCancel{}, err
	}
	reason := cmp.Or(strings.TrimSpace(p.Reason), "caller_cancelled")
	if len(reason) > maxFieldBytes {
		return ParsedDeviceRelayCancel{}, &rpc.Error{Code: "invalid_params", Message: "reason too long"}
	}
	return ParsedDeviceRelayCancel{DeviceID: wireids.DeviceID(rawDeviceID), Channel: p.Channel, CallID: wire.DeviceRelayCallID(callID), Reason: reason, OriginBinding: p.OriginBinding}, nil
}

// DeviceRelayDeviceLess defines discovery ordering: real devices before simulators, primary first, then most recently seen.
func DeviceRelayDeviceLess(aSim, bSim bool, a, b wire.DeviceRelayDevice) bool {
	if aSim != bSim {
		return !aSim
	}
	if a.Primary != b.Primary {
		return a.Primary
	}
	if !a.LastSeen.Equal(b.LastSeen) {
		return a.LastSeen.After(b.LastSeen)
	}
	return a.DeviceID < b.DeviceID
}
