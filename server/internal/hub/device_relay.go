package hub

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	deviceRelayFrameCall   = extwire.DeviceRelayFrameCall
	deviceRelayFrameCancel = extwire.DeviceRelayFrameCancel
)

// deviceRelayChannel is one named channel registered in memory by a paired full-access device over /api/v1/ws
// (device_relay_register). It stays strictly separate from register_phone / h.phoneTools / db.Store and carries
// only domain-agnostic device metadata plus an opaque channel-specific JSON object.
type deviceRelayChannel struct {
	Channel         string
	ProtocolVersion int
	DeviceID        wireids.DeviceID
	DeviceName      string
	Platform        string
	AppVersion      string
	Meta            wire.DeviceRelayMeta
	OriginBinding   *wire.DeviceRelayOriginSupport
	ConnectedSince  time.Time
	LastSeen        time.Time
}

type deviceRelayWireResult struct {
	OK          bool
	Result      wire.DeviceRelayResult
	Error       *wire.DeviceRelayError
	internalErr *rpc.Error
}

type deviceRelayPending struct {
	wireID   wire.DeviceRelayCallID // The map key remains the caller's public ID.
	owner    string
	channel  string
	deviceID wireids.DeviceID
	origin   *wire.DeviceRelayOriginBinding
	client   *client
	ch       chan deviceRelayWireResult
	gate     extwire.DeviceRelayCallGate
}

type deviceRelayCallFrame = extwire.DeviceRelayCallFrame
type deviceRelayCancelFrame = extwire.DeviceRelayCancelFrame

const (
	deviceRelayMaxMetaBytes         = 16 << 10
	deviceRelayMaxChannelsPerClient = 16
	deviceRelayMaxPayloadBytes      = 512 << 10
	deviceRelayMaxResultBytes       = 4 << 20
	deviceRelayMaxInFlightPerDevice = 8
	deviceRelayMaxInFlightPerExt    = 16
	deviceRelayMaxInFlightGlobal    = 128
	deviceRelayDefaultTimeoutMs     = 15_000
	deviceRelayMinTimeoutMs         = 1_000
	deviceRelayMaxTimeoutMs         = 60_000
	deviceRelaySeenMaxEntries       = 1024
	deviceRelayMaxFieldBytes        = 128
	deviceRelayMaxErrorMessageBytes = 4 << 10
)

func relayErr(code, msg string) *rpc.Error { return &rpc.Error{Code: code, Message: msg} }

func deliverRelayResult(ch chan deviceRelayWireResult, res deviceRelayWireResult) {
	select {
	case ch <- res:
	default:
	}
}

func readRelayResult(ch <-chan deviceRelayWireResult) (deviceRelayWireResult, bool) {
	select {
	case res := <-ch:
		return res, true
	default:
		return deviceRelayWireResult{}, false
	}
}

func (h *Hub) verifyDeviceRelayOrigin(from, extID string, origin *wire.DeviceRelayOriginBinding, proof string) (*wire.DeviceRelayOriginBinding, error) {
	return extwire.VerifyDeviceRelayOrigin(h.busProofKey(from), from, extID, origin, proof, time.Now())
}
func deviceRelayClientAllowed(c *client) bool {
	return c != nil && c.role == roleFull && !strings.HasPrefix(strings.TrimSpace(c.device), "pair_")
}

