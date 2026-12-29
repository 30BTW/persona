package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

type relayTestReply struct {
	result wire.DeviceRelayCallResult
	err    error
}

type relayTestFataler interface{ Fatalf(string, ...any) }

func startTestRelayCall(ctx context.Context, h *Hub, manager, owner, request string) <-chan relayTestReply {
	reply := make(chan relayTestReply, 1)
	go func() {
		result, err := h.hubDeviceRelayCall(ctx, manager, owner, json.RawMessage(request))
		reply <- relayTestReply{result, err}
	}()
	return reply
}

func receiveTestRelay[T any](t relayTestFataler, ch <-chan T) T {
	select {
	case value := <-ch:
		return value
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for relay %T", ch)
		var zero T
		return zero
	}
}

func readTestRelayFrame[T any](t relayTestFataler, c *client) T {
	var frame T
	if err := json.Unmarshal(receiveTestRelay(t, c.out), &frame); err != nil {
		t.Fatalf("decode relay frame: %v", err)
	}
	return frame
}

func testRelaySuccess(frame deviceRelayCallFrame, result string) []byte {
	return fmt.Appendf(nil, `{"type":"device_relay_result","channel":%q,"call_id":%q,"ok":true,"result":%s}`, frame.Channel, frame.CallID, result)
}

func requireRelayCode(t testing.TB, err error, code string) {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != code {
		t.Fatalf("err = %v, want %s", err, code)
	}
}

func assertNoRelayFrame(t testing.TB, c *client) {
	t.Helper()
	select {
	case stray := <-c.out:
		t.Fatalf("unexpected relay frame: %s", stray)
	default:
	}
}

func assertRelayCountersEmpty(t testing.TB, h *Hub) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.deviceRelayCalls) != 0 || len(h.deviceRelayByExt) != 0 || len(h.deviceRelayByDevice) != 0 {
		t.Fatalf("leaked concurrency tracking: calls=%d ext=%v dev=%v", len(h.deviceRelayCalls), h.deviceRelayByExt, h.deviceRelayByDevice)
	}
}

func waitTestRelayGroup(t testing.TB, wg *sync.WaitGroup) {
	t.Helper()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	receiveTestRelay(t, done)
}

func addTestRelayClient(t *testing.T, h *Hub, deviceID, role string, sim bool, since time.Time) (*client, chan struct{}) {
	t.Helper()
	done := make(chan struct{})
	c := &client{hub: h, out: make(chan []byte, 64), done: done, device: deviceID, role: role, sim: sim, since: since, activeAt: since}
	h.mu.Lock()
	h.clients[c] = struct{}{}
	h.mu.Unlock()
	t.Cleanup(func() { h.mu.Lock(); delete(h.clients, c); h.mu.Unlock() })
	return c, done
}

func relayRegisterFrame(channel, deviceID, name, platform, appVersion string, meta any) []byte {
	m := map[string]any{"type": "device_relay_register", "channel": channel, "protocol_version": 1, "device_id": deviceID, "device_name": name}
	if platform != "" {
		m["platform"] = platform
	}
	if appVersion != "" {
		m["app_version"] = appVersion
	}
	if meta != nil {
		m["meta"] = meta
	}
	b, _ := json.Marshal(m)
	return b
}

func regRelay(h *Hub, c *client, channel, deviceID string) {
	h.onClientMessage(context.Background(), c, relayRegisterFrame(channel, deviceID, deviceID, "android", "1.0", nil))
}