func clientClosed(c *client) bool {
	if c.done == nil {
		return false
	}
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

func deviceRelayDeviceID(c *client, reg *deviceRelayChannel) wireids.DeviceID {
	if id := strings.TrimSpace(c.device); id != "" || reg == nil {
		return wireids.DeviceID(id)
	}
	return wireids.DeviceID(strings.TrimSpace(string(reg.DeviceID)))
}

func clientMatchesRelayDevice(c *client, deviceID wireids.DeviceID) bool {
	if wireids.DeviceID(strings.TrimSpace(c.device)) == deviceID {
		return true
	}
	for _, reg := range c.relayChannels {
		if reg != nil && wireids.DeviceID(strings.TrimSpace(string(reg.DeviceID))) == deviceID {
			return true
		}
	}
	return false
}

func deviceRelayNewer(a *client, regA *deviceRelayChannel, b *client, regB *deviceRelayChannel) bool {
	if !a.since.Equal(b.since) {
		return a.since.After(b.since)
	}
	if regA != nil && regB != nil && !regA.LastSeen.Equal(regB.LastSeen) {
		return regA.LastSeen.After(regB.LastSeen)
	}
	return a.activeAt.After(b.activeAt)
}

func marshalDeviceRelayCancel(channel string, callID wire.DeviceRelayCallID, reason string, origin *wire.DeviceRelayOriginBinding) []byte {
	b, err := json.Marshal(deviceRelayCancelFrame{Type: deviceRelayFrameCancel, Channel: channel, CallID: callID, Reason: reason, OriginBinding: origin})
	if err != nil {
		return nil
	}
	return b
}

func (h *Hub) relayClientActiveLocked(c *client) bool {
	_, active := h.clients[c]
	return active && !clientClosed(c) && !c.stopping.Load() && !c.dropped.Load()
}

func (h *Hub) queueDeviceRelayFrameLocked(c *client, channel string, raw []byte) bool {
	if len(raw) == 0 || !h.relayClientActiveLocked(c) || c.relayChannels[channel] == nil {
		return false
	}
	// Bypass compat.ProjectJSON so opaque channel payloads are forwarded verbatim.
	return c.queueProjected(raw)
}

func (h *Hub) onDeviceRelayRegister(c *client, data []byte) {
	if !deviceRelayClientAllowed(c) {
		return
	}
	var msg extwire.DeviceRelayRegisterMessage
	if json.Unmarshal(data, &msg) != nil || !extwire.ValidDeviceRelayChannel(msg.Channel) {
		return
	}
	if msg.OriginBinding != nil && msg.OriginBinding.Version < 1 {
		return
	}
	originSupport := extwire.DeviceRelayNegotiatedSupport(msg.OriginBinding, msg.ProtocolVersion)
	meta, err := extwire.NormalizeDeviceRelayObject(json.RawMessage(msg.Meta), deviceRelayMaxMetaBytes, false)
	if err != nil {
		return
	}
	c.mu.Lock()
	helloPlatform, helloVersion := strings.TrimSpace(c.meta.Platform), strings.TrimSpace(c.meta.Version)
	c.mu.Unlock()

	now := time.Now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, active := h.clients[c]; !active || clientClosed(c) {
		return
	}
	rawDeviceID := cmp.Or(strings.TrimSpace(c.device), strings.TrimSpace(string(msg.DeviceID)))
	if rawDeviceID == "" || len(rawDeviceID) > deviceRelayMaxFieldBytes {
		return
	}
	deviceID := wireids.DeviceID(rawDeviceID)
	if c.relayChannels == nil {
		c.relayChannels = map[string]*deviceRelayChannel{}
	}
	prev := c.relayChannels[msg.Channel]
	if prev == nil && len(c.relayChannels) >= deviceRelayMaxChannelsPerClient {
		return
	}
	connectedSince := now
	if prev != nil && !prev.ConnectedSince.IsZero() {
		connectedSince = prev.ConnectedSince
	} else if !c.since.IsZero() {
		connectedSince = c.since.UTC()
	}
	c.relayChannels[msg.Channel] = &deviceRelayChannel{
		Channel:         msg.Channel,
		ProtocolVersion: max(1, msg.ProtocolVersion),
		DeviceID:        deviceID,
		DeviceName:      textfmt.ClipBytes(cmp.Or(strings.TrimSpace(msg.DeviceName), strings.TrimSpace(c.name), rawDeviceID), deviceRelayMaxFieldBytes),
		Platform:        textfmt.ClipBytes(cmp.Or(strings.TrimSpace(msg.Platform), helloPlatform), deviceRelayMaxFieldBytes),
		AppVersion:      textfmt.ClipBytes(cmp.Or(strings.TrimSpace(msg.AppVersion), helloVersion), deviceRelayMaxFieldBytes),
		Meta:            wire.DeviceRelayMeta(meta),
		OriginBinding:   originSupport,
		ConnectedSince:  connectedSince,
		LastSeen:        now,
	}
	if h.deviceRelaySeen == nil {
		h.deviceRelaySeen = map[wireids.DeviceID]bool{}
	}
	if len(h.deviceRelaySeen) >= deviceRelaySeenMaxEntries && !h.deviceRelaySeen[deviceID] {
		clear(h.deviceRelaySeen)
	}
	h.deviceRelaySeen[deviceID] = true
}

func (h *Hub) onDeviceRelayUnregister(c *client, data []byte) {
	if !deviceRelayClientAllowed(c) {
		return
	}
	var msg extwire.DeviceRelayUnregisterMessage
	if json.Unmarshal(data, &msg) != nil || !extwire.ValidDeviceRelayChannel(msg.Channel) {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(c.relayChannels, msg.Channel)
	h.failClientDeviceRelayCallsLocked(c, msg.Channel, "channel_unavailable", "relay channel unregistered on target device")
}

func (h *Hub) onDeviceRelayResult(c *client, data []byte) {
	if !deviceRelayClientAllowed(c) {
		return
	}
	var msg extwire.DeviceRelayResultMessage
	if json.Unmarshal(data, &msg) != nil || !extwire.ValidDeviceRelayChannel(msg.Channel) {
		return
	}
	wireID := wire.DeviceRelayCallID(strings.TrimSpace(string(msg.CallID)))
	if wireID == "" {
		return
	}
	trimmed := bytes.TrimSpace(json.RawMessage(msg.Result))
	var wireRes deviceRelayWireResult
	if len(trimmed) > deviceRelayMaxResultBytes {
		wireRes.internalErr = relayErr("response_too_large", "device relay result exceeds 4 MiB limit")
	} else {
		wireRes.OK = msg.OK
		if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
			wireRes.Result = wire.DeviceRelayResult(bytes.Clone(trimmed))
		}
		if msg.Error != nil {
			wireRes.Error = &wire.DeviceRelayError{
				Code:    textfmt.ClipBytes(strings.TrimSpace(msg.Error.Code), deviceRelayMaxFieldBytes),
				Message: textfmt.ClipBytes(strings.TrimSpace(msg.Error.Message), deviceRelayMaxErrorMessageBytes),
			}
		}
	}
	h.mu.Lock()
	for callID, cur := range h.deviceRelayCalls {
		if cur.wireID == wireID && cur.client == c && cur.channel == msg.Channel {
			deliverRelayResult(cur.ch, wireRes)
			cur.gate.Close()
			h.removeDeviceRelayCallLocked(callID)
			if reg := c.relayChannels[msg.Channel]; reg != nil {
				reg.LastSeen = time.Now().UTC()
			}
			break
		}
	}
	h.mu.Unlock()
}

// removeDeviceRelayCallLocked removes callID and updates all concurrency counters. Caller holds h.mu.
func (h *Hub) removeDeviceRelayCallLocked(callID string) *deviceRelayPending {
	pending := h.deviceRelayCalls[callID]
	if pending == nil {
		return nil
	}
	delete(h.deviceRelayCalls, callID)
	if n := h.deviceRelayByExt[pending.owner] - 1; n <= 0 {
		delete(h.deviceRelayByExt, pending.owner)
	} else {
		h.deviceRelayByExt[pending.owner] = n
	}
	if n := h.deviceRelayByDevice[pending.deviceID] - 1; n <= 0 {
		delete(h.deviceRelayByDevice, pending.deviceID)
	} else {
		h.deviceRelayByDevice[pending.deviceID] = n
	}
	return pending
}

// failClientDeviceRelayCallsLocked fails in-flight relay calls bound to c (and channel when non-empty). Caller holds h.mu.
func (h *Hub) failClientDeviceRelayCallsLocked(c *client, channel, code, message string) {
	for id, pending := range h.deviceRelayCalls {
		if pending.client != c || (channel != "" && pending.channel != channel) {
			continue
		}
		deliverRelayResult(pending.ch, deviceRelayWireResult{internalErr: relayErr(code, message)})
		pending.gate.Close()
		h.removeDeviceRelayCallLocked(id)
	}
}

func (h *Hub) hubDeviceRelayDevices(raw json.RawMessage) (wire.DeviceRelayDevicesResult, error) {
	var p wire.DeviceRelayDevicesParams
	if err := extwire.DecodeStrictDeviceRelayJSON(raw, &p); err != nil {
		return wire.DeviceRelayDevicesResult{}, relayErr("invalid_params", err.Error())
	}
	if !extwire.ValidDeviceRelayChannel(p.Channel) {
		return wire.DeviceRelayDevicesResult{}, relayErr("invalid_params", "invalid channel")
	}
	type candidate struct {
		client *client
		reg    deviceRelayChannel
		sim    bool
		device wire.DeviceRelayDevice
	}
	h.mu.Lock()
	primaryCred := h.primaryPhone.CredentialID
	bestByID := map[wireids.DeviceID]*candidate{}
	for c := range h.clients {
		if clientClosed(c) || !deviceRelayClientAllowed(c) {
			continue
		}
		reg := c.relayChannels[p.Channel]
		devID := deviceRelayDeviceID(c, reg)
		if reg == nil || devID == "" {
			continue
		}
		if prev, ok := bestByID[devID]; ok && !deviceRelayNewer(c, reg, prev.client, &prev.reg) {
			continue
		}
		regCopy, credID := *reg, strings.TrimSpace(c.device)
		bestByID[devID] = &candidate{
			client: c, reg: regCopy, sim: c.sim,
			device: wire.DeviceRelayDevice{
				DeviceID: wire.DeviceRelayDeviceID(devID), CredentialID: wire.DeviceRelayCredentialID(credID), Name: regCopy.DeviceName,
				Platform: regCopy.Platform, AppVersion: regCopy.AppVersion,
				Online: true, Primary: primaryCred != "" && credID == primaryCred,
				Channel: regCopy.Channel, ProtocolVersion: regCopy.ProtocolVersion,
				OriginBinding: regCopy.OriginBinding,
				Meta:          wire.DeviceRelayMeta(bytes.Clone(json.RawMessage(regCopy.Meta))), ConnectedSince: regCopy.ConnectedSince.UTC(), LastSeen: regCopy.LastSeen.UTC(),
			},
		}
	}
	h.mu.Unlock()

	list := make([]*candidate, 0, len(bestByID))
	for _, cand := range bestByID {
		list = append(list, cand)
	}
	sort.Slice(list, func(i, j int) bool {
		return extwire.DeviceRelayDeviceLess(list[i].sim, list[j].sim, list[i].device, list[j].device)
	})
	devices := make([]wire.DeviceRelayDevice, len(list))
	for i, cand := range list {
		devices[i] = cand.device
	}
	return wire.DeviceRelayDevicesResult{Devices: devices}, nil
}

func (h *Hub) hubDeviceRelayCall(ctx context.Context, from, extID string, raw json.RawMessage) (wire.DeviceRelayCallResult, error) {
	return h.hubDeviceRelayCallOrigin(ctx, from, extID, raw, nil)
}

func (h *Hub) finishPendingLocked(callID string, pending *deviceRelayPending) {
	pending.gate.Close()
	if h.deviceRelayCalls[callID] == pending {
		h.removeDeviceRelayCallLocked(callID)
	}
}

func (h *Hub) dispatchDeviceRelayCall(ctx context.Context, callID string, pending *deviceRelayPending, frame deviceRelayCallFrame) error {
	raw, err := json.Marshal(frame)
	if err != nil {
		return relayErr("internal_error", "failed to encode device relay call")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var fail error
	if res, ok := readRelayResult(pending.ch); ok && res.internalErr != nil {
		fail = res.internalErr
	} else if !h.relayClientActiveLocked(pending.client) {
		fail = relayErr("device_disconnected", "target device disconnected mid-call")
	} else if pending.client.relayChannels[pending.channel] == nil {
		fail = relayErr("channel_unavailable", "relay channel unregistered on target device")
	} else if ctx.Err() != nil {
		fail = relayErr("cancelled", "device relay call cancelled")
	} else {
		switch pending.gate.Dispatch(func() bool { return h.queueDeviceRelayFrameLocked(pending.client, pending.channel, raw) }) {
		case extwire.DeviceRelayWithdrawn:
			fail = relayErr("cancelled", "device relay call cancelled")
		case extwire.DeviceRelayQueueFull:
			fail = relayErr("device_disconnected", "target device outbound queue full")
		}
	}
	if fail != nil {
		h.finishPendingLocked(callID, pending)
	}
	return fail
}

func (h *Hub) waitDeviceRelayCall(ctx context.Context, callID string, pending *deviceRelayPending, timeoutMs int, originSupport *wire.DeviceRelayOriginSupport) (wire.DeviceRelayCallResult, error) {
	callCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()
	settle := func(res deviceRelayWireResult) (wire.DeviceRelayCallResult, error) {
		if res.internalErr != nil {
			return wire.DeviceRelayCallResult{}, res.internalErr
		}
		return wire.DeviceRelayCallResult{CallID: wire.DeviceRelayCallID(callID), DeviceID: wire.DeviceRelayDeviceID(pending.deviceID), Channel: pending.channel, Ok: res.OK, Result: res.Result, Error: res.Error}, nil
	}
	if res, ok := readRelayResult(pending.ch); ok {
		return settle(res)
	}
	select {
	case res := <-pending.ch:
		return settle(res)
	case <-pending.client.done:
		if res, ok := readRelayResult(pending.ch); ok {
			return settle(res)
		}
		h.mu.Lock()
		if res, ok := readRelayResult(pending.ch); ok {
			h.mu.Unlock()
			return settle(res)
		}
		h.finishPendingLocked(callID, pending)
		h.mu.Unlock()
		return wire.DeviceRelayCallResult{}, relayErr("device_disconnected", "target device disconnected mid-call")
	case <-callCtx.Done():
		if res, ok := readRelayResult(pending.ch); ok {
			return settle(res)
		}
		reason, code, msg := extwire.DeviceRelayCancelOutcome(ctx.Err(), callCtx.Err())
		raw := marshalDeviceRelayCancel(pending.channel, pending.wireID, reason, extwire.DeviceRelayAutoCancelOrigin(pending.origin, originSupport, extwire.DeviceRelayCancelOriginTTL))
		h.mu.Lock()
		if res, ok := readRelayResult(pending.ch); ok {
			h.mu.Unlock()
			return settle(res)
		}
		pending.gate.Cancel(func() { h.queueDeviceRelayFrameLocked(pending.client, pending.channel, raw) })
		h.finishPendingLocked(callID, pending)
		h.mu.Unlock()
		return wire.DeviceRelayCallResult{}, relayErr(code, msg)
	}
}

func (h *Hub) hubDeviceRelayCallOrigin(ctx context.Context, from, extID string, raw json.RawMessage, origin *wire.DeviceRelayOriginBinding) (wire.DeviceRelayCallResult, error) {
	p, err := extwire.ParseDeviceRelayCallParams(raw, origin, deviceRelayMaxFieldBytes, deviceRelayDefaultTimeoutMs, deviceRelayMinTimeoutMs, deviceRelayMaxTimeoutMs, deviceRelayMaxPayloadBytes)
	if err != nil {
		return wire.DeviceRelayCallResult{}, err
	}
	rawDeviceID, deviceID, timeoutMs, deadlineMs, payload, callID := string(p.DeviceID), p.DeviceID, p.TimeoutMs, p.DeadlineMs, p.Payload, string(p.CallID)
	if callID == "" {
		callID = "dr_" + randomHex(8)
	}
	if ctx.Err() != nil {
		return wire.DeviceRelayCallResult{}, relayErr("cancelled", "device relay call cancelled")
	}
	owner := extwire.BoundDeviceRelayOwner(from, extID, origin)

	h.mu.Lock()
	var target *client
	var targetReg *deviceRelayChannel
	connectedNoChannel := false
	for c := range h.clients {
		if clientClosed(c) || !deviceRelayClientAllowed(c) || !clientMatchesRelayDevice(c, deviceID) {
			continue
		}
		reg := c.relayChannels[p.Channel]
		if reg == nil {
			connectedNoChannel = true
			continue
		}
		if target == nil || deviceRelayNewer(c, reg, target, targetReg) {
			target, targetReg = c, reg
		}
	}
	if target == nil {
		knownOffline := h.deviceRelaySeen[deviceID]
		for _, reg := range h.phoneTools {
			knownOffline = knownOffline || reg.CredentialID == rawDeviceID || reg.DeviceID == rawDeviceID
		}
		h.mu.Unlock()
		if connectedNoChannel {
			return wire.DeviceRelayCallResult{}, relayErr("channel_unavailable", "target device is connected but channel is not registered")
		}
		if knownOffline {
			return wire.DeviceRelayCallResult{}, relayErr("device_offline", "target device is not currently connected")
		}
		return wire.DeviceRelayCallResult{}, relayErr("device_not_found", "target device not found")
	}
	forwardOrigin, bindErr := extwire.AuthorizeDeviceRelayCall(targetReg.OriginBinding, p.OriginBinding, origin != nil)
	if bindErr != nil {
		h.mu.Unlock()
		return wire.DeviceRelayCallResult{}, bindErr
	}
	frameOrigin := extwire.DeviceRelayFrameOriginWhen(origin, forwardOrigin, time.Duration(deadlineMs)*time.Millisecond)
	originSupport := targetReg.OriginBinding
	if h.deviceRelayCalls == nil {
		h.deviceRelayCalls = map[string]*deviceRelayPending{}
	}
	if h.deviceRelayByExt == nil {
		h.deviceRelayByExt = map[string]int{}
	}
	if h.deviceRelayByDevice == nil {
		h.deviceRelayByDevice = map[wireids.DeviceID]int{}
	}
	if _, dup := h.deviceRelayCalls[callID]; dup {
		h.mu.Unlock()
		return wire.DeviceRelayCallResult{}, relayErr("invalid_params", "duplicate in-flight call_id")
	}
	if len(h.deviceRelayCalls) >= deviceRelayMaxInFlightGlobal || h.deviceRelayByExt[owner] >= deviceRelayMaxInFlightPerExt || h.deviceRelayByDevice[deviceID] >= deviceRelayMaxInFlightPerDevice {
		h.mu.Unlock()
		return wire.DeviceRelayCallResult{}, relayErr("busy", "device relay concurrency limit reached")
	}
	ch := make(chan deviceRelayWireResult, 1)
	pending := &deviceRelayPending{wireID: wire.DeviceRelayCallID("dr_" + randomHex(16)), owner: owner, channel: p.Channel, deviceID: deviceID, origin: origin, client: target, ch: ch}
	h.deviceRelayCalls[callID] = pending
	h.deviceRelayByExt[owner]++
	h.deviceRelayByDevice[deviceID]++
	h.mu.Unlock()

	defer func() {
		h.mu.Lock()
		h.finishPendingLocked(callID, pending)
		h.mu.Unlock()
	}()

	if err := h.dispatchDeviceRelayCall(ctx, callID, pending, deviceRelayCallFrame{Type: deviceRelayFrameCall, Channel: p.Channel, CallID: pending.wireID, DeadlineMs: deadlineMs, OriginBinding: frameOrigin, Payload: wire.DeviceRelayPayload(payload)}); err != nil {
		return wire.DeviceRelayCallResult{}, err
	}
	return h.waitDeviceRelayCall(ctx, callID, pending, timeoutMs, originSupport)
}

func (h *Hub) hubDeviceRelayCancel(from, extID string, raw json.RawMessage) (wire.DeviceRelayCancelResult, error) {
	return h.hubDeviceRelayCancelOrigin(from, extID, raw, nil)
}

func (h *Hub) hubDeviceRelayCancelOrigin(from, extID string, raw json.RawMessage, origin *wire.DeviceRelayOriginBinding) (wire.DeviceRelayCancelResult, error) {
	p, err := extwire.ParseDeviceRelayCancelParams(raw, origin, deviceRelayMaxFieldBytes)
	if err != nil {
		return wire.DeviceRelayCancelResult{}, err
	}
	deviceID, callID, reason := p.DeviceID, string(p.CallID), p.Reason
	owner := extwire.BoundDeviceRelayOwner(from, extID, origin)

	h.mu.Lock()
	cur := h.deviceRelayCalls[callID]
	if cur == nil || (cur.owner == owner && (cur.deviceID != deviceID || cur.channel != p.Channel)) {
		h.mu.Unlock()
		return wire.DeviceRelayCancelResult{Cancelled: false}, nil
	}
	if cur.owner != owner {
		h.mu.Unlock()
		return wire.DeviceRelayCancelResult{Cancelled: false}, relayErr("permission_denied", "cannot cancel another extension's relay call")
	}
	var originSupport *wire.DeviceRelayOriginSupport
	if targetReg := cur.client.relayChannels[p.Channel]; targetReg != nil {
		originSupport = targetReg.OriginBinding
	}
	forwardOrigin, bindErr := extwire.AuthorizeDeviceRelayCancel(originSupport, p.OriginBinding, cur.origin != nil, origin != nil)
	if bindErr != nil {
		h.mu.Unlock()
		return wire.DeviceRelayCancelResult{Cancelled: false}, bindErr
	}
	frameOrigin := extwire.DeviceRelayFrameOriginWhen(origin, forwardOrigin, extwire.DeviceRelayCancelOriginTTL)
	wireID := cur.wireID
	h.mu.Unlock()

	cancelRaw := marshalDeviceRelayCancel(p.Channel, wireID, reason, frameOrigin)
	h.mu.Lock()
	if h.deviceRelayCalls[callID] != cur {
		h.mu.Unlock()
		return wire.DeviceRelayCancelResult{Cancelled: false}, nil
	}
	deliverRelayResult(cur.ch, deviceRelayWireResult{internalErr: relayErr("cancelled", "device relay call cancelled")})
	cur.gate.Cancel(func() { h.queueDeviceRelayFrameLocked(cur.client, p.Channel, cancelRaw) })
	h.removeDeviceRelayCallLocked(callID)
	h.mu.Unlock()
	return wire.DeviceRelayCancelResult{Cancelled: true}, nil
}