func TestDeviceRelayRegistrationIsolationLimitsAndDiscovery(t *testing.T) {
	h, now := newTestHub(t), time.Now().UTC()
	for _, denied := range []struct{ id, role string }{{"dev_watch", roleAnswer}, {"dev_scoped", roleScoped}, {"dev_readonly", roleReadOnly}, {"pair_transient", roleFull}} {
		c, _ := addTestRelayClient(t, h, denied.id, denied.role, false, now)
		h.onClientMessage(t.Context(), c, relayRegisterFrame("alpha", denied.id, denied.id, "web", "1.0", map[string]any{"k": 1}))
	}
	droppedClient, droppedDone := addTestRelayClient(t, h, "dev_dropped_reg", roleFull, false, now)
	close(droppedDone)
	h.dropClient(droppedClient)
	regRelay(h, droppedClient, "alpha", "dev_dropped_reg")

	simClient, _ := addTestRelayClient(t, h, "dev_sim", roleFull, true, now.Add(4*time.Second))
	secondReal, _ := addTestRelayClient(t, h, "dev_second", roleFull, false, now.Add(2*time.Second))
	secondReal.mu.Lock()
	secondReal.meta.Platform, secondReal.meta.Version = "ios", "2.1.0"
	secondReal.mu.Unlock()
	oldPrimary, _ := addTestRelayClient(t, h, "dev_primary", roleFull, false, now.Add(1*time.Second))
	newPrimary, _ := addTestRelayClient(t, h, "dev_primary", roleFull, false, now.Add(3*time.Second))
	h.mu.Lock()
	h.primaryPhone = phonePrimary{CredentialID: "dev_primary", Name: "Primary"}
	h.mu.Unlock()

	h.onClientMessage(t.Context(), simClient, relayRegisterFrame("alpha", "dev_sim", "Simulator", "android", "1.0", map[string]any{"sim": true}))
	h.onClientMessage(t.Context(), secondReal, relayRegisterFrame("alpha", "dev_second", "Second", "", "", map[string]any{"tier": "b"}))
	h.onClientMessage(t.Context(), secondReal, relayRegisterFrame("beta", "dev_second", "Second", "ios", "2.1.0", map[string]any{"secret": "beta_only"}))
	h.onClientMessage(t.Context(), oldPrimary, relayRegisterFrame("alpha", "dev_spoofed", "Old Conn", "android", "1.0", map[string]any{"rev": 1}))
	h.onClientMessage(t.Context(), newPrimary, relayRegisterFrame("alpha", "dev_spoofed", "Primary New", "android", "1.4", map[string]any{"rev": 2}))
	h.onClientMessage(t.Context(), secondReal, relayRegisterFrame("gamma", "dev_second", "Second", "ios", "2.1.0", []int{1, 2, 3}))
	h.onClientMessage(t.Context(), secondReal, relayRegisterFrame("gamma", "dev_second", "Second", "ios", "2.1.0", map[string]any{"blob": strings.Repeat("x", deviceRelayMaxMetaBytes)}))
	h.onClientMessage(t.Context(), secondReal, relayRegisterFrame("BadUpper", "dev_second", "Second", "ios", "2.1.0", map[string]any{}))

	capClient, _ := addTestRelayClient(t, h, "dev_cap", roleFull, false, now.Add(5*time.Second))
	for i := range deviceRelayMaxChannelsPerClient {
		h.onClientMessage(t.Context(), capClient, relayRegisterFrame(fmt.Sprintf("ch_%02d", i), "dev_cap", "Cap", "linux", "1.0", map[string]any{"i": i}))
	}
	h.onClientMessage(t.Context(), capClient, relayRegisterFrame("ch_overflow", "dev_cap", "Cap", "linux", "1.0", map[string]any{"i": 99}))
	h.onClientMessage(t.Context(), capClient, relayRegisterFrame("ch_00", "dev_cap", "Cap Updated", "linux", "1.1", map[string]any{"updated": true}))
	h.mu.Lock()
	capOK := len(capClient.relayChannels) == deviceRelayMaxChannelsPerClient && capClient.relayChannels["ch_overflow"] == nil && capClient.relayChannels["ch_00"].DeviceName == "Cap Updated" && len(droppedClient.relayChannels) == 0
	phoneTools := len(h.phoneTools)
	h.mu.Unlock()
	if !capOK {
		t.Fatalf("unexpected channel cap state: cap=%+v dropped=%+v", capClient.relayChannels, droppedClient.relayChannels)
	}
	if view := h.phonePrimaryView([]db.DeviceToken{{ID: "dev_primary"}}); len(h.phoneToolList()) != 0 || phoneTools != 0 || len(view.Candidates) != 0 {
		t.Fatalf("device relay polluted phone tools: tools=%d view=%+v", phoneTools, view.Candidates)
	}

	raw, handled, err := h.extAppCall(t.Context(), "mgr-1", assistantwire.AppCall{AppID: extwire.AppHub, Method: extwire.HubDeviceRelayDevices, Params: json.RawMessage(`{"extension":"ext-a","request":{"channel":"alpha"}}`)})
	var res wire.DeviceRelayDevicesResult
	if !handled || err != nil || json.Unmarshal(raw, &res) != nil || len(res.Devices) != 3 || res.Devices[0].DeviceID != "dev_primary" || res.Devices[0].Name != "Primary New" || !res.Devices[0].Primary || string(res.Devices[0].Meta) != `{"rev":2}` ||
		res.Devices[1].DeviceID != "dev_second" || res.Devices[1].Platform != "ios" || res.Devices[1].AppVersion != "2.1.0" || res.Devices[2].DeviceID != "dev_sim" {
		t.Fatalf("devices(alpha): handled=%v err=%v res=%+v", handled, err, res)
	}
	betaRes, betaErr := h.hubDeviceRelayDevices(json.RawMessage(`{"channel":"beta"}`))
	gammaRes, gammaErr := h.hubDeviceRelayDevices(json.RawMessage(`{"channel":"gamma"}`))
	if betaErr != nil || len(betaRes.Devices) != 1 || betaRes.Devices[0].DeviceID != "dev_second" || string(betaRes.Devices[0].Meta) != `{"secret":"beta_only"}` || gammaErr != nil || len(gammaRes.Devices) != 0 {
		t.Fatalf("devices beta=%+v err=%v gamma=%+v err=%v", betaRes, betaErr, gammaRes, gammaErr)
	}
}

func TestDeviceRelayTargetedRoutingSpoofAndPayloadLimits(t *testing.T) {
	h, now := newTestHub(t), time.Now().UTC()
	devA, _ := addTestRelayClient(t, h, "dev_a", roleFull, false, now)
	devB, _ := addTestRelayClient(t, h, "dev_b", roleFull, false, now.Add(time.Second))
	addTestRelayClient(t, h, "dev_nochan", roleFull, false, now.Add(2*time.Second))
	h.mu.Lock()
	h.primaryPhone = phonePrimary{CredentialID: "dev_a", Name: "Dev A"}
	h.mu.Unlock()
	regRelay(h, devA, "alpha", "dev_a")
	regRelay(h, devB, "alpha", "dev_b")

	_, err := h.hubDeviceRelayCall(t.Context(), "mgr", "ext-a", json.RawMessage(`{"device_id":"dev_missing","channel":"alpha"}`))
	requireRelayCode(t, err, "device_not_found")
	_, err = h.hubDeviceRelayCall(t.Context(), "mgr", "ext-a", json.RawMessage(`{"device_id":"dev_nochan","channel":"alpha"}`))
	requireRelayCode(t, err, "channel_unavailable")
	for _, bad := range []string{
		`{}`, `{"device_id":"dev_b","channel":"Bad"}`, `{"device_id":"dev_b","channel":"alpha","extra":true}`, `{"device_id":"dev_b","channel":"alpha","payload":[1,2,3]}`,
		`{"device_id":"","channel":"alpha"}`, `{"device_id":"dev_b","channel":"alpha","timeout_ms":999}`, `{"device_id":"dev_b","channel":"alpha","timeout_ms":60001}`, `{"device_id":"dev_b","channel":"alpha","timeout_ms":-1}`,
		`{"device_id":"dev_b","channel":"alpha","call_id":"` + strings.Repeat("c", 129) + `"}`,
		fmt.Sprintf(`{"device_id":"dev_b","channel":"alpha","payload":{"blob":"%s"}}`, strings.Repeat("a", deviceRelayMaxPayloadBytes)),
	} {
		_, err = h.hubDeviceRelayCall(t.Context(), "mgr", "ext-a", json.RawMessage(bad))
		requireRelayCode(t, err, "invalid_params")
	}

	reply := startTestRelayCall(t.Context(), h, "mgr", "ext-a", `{"device_id":"dev_b","channel":"alpha","call_id":"dr_b1","timeout_ms":10000,"payload":{"step":1,"url":"persona://settings/connectors/phone"}}`)
	dispatched := readTestRelayFrame[deviceRelayCallFrame](t, devB)
	assertNoRelayFrame(t, devA)
	if dispatched.Type != deviceRelayFrameCall || dispatched.Channel != "alpha" || dispatched.CallID == "" || dispatched.CallID == "dr_b1" || dispatched.DeadlineMs != 8000 || string(dispatched.Payload) != `{"step":1,"url":"persona://settings/connectors/phone"}` {
		t.Fatalf("unexpected dispatched frame: %+v", dispatched)
	}
	_, err = h.hubDeviceRelayCall(t.Context(), "mgr", "ext-a", json.RawMessage(`{"device_id":"dev_b","channel":"alpha","call_id":"dr_b1"}`))
	requireRelayCode(t, err, "invalid_params")
	h.onClientMessage(t.Context(), devA, testRelaySuccess(dispatched, `{"spoof":1}`))
	h.onClientMessage(t.Context(), devB, testRelaySuccess(deviceRelayCallFrame{Channel: "beta", CallID: dispatched.CallID}, `{"spoof":2}`))
	h.onClientMessage(t.Context(), devB, testRelaySuccess(dispatched, `{"value":42}`))
	got := receiveTestRelay(t, reply)
	if res := got.result; got.err != nil || !res.Ok || res.CallID != "dr_b1" || res.DeviceID != "dev_b" || res.Channel != "alpha" || string(res.Result) != `{"value":42}` {
		t.Fatalf("unexpected result: %+v, err=%v", res, got.err)
	}

	reply = startTestRelayCall(t.Context(), h, "mgr", "ext-a", `{"device_id":"dev_b","channel":"alpha","call_id":"dr_err","timeout_ms":5000}`)
	failedCall := readTestRelayFrame[deviceRelayCallFrame](t, devB)
	h.onClientMessage(t.Context(), devB, fmt.Appendf(nil, `{"type":"device_relay_result","channel":"alpha","call_id":%q,"ok":false,"error":{"code":"permission_needed","message":%q}}`, failedCall.CallID, strings.Repeat("m", deviceRelayMaxErrorMessageBytes+256)))
	got = receiveTestRelay(t, reply)
	if res := got.result; got.err != nil || res.Ok || res.Error == nil || res.Error.Code != "permission_needed" || len(res.Error.Message) > deviceRelayMaxErrorMessageBytes {
		t.Fatalf("unexpected device error result: %+v, err=%v", res, got.err)
	}

	reply = startTestRelayCall(t.Context(), h, "mgr", "ext-a", `{"device_id":"dev_b","channel":"alpha","call_id":"dr_big","timeout_ms":5000}`)
	bigCall := readTestRelayFrame[deviceRelayCallFrame](t, devB)
	h.onClientMessage(t.Context(), devB, testRelaySuccess(bigCall, fmt.Sprintf(`{"data":%q}`, strings.Repeat("z", deviceRelayMaxResultBytes))))
	requireRelayCode(t, receiveTestRelay(t, reply).err, "response_too_large")

	devFull, _ := addTestRelayClient(t, h, "dev_full", roleFull, false, now.Add(3*time.Second))
	devFull.out = make(chan []byte, 1)
	devFull.out <- []byte(`{"type":"occupy"}`)
	regRelay(h, devFull, "alpha", "dev_full")
	_, err = h.hubDeviceRelayCall(t.Context(), "mgr", "ext-a", json.RawMessage(`{"device_id":"dev_full","channel":"alpha","call_id":"dr_qfull","timeout_ms":10000}`))
	requireRelayCode(t, err, "device_disconnected")
	assertRelayCountersEmpty(t, h)
}

func TestDeviceRelayConcurrencyGates(t *testing.T) {
	h, now := newTestHub(t), time.Now().UTC()
	clients := make([]*client, 18)
	for i := range clients {
		devID := fmt.Sprintf("dev_%02d", i)
		c, _ := addTestRelayClient(t, h, devID, roleFull, false, now.Add(time.Duration(i)*time.Millisecond))
		regRelay(h, c, "alpha", devID)
		clients[i] = c
	}
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	defer func() { cancel(); waitTestRelayGroup(t, &wg) }()
	wireIDs := make(map[wire.DeviceRelayCallID]bool)
	startCall := func(extID, devID, callID string, target *client) {
		wg.Go(func() {
			_, _ = h.hubDeviceRelayCall(ctx, "mgr", extID, json.RawMessage(fmt.Sprintf(`{"device_id":%q,"channel":"alpha","call_id":%q,"timeout_ms":20000}`, devID, callID)))
		})
		frame := readTestRelayFrame[deviceRelayCallFrame](t, target)
		if frame.Type != deviceRelayFrameCall || frame.CallID == "" || string(frame.CallID) == callID || wireIDs[frame.CallID] {
			t.Fatalf("expected a fresh wire ID for %s on %s, got %+v", callID, devID, frame)
		}
		wireIDs[frame.CallID] = true
	}
	for i := range deviceRelayMaxInFlightPerDevice {
		startCall("ext_dev", "dev_00", fmt.Sprintf("d0_%d", i), clients[0])
	}
	_, err := h.hubDeviceRelayCall(ctx, "mgr", "ext_other", json.RawMessage(`{"device_id":"dev_00","channel":"alpha","call_id":"d0_over"}`))
	requireRelayCode(t, err, "busy")
	for i := range deviceRelayMaxInFlightPerDevice {
		startCall("ext_dev", "dev_01", fmt.Sprintf("d1_%d", i), clients[1])
	}
	_, err = h.hubDeviceRelayCall(ctx, "mgr", "ext_dev", json.RawMessage(`{"device_id":"dev_02","channel":"alpha","call_id":"ext_over"}`))
	requireRelayCode(t, err, "busy")
	for d := 2; d < 16; d++ {
		for j := range deviceRelayMaxInFlightPerDevice {
			startCall(fmt.Sprintf("ext_pool_%02d", d/2), fmt.Sprintf("dev_%02d", d), fmt.Sprintf("g_%d_%d", d, j), clients[d])
		}
	}
	_, err = h.hubDeviceRelayCall(ctx, "mgr", "ext_fresh", json.RawMessage(`{"device_id":"dev_16","channel":"alpha","call_id":"global_over"}`))
	requireRelayCode(t, err, "busy")
	cancel()
	waitTestRelayGroup(t, &wg)
	assertRelayCountersEmpty(t, h)
}

func TestDeviceRelayFastFailDisconnectAndUnregister(t *testing.T) {
	h, now := newTestHub(t), time.Now().UTC()
	devDrop, doneDrop := addTestRelayClient(t, h, "dev_drop", roleFull, false, now)
	regRelay(h, devDrop, "alpha", "dev_drop")
	reply := startTestRelayCall(t.Context(), h, "mgr", "ext-a", `{"device_id":"dev_drop","channel":"alpha","call_id":"dr_drop","timeout_ms":20000}`)
	receiveTestRelay(t, devDrop.out)
	start := time.Now()
	close(doneDrop)
	h.dropClient(devDrop)
	requireRelayCode(t, receiveTestRelay(t, reply).err, "device_disconnected")
	if time.Since(start) > 2*time.Second {
		t.Fatalf("disconnect took too long: %v", time.Since(start))
	}
	assertNoRelayFrame(t, devDrop)
	h.dropClient(devDrop)
	assertNoRelayFrame(t, devDrop)
	_, err := h.hubDeviceRelayCall(t.Context(), "mgr", "ext-a", json.RawMessage(`{"device_id":"dev_drop","channel":"alpha"}`))
	requireRelayCode(t, err, "device_offline")

	devMulti, _ := addTestRelayClient(t, h, "dev_multi", roleFull, false, now.Add(time.Second))
	regRelay(h, devMulti, "alpha", "dev_multi")
	regRelay(h, devMulti, "beta", "dev_multi")
	alpha := startTestRelayCall(t.Context(), h, "mgr", "ext-a", `{"device_id":"dev_multi","channel":"alpha","call_id":"dr_m_alpha","timeout_ms":15000}`)
	beta := startTestRelayCall(t.Context(), h, "mgr", "ext-b", `{"device_id":"dev_multi","channel":"beta","call_id":"dr_m_beta","timeout_ms":15000}`)
	var betaFrame deviceRelayCallFrame
	for range 2 {
		if frame := readTestRelayFrame[deviceRelayCallFrame](t, devMulti); frame.Channel == "beta" {
			betaFrame = frame
		}
	}
	h.onClientMessage(t.Context(), devMulti, []byte(`{"type":"device_relay_unregister","channel":"alpha"}`))
	requireRelayCode(t, receiveTestRelay(t, alpha).err, "channel_unavailable")
	assertNoRelayFrame(t, devMulti)
	h.onClientMessage(t.Context(), devMulti, []byte(`{"type":"device_relay_unregister","channel":"alpha"}`))
	assertNoRelayFrame(t, devMulti)
	h.onClientMessage(t.Context(), devMulti, testRelaySuccess(betaFrame, `{"beta":true}`))
	if got := receiveTestRelay(t, beta); got.err != nil || !got.result.Ok || got.result.Channel != "beta" || got.result.CallID != "dr_m_beta" {
		t.Fatalf("unexpected beta reply: %+v", got)
	}
}

func TestDeviceRelayCancelAndReusePublicID(t *testing.T) {
	h := newTestHub(t)
	device, _ := addTestRelayClient(t, h, "dev_cancel", roleFull, false, time.Now())
	h.onClientMessage(t.Context(), device, relayRegisterFrame("alpha", "dev_cancel", "Cancel", "android", "1.0", nil))
	const publicID = "dr_owned"
	const request = `{"device_id":"dev_cancel","channel":"alpha","call_id":"` + publicID + `"`
	cancelRequest := json.RawMessage(request + `,"reason":"user_stop"}`)
	seen := make(map[wire.DeviceRelayCallID]bool)
	pendingCall := func() *deviceRelayPending { h.mu.Lock(); defer h.mu.Unlock(); return h.deviceRelayCalls[publicID] }
	startCall := func(ctx context.Context, owner, params string) (<-chan relayTestReply, deviceRelayCallFrame) {
		t.Helper()
		reply := startTestRelayCall(ctx, h, "mgr-1", owner, request+params+`}`)
		frame := readTestRelayFrame[deviceRelayCallFrame](t, device)
		pending := pendingCall()
		if pending == nil || pending.wireID != frame.CallID || frame.Type != deviceRelayFrameCall ||
			frame.Channel != "alpha" || frame.CallID == "" || frame.CallID == publicID || seen[frame.CallID] {
			t.Fatalf("expected a fresh wire ID for %s, got %+v", owner, frame)
		}
		seen[frame.CallID] = true
		return reply, frame
	}
	checkCancel := func(reply <-chan relayTestReply, call deviceRelayCallFrame, reason, code string) {
		t.Helper()
		requireRelayCode(t, receiveTestRelay(t, reply).err, code)
		frame := readTestRelayFrame[deviceRelayCancelFrame](t, device)
		if frame.Type != deviceRelayFrameCancel || frame.Channel != call.Channel || frame.CallID != call.CallID || frame.Reason != reason {
			t.Fatalf("unexpected cancel frame: %+v, want %s for %s", frame, reason, call.CallID)
		}
		if pendingCall() != nil {
			t.Fatalf("call %s still pending after %s", call.CallID, reason)
		}
	}
	denyCancel := func(manager, owner string) {
		t.Helper()
		res, err := h.hubDeviceRelayCancel(manager, owner, cancelRequest)
		if res.Cancelled {
			t.Fatalf("cross-owner cancel (%s, %s) succeeded", manager, owner)
		}
		requireRelayCode(t, err, "permission_denied")
		assertNoRelayFrame(t, device)
	}

	reply, frame := startCall(t.Context(), "ext-owner", "")
	denyCancel("mgr-1", "ext-other")
	denyCancel("mgr-2", "ext-owner")
	if res, err := h.hubDeviceRelayCancel("mgr-1", "ext-owner", cancelRequest); err != nil || !res.Cancelled {
		t.Fatalf("owner cancel: res=%+v err=%v", res, err)
	}
	checkCancel(reply, frame, "user_stop", "cancelled")
	if res, err := h.hubDeviceRelayCancel("mgr-1", "ext-owner", cancelRequest); err != nil || res.Cancelled {
		t.Fatalf("repeat cancel = %+v, err=%v, want cancelled=false", res, err)
	}

	checkReuse := func(owner string, retired deviceRelayCallFrame) {
		t.Helper()
		reply, frame := startCall(t.Context(), owner, "")
		active := pendingCall()
		h.onDeviceRelayResult(device, testRelaySuccess(retired, `{"value":0}`))
		if active == nil || pendingCall() != active || len(active.ch) != 0 || len(reply) != 0 {
			t.Fatalf("late result changed the pending call for %s", owner)
		}
		if owner != "ext-owner" {
			denyCancel("mgr-1", "ext-owner")
		}
		h.onClientMessage(t.Context(), device, testRelaySuccess(frame, `{"value":42}`))
		if got := receiveTestRelay(t, reply); got.err != nil || !got.result.Ok || got.result.CallID != publicID || string(got.result.Result) != `{"value":42}` {
			t.Fatalf("unexpected reply after public ID reuse by %s: %+v", owner, got)
		}
	}
	for _, owner := range []string{"ext-owner", "ext-other"} {
		callCtx, cancel := context.WithCancel(t.Context())
		defer cancel()
		reply, frame = startCall(callCtx, "ext-owner", "")
		cancel()
		checkCancel(reply, frame, "caller_cancelled", "cancelled")
		checkReuse(owner, frame)
		reply, frame = startCall(t.Context(), "ext-owner", `,"timeout_ms":1000`)
		checkCancel(reply, frame, "timeout", "timeout")
		checkReuse(owner, frame)
	}
}

func TestDeviceRelayMatchesPendingResults(t *testing.T) {
	check := func(t relayTestFataler, order []int) {
		device := &client{role: roleFull}
		h := Hub{deviceRelayCalls: make(map[string]*deviceRelayPending, len(order))}
		calls := make([]*deviceRelayPending, len(order))
		for i := range calls {
			calls[i] = &deviceRelayPending{
				wireID: wire.DeviceRelayCallID(fmt.Sprintf("wire-%d", i)),
				client: device, channel: "alpha", ch: make(chan deviceRelayWireResult, 1),
			}
			h.deviceRelayCalls[fmt.Sprintf("public-%d", i)] = calls[i]
		}
		send := func(call *deviceRelayPending, payload string) {
			frame := deviceRelayCallFrame{Channel: call.channel, CallID: call.wireID}
			h.onDeviceRelayResult(device, testRelaySuccess(frame, payload))
		}
		checkWaiting := func(remaining int) {
			if got := len(h.deviceRelayCalls); got != remaining {
				t.Fatalf("pending calls = %d, want %d", got, remaining)
			}
			for _, call := range calls {
				if len(call.ch) != 0 {
					t.Fatalf("unexpected delivery to %s", call.wireID)
				}
			}
		}
		for i, slot := range order {
			if i > 0 {
				send(calls[order[i-1]], `{"duplicate":true}`)
				checkWaiting(len(calls) - i)
			}
			call := calls[slot]
			want := fmt.Sprintf(`{"slot":%d}`, slot)
			send(call, want)
			if got := receiveTestRelay(t, call.ch); !got.OK || string(got.Result) != want || got.internalErr != nil {
				t.Fatalf("result for %s = %+v, want %s", call.wireID, got, want)
			}
			checkWaiting(len(calls) - i - 1)
		}
	}
	t.Run("completed ID", func(t *testing.T) { check(t, []int{0, 1}) })
	t.Run("rapid", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			slots := []int{0, 1, 2, 3, 4, 5}
			n := rapid.IntRange(2, len(slots)).Draw(rt, "pending count")
			check(rt, rapid.Permutation(slots[:n]).Draw(rt, "completion order"))
		})
	})
}

func TestDeviceRelayWireIDs(t *testing.T) {
	h := newTestHub(t)
	device, _ := addTestRelayClient(t, h, "dev_ids", roleFull, false, time.Now())
	h.onDeviceRelayRegister(device, relayRegisterFrame("alpha", "dev_ids", "Device", "android", "1.0", nil))
	rapid.Check(t, func(rt *rapid.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		publicID := wire.DeviceRelayCallID(rapid.StringMatching(`[a-z0-9]{1,20}`).Draw(rt, "public ID"))
		request := fmt.Sprintf(`{"device_id":"dev_ids","channel":"alpha","call_id":%q}`, publicID)
		var retired []wire.DeviceRelayCallID
		for i := range rapid.IntRange(2, 6).Draw(rt, "attempts") {
			owner := fmt.Sprintf("extension-%d", rapid.IntRange(0, 2).Draw(rt, "owner"))
			reply := startTestRelayCall(ctx, h, "mgr", owner, request)
			frame := readTestRelayFrame[deviceRelayCallFrame](rt, device)
			if frame.Type != deviceRelayFrameCall || frame.Channel != "alpha" || frame.CallID == "" || frame.CallID == publicID || slices.Contains(retired, frame.CallID) {
				rt.Fatalf("attempt %d did not get a fresh wire ID", i)
			}
			for range rapid.IntRange(min(1, i), i).Draw(rt, "late result count") {
				old := deviceRelayCallFrame{Channel: frame.Channel, CallID: retired[rapid.IntRange(0, i-1).Draw(rt, "retired attempt")]}
				h.onDeviceRelayResult(device, testRelaySuccess(old, `{"retired":true}`))
			}
			result := fmt.Sprintf(`{"attempt":%d}`, i)
			h.onDeviceRelayResult(device, testRelaySuccess(frame, result))
			if got := receiveTestRelay(rt, reply); got.err != nil || !got.result.Ok || got.result.CallID != publicID || string(got.result.Result) != result {
				rt.Fatalf("attempt %d returned %+v", i, got)
			}
			retired = append(retired, frame.CallID)
		}
	})
}

func TestDeviceRelayConcurrentCloseAndChurnRace(t *testing.T) {
	h, now := newTestHub(t), time.Now().UTC()
	for round := range 12 {
		devID := fmt.Sprintf("dev_race_%02d", round)
		c, done := addTestRelayClient(t, h, devID, roleFull, false, now.Add(time.Duration(round)*time.Millisecond))
		h.onClientMessage(t.Context(), c, relayRegisterFrame("alpha", devID, "Race", "android", "1.0", map[string]any{"r": round}))
		var wg sync.WaitGroup
		callCtx, callCancel := context.WithCancel(t.Context())
		responderStop := make(chan struct{})
		wg.Go(func() {
			for {
				select {
				case raw := <-c.out:
					var frame deviceRelayCallFrame
					if json.Unmarshal(raw, &frame) == nil && frame.Type == deviceRelayFrameCall {
						h.onClientMessage(t.Context(), c, testRelaySuccess(frame, `{"echo":true}`))
					}
				case <-responderStop:
					return
				}
			}
		})
		for i := range 6 {
			callID := fmt.Sprintf("race_%d_%d", round, i)
			wg.Go(func() {
				_, _ = h.hubDeviceRelayCall(callCtx, "mgr", "ext-race", json.RawMessage(fmt.Sprintf(`{"device_id":%q,"channel":"alpha","call_id":%q,"timeout_ms":5000}`, devID, callID)))
			})
		}
		wg.Go(func() { _, _ = h.hubDeviceRelayDevices(json.RawMessage(`{"channel":"alpha"}`)) })
		wg.Go(func() {
			_, _ = h.hubDeviceRelayCancel("mgr", "ext-race", json.RawMessage(fmt.Sprintf(`{"device_id":%q,"channel":"alpha","call_id":"race_%d_0"}`, devID, round)))
		})
		wg.Go(func() { close(done); h.dropClient(c) })
		callCancel()
		close(responderStop)
		waitTestRelayGroup(t, &wg)
	}
	assertRelayCountersEmpty(t, h)
}

func TestDeviceRelayCancelDispatchOrder(t *testing.T) {
	h := newTestHub(t)
	device, _ := addTestRelayClient(t, h, "dev_order", roleFull, false, time.Now().UTC())
	regRelay(h, device, "alpha", "dev_order")
	pending := &deviceRelayPending{wireID: "dr_wire", owner: extwire.BoundDeviceRelayOwner("mgr", "ext", nil), channel: "alpha", deviceID: "dev_order", client: device, ch: make(chan deviceRelayWireResult, 1)}
	h.deviceRelayCalls = map[string]*deviceRelayPending{"dr_public": pending}
	if res, err := h.hubDeviceRelayCancel("mgr", "ext", json.RawMessage(`{"device_id":"dev_order","channel":"alpha","call_id":"dr_public"}`)); err != nil || !res.Cancelled {
		t.Fatalf("withdraw cancel = %+v, err=%v", res, err)
	}
	assertNoRelayFrame(t, device)
	requireRelayCode(t, h.dispatchDeviceRelayCall(t.Context(), "dr_public", pending, deviceRelayCallFrame{Type: deviceRelayFrameCall, Channel: "alpha", CallID: pending.wireID}), "cancelled")
	assertNoRelayFrame(t, device)

	empty := &deviceRelayPending{wireID: "dr_empty", channel: "alpha", deviceID: "dev_order", client: device, ch: make(chan deviceRelayWireResult, 1)}
	empty.gate.Cancel(func() {})
	requireRelayCode(t, h.dispatchDeviceRelayCall(t.Context(), "dr_empty", empty, deviceRelayCallFrame{Type: deviceRelayFrameCall, Channel: "alpha", CallID: empty.wireID}), "cancelled")
	assertNoRelayFrame(t, device)

	reply := startTestRelayCall(t.Context(), h, "mgr", "ext", `{"device_id":"dev_order","channel":"alpha","call_id":"dr_after","timeout_ms":15000}`)
	call := readTestRelayFrame[deviceRelayCallFrame](t, device)
	if _, err := h.hubDeviceRelayCancel("mgr", "ext", json.RawMessage(`{"device_id":"dev_order","channel":"alpha","call_id":"dr_after"}`)); err != nil {
		t.Fatalf("cancel after dispatch: %v", err)
	}
	if cancelFrame := readTestRelayFrame[deviceRelayCancelFrame](t, device); cancelFrame.Type != deviceRelayFrameCancel || cancelFrame.CallID != call.CallID {
		t.Fatalf("cancel frame = %+v, want after call %+v", cancelFrame, call)
	}
	requireRelayCode(t, receiveTestRelay(t, reply).err, "cancelled")
}

func TestDeviceRelayFailBeforeDispatchClosesGate(t *testing.T) {
	cases := []struct {
		name, wantCode string
		trigger        func(h *Hub, c *client, done chan struct{}, devID string)
	}{
		{"unregister", "channel_unavailable", func(h *Hub, c *client, _ chan struct{}, _ string) {
			h.onClientMessage(t.Context(), c, []byte(`{"type":"device_relay_unregister","channel":"alpha"}`))
		}},
		{"unregister_reregister", "channel_unavailable", func(h *Hub, c *client, _ chan struct{}, devID string) {
			h.onClientMessage(t.Context(), c, []byte(`{"type":"device_relay_unregister","channel":"alpha"}`))
			regRelay(h, c, "alpha", devID)
		}},
		{"disconnect", "device_disconnected", func(h *Hub, c *client, done chan struct{}, _ string) { close(done); h.dropClient(c) }},
		{"closed_before_drop", "device_disconnected", func(_ *Hub, _ *client, done chan struct{}, _ string) { close(done) }},
		{"drop_without_close", "device_disconnected", func(h *Hub, c *client, _ chan struct{}, _ string) { h.dropClient(c) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, devID := newTestHub(t), "dev_"+tc.name
			device, done := addTestRelayClient(t, h, devID, roleFull, false, time.Now().UTC())
			regRelay(h, device, "alpha", devID)
			owner := extwire.BoundDeviceRelayOwner("mgr", "ext", nil)
			pending := &deviceRelayPending{wireID: "dr_wire", owner: owner, channel: "alpha", deviceID: wireids.DeviceID(devID), client: device, ch: make(chan deviceRelayWireResult, 1)}
			h.mu.Lock()
			h.deviceRelayCalls, h.deviceRelayByExt, h.deviceRelayByDevice = map[string]*deviceRelayPending{"dr_public": pending}, map[string]int{owner: 1}, map[wireids.DeviceID]int{pending.deviceID: 1}
			h.mu.Unlock()
			tc.trigger(h, device, done, devID)
			requireRelayCode(t, h.dispatchDeviceRelayCall(t.Context(), "dr_public", pending, deviceRelayCallFrame{Type: deviceRelayFrameCall, Channel: "alpha", CallID: pending.wireID}), tc.wantCode)
			assertNoRelayFrame(t, device)
			assertRelayCountersEmpty(t, h)
		})
	}
}

func TestDeviceRelayTeardownOverlapAndContextPriority(t *testing.T) {
	h, now := newTestHub(t), time.Now().UTC()
	for round := range 24 {
		devID, callID := fmt.Sprintf("dev_ov_%02d", round), fmt.Sprintf("ov_%d", round)
		device, _ := addTestRelayClient(t, h, devID, roleFull, false, now.Add(time.Duration(round)*time.Millisecond))
		regRelay(h, device, "alpha", devID)
		req := fmt.Sprintf(`{"device_id":%q,"channel":"alpha","call_id":%q,"timeout_ms":5000}`, devID, callID)
		callCtx, callCancel := context.WithCancel(t.Context())
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Go(func() {
			receiveTestRelay(t, start)
			_, _ = h.hubDeviceRelayCall(callCtx, "mgr", "ext", json.RawMessage(req))
		})
		wg.Go(func() {
			receiveTestRelay(t, start)
			_, _ = h.hubDeviceRelayCancel("mgr", "ext", json.RawMessage(fmt.Sprintf(`{"device_id":%q,"channel":"alpha","call_id":%q}`, devID, callID)))
		})
		wg.Go(func() {
			receiveTestRelay(t, start)
			h.onClientMessage(t.Context(), device, []byte(`{"type":"device_relay_unregister","channel":"alpha"}`))
			h.mu.Lock()
			device.queueProjected([]byte(`{"type":"after_unregister"}`))
			h.mu.Unlock()
		})
		close(start)
		waitTestRelayGroup(t, &wg)
		callCancel()
		sawMarker, sawCall := false, false
		for len(device.out) > 0 {
			var f struct{ Type string }
			if err := json.Unmarshal(<-device.out, &f); err != nil {
				t.Fatalf("decode frame: %v", err)
			}
			if f.Type == "after_unregister" {
				sawMarker = true
			} else if sawMarker {
				t.Fatalf("round %d emitted %s after unregister", round, f.Type)
			} else if f.Type == deviceRelayFrameCall {
				sawCall = true
			} else if f.Type == deviceRelayFrameCancel && !sawCall {
				t.Fatalf("round %d emitted cancel before call", round)
			}
		}
	}
	assertRelayCountersEmpty(t, h)

	device, done := addTestRelayClient(t, h, "dev_ctx", roleFull, false, now)
	regRelay(h, device, "alpha", "dev_ctx")
	cancelledCtx, cancelNow := context.WithCancel(t.Context())
	cancelNow()
	_, err := h.hubDeviceRelayCall(cancelledCtx, "mgr", "ext", json.RawMessage(`{"device_id":"dev_ctx","channel":"alpha","call_id":"dr_pre_ctx"}`))
	requireRelayCode(t, err, "cancelled")
	assertNoRelayFrame(t, device)
	for range 20 {
		for _, code := range []string{"channel_unavailable", "device_disconnected"} {
			pErr := &deviceRelayPending{wireID: "dr_w1", channel: "alpha", deviceID: "dev_ctx", client: device, ch: make(chan deviceRelayWireResult, 1)}
			deliverRelayResult(pErr.ch, deviceRelayWireResult{internalErr: relayErr(code, "teardown")})
			requireRelayCode(t, h.dispatchDeviceRelayCall(cancelledCtx, "dr_e1", pErr, deviceRelayCallFrame{Type: deviceRelayFrameCall, Channel: "alpha", CallID: "dr_w1"}), code)
			deliverRelayResult(pErr.ch, deviceRelayWireResult{internalErr: relayErr(code, "teardown")})
			_, err = h.waitDeviceRelayCall(cancelledCtx, "dr_e1", pErr, 5000, nil)
			requireRelayCode(t, err, code)
		}
		pOK := &deviceRelayPending{wireID: "dr_w2", channel: "alpha", deviceID: "dev_ctx", client: device, ch: make(chan deviceRelayWireResult, 1)}
		pOK.gate.Dispatch(func() bool { return true })
		deliverRelayResult(pOK.ch, deviceRelayWireResult{OK: true, Result: wire.DeviceRelayResult(`{"v":1}`)})
		if got, err := h.waitDeviceRelayCall(cancelledCtx, "dr_ok", pOK, 5000, nil); err != nil || !got.Ok || string(got.Result) != `{"v":1}` {
			t.Fatalf("ready result vs cancelled ctx = %+v, err=%v", got, err)
		}
		assertNoRelayFrame(t, device)
	}
	pCancel := &deviceRelayPending{wireID: "dr_wc", channel: "alpha", deviceID: "dev_ctx", client: device, ch: make(chan deviceRelayWireResult, 1)}
	pCancel.gate.Dispatch(func() bool { return true })
	_, err = h.waitDeviceRelayCall(cancelledCtx, "dr_wc", pCancel, 5000, nil)
	requireRelayCode(t, err, "cancelled")
	if cf := readTestRelayFrame[deviceRelayCancelFrame](t, device); cf.Type != deviceRelayFrameCancel || cf.CallID != "dr_wc" {
		t.Fatalf("unexpected cancel frame: %+v", cf)
	}
	close(done)
	pClosed := &deviceRelayPending{wireID: "dr_wd", channel: "alpha", deviceID: "dev_ctx", client: device, ch: make(chan deviceRelayWireResult, 1)}
	pClosed.gate.Dispatch(func() bool { return true })
	_, _ = h.waitDeviceRelayCall(cancelledCtx, "dr_wd", pClosed, 5000, nil)
	assertNoRelayFrame(t, device)
	assertRelayCountersEmpty(t, h)
}

func TestDeviceRelayAutoCancelOriginBinding(t *testing.T) {
	h, now := newTestHub(t), time.Now().UTC()
	device, _ := addTestRelayClient(t, h, "dev_origin", roleFull, false, now)
	legacy, _ := addTestRelayClient(t, h, "dev_legacy", roleFull, false, now.Add(time.Second))
	h.onClientMessage(t.Context(), device, []byte(`{"type":"device_relay_register","channel":"alpha","protocol_version":1,"device_id":"dev_origin","device_name":"Origin","origin_binding":{"version":1,"required":true}}`))
	regRelay(h, legacy, "alpha", "dev_legacy")
	origin := &wire.DeviceRelayOriginBinding{Version: 1, ManagerID: "mgr", InstallationID: wire.DeviceRelayInstallationID(strings.Repeat("a", 64)), InstallationGeneration: 7, Channel: "alpha", DeviceID: "dev_origin", Operation: extwire.HubDeviceRelayCall, Scope: extwire.ScopeDeviceRelayPrefix + "alpha", IssuedAt: now, ExpiresAt: now.Add(extwire.DeviceRelayOriginTTL)}
	check := func(target *client, deviceID string, callOrigin *wire.DeviceRelayOriginBinding, cancelCtx, bound bool) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		timeout, reason, code := `"timeout_ms":1000`, "timeout", "timeout"
		if cancelCtx {
			timeout, reason, code = `"timeout_ms":15000`, "caller_cancelled", "cancelled"
		}
		reply := make(chan relayTestReply, 1)
		go func() {
			res, err := h.hubDeviceRelayCallOrigin(ctx, "mgr", "ext-origin", json.RawMessage(`{"device_id":"`+deviceID+`","channel":"alpha",`+timeout+`}`), callOrigin)
			reply <- relayTestReply{res, err}
		}()
		call := readTestRelayFrame[deviceRelayCallFrame](t, target)
		if (call.OriginBinding != nil) != bound {
			t.Fatalf("call binding = %v, want bound=%v", call.OriginBinding, bound)
		}
		if cancelCtx {
			cancel()
		}
		requireRelayCode(t, receiveTestRelay(t, reply).err, code)
		frame := readTestRelayFrame[deviceRelayCancelFrame](t, target)
		if frame.Type != deviceRelayFrameCancel || frame.CallID != call.CallID || frame.Reason != reason || (frame.OriginBinding != nil) != bound {
			t.Fatalf("cancel frame = %+v, want reason=%s bound=%v", frame, reason, bound)
		}
		if bound && (frame.OriginBinding.Operation != extwire.HubDeviceRelayCancel || frame.OriginBinding.InstallationID != origin.InstallationID || frame.OriginBinding.InstallationGeneration != origin.InstallationGeneration || frame.OriginBinding.ExpiresAt.Sub(frame.OriginBinding.IssuedAt) != extwire.DeviceRelayCancelOriginTTL) {
			t.Fatalf("auto cancel origin = %+v", frame.OriginBinding)
		}
		cancel()
	}
	for _, cancelCtx := range []bool{true, false} {
		check(device, "dev_origin", origin, cancelCtx, true)
		check(legacy, "dev_legacy", nil, cancelCtx, false)
	}
}
