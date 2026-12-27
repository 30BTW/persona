package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestTokenRedactedInErrorsStatusViewsAndLogs(t *testing.T) {
	const haTok = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.hasupersecrettokenbody123456.signaturepart1234567890"
	const hubTok = "pext_supersecrethubtoken987654321"

	haSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, `{"message":"proxy rejected Authorization: Bearer `+haTok+`"}`)
	}))
	defer haSrv.Close()

	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, "hub failure with header Bearer "+hubTok)
	}))
	defer hubSrv.Close()

	var logMu sync.Mutex
	var logs []string
	a := newApp(func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	})
	a.configure(Config{URL: haSrv.URL}, haTok)
	a.hub = newHubAPI(hubSrv.URL, hubTok, []string{"notify"})

	// 1. HA REST error, connector status, and rendered error view must never contain haTok.
	_, err := a.home(context.Background(), 0)
	if err == nil {
		t.Fatal("expected HA error")
	}
	if strings.Contains(err.Error(), haTok) || strings.Contains(err.Error(), "hasupersecret") {
		t.Fatalf("HA error leaked token: %v", err)
	}
	st := a.status()
	if errStr, _ := st["error"].(string); strings.Contains(errStr, haTok) || strings.Contains(errStr, "hasupersecret") {
		t.Fatalf("connector status leaked token: %q", errStr)
	}
	v, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{UIVersion: 6}})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	rawView, _ := json.Marshal(v)
	if strings.Contains(string(rawView), haTok) || strings.Contains(string(rawView), "hasupersecret") {
		t.Fatalf("rendered view leaked HA token: %s", rawView)
	}

	// 2. Hub HTTP error must never leak hubTok.
	if err := a.hub.notify(context.Background(), notice{Title: "test"}); err == nil {
		t.Fatal("expected hub error")
	} else if strings.Contains(err.Error(), hubTok) || strings.Contains(err.Error(), "supersecrethub") {
		t.Fatalf("hub error leaked token: %v", err)
	}

	// 3. Logger wrapper must redact both HA and Hub tokens.
	a.logf("failed request with %s and %s", haTok, hubTok)
	logMu.Lock()
	joinedLogs := strings.Join(logs, "\n")
	logMu.Unlock()
	if strings.Contains(joinedLogs, haTok) || strings.Contains(joinedLogs, hubTok) ||
		strings.Contains(joinedLogs, "hasupersecret") || strings.Contains(joinedLogs, "supersecrethub") {
		t.Fatalf("logf leaked token: %s", joinedLogs)
	}
}

func TestSensitiveEntityAttributesRedacted(t *testing.T) {
	const camSecret = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	const apiSecret = "secret_api_key_value_999999"

	f := newFakeHA(t)
	f.mu.Lock()
	f.state["camera.porch"] = State{
		EntityID: "camera.porch",
		State:    "idle",
		Attributes: map[string]any{
			"friendly_name": "门廊摄像头",
			"access_token":  camSecret,
			"api_key":       apiSecret,
			"motion":        "off",
		},
		LastChanged: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}
	f.areas = `[["living","客厅",["camera.porch"]]]`
	f.mu.Unlock()

	a := newTestApp(t, f, Config{})
	out, err := a.toolEntity(context.Background(), "camera.porch")
	if err != nil {
		t.Fatalf("toolEntity: %v", err)
	}
	if strings.Contains(out, camSecret) || strings.Contains(out, apiSecret) || strings.Contains(out, "access_token") {
		t.Fatalf("toolEntity leaked sensitive attributes:\n%s", out)
	}
	if !strings.Contains(out, "motion") {
		t.Fatalf("toolEntity dropped normal attribute:\n%s", out)
	}

	v, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		UIVersion: 6,
		State:     ext.EncodeState(pageState{Entity: "camera.porch", Attrs: true}),
	}})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	rawView, _ := json.Marshal(v)
	if strings.Contains(string(rawView), camSecret) || strings.Contains(string(rawView), apiSecret) || strings.Contains(string(rawView), "access_token") {
		t.Fatalf("entityPage leaked sensitive attributes: %s", rawView)
	}
}

func TestBaseURLRejectsEmbeddedCredentials(t *testing.T) {
	for _, raw := range []string{
		"http://admin:secret@ha.example:8123",
		"https://token@ha.example:8123",
	} {
		if got, err := baseURL(raw); err == nil {
			t.Fatalf("baseURL(%q) = %q, want error rejecting embedded userinfo", raw, got)
		}
	}
}

type countingBody struct {
	io.ReadCloser
	n *atomic.Int64
}

func (c *countingBody) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	c.n.Add(int64(n))
	return n, err
}

type countingTransport struct {
	base http.RoundTripper
	n    *atomic.Int64
}

func (t *countingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil || resp == nil || resp.Body == nil {
		return resp, err
	}
	resp.Body = &countingBody{ReadCloser: resp.Body, n: t.n}
	return resp, nil
}

func TestCameraRejectsDecodeBombAndSpoofedSVG(t *testing.T) {
	// 1. Valid 8200x4 PNG exceeds wire.ImageSideMost (8192) — shrinkTo must reject via DecodeConfig without decoding.
	wide := image.NewRGBA(image.Rect(0, 0, wire.ImageSideMost+8, 4))
	var widePNG bytes.Buffer
	if err := png.Encode(&widePNG, wide); err != nil {
		t.Fatal(err)
	}

	// 2. Spoofed SVG delivered with Content-Type: image/svg+xml.
	svgBody := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)

	// 3. Oversized (>8 MiB) stream: Snapshot must cap wire reads at snapshotMax rather than buffering 32 MiB.
	f := newFakeHA(t)
	f.mu.Lock()
	f.state["camera.bomb"] = State{EntityID: "camera.bomb", State: "idle", Attributes: map[string]any{"friendly_name": "Bomb"}}
	f.state["camera.svg"] = State{EntityID: "camera.svg", State: "idle", Attributes: map[string]any{"friendly_name": "SVG"}}
	f.state["camera.huge"] = State{EntityID: "camera.huge", State: "idle", Attributes: map[string]any{"friendly_name": "Huge"}}
	f.areas = `[["living","Living",["camera.bomb","camera.svg","camera.huge"]]]`
	f.mu.Unlock()
	f.more = func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/api/camera_proxy/camera.bomb":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(widePNG.Bytes())
			return true
		case "/api/camera_proxy/camera.svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			_, _ = w.Write(svgBody)
			return true
		case "/api/camera_proxy/camera.huge":
			w.Header().Set("Content-Type", "image/jpeg")
			chunk := make([]byte, 64<<10)
			for range 200 { // 12.8 MiB (> snapshotMax 8 MiB, < maxHAResponse 32 MiB)
				if _, err := w.Write(chunk); err != nil {
					break
				}
			}
			return true
		}
		return false
	}

	a := newTestApp(t, f, Config{})
	var clientBytesRead atomic.Int64
	a.mu.Lock()
	a.dataDir = t.TempDir()
	baseRT := a.ha.http.Transport
	if baseRT == nil {
		baseRT = http.DefaultTransport
	}
	a.ha.http.Transport = &countingTransport{base: baseRT, n: &clientBytesRead}
	a.mu.Unlock()

	// SVG must be rejected by both toolCamera and cameraImage.
	if _, err := a.toolCamera(context.Background(), "camera.svg"); err == nil {
		t.Fatal("toolCamera accepted SVG payload")
	}
	if _, err := a.image(context.Background(), &ext.ImageRequest{
		UIImageParams: wire.UIImageParams{Contribution: pageUI, Ref: cameraRefPrefix + "1:camera.svg"},
	}); err == nil {
		t.Fatal("cameraImage accepted SVG payload")
	}

	// Pixel-dimension bomb (> ImageSideMost) must be rejected by both toolCamera and cameraImage.
	if _, err := a.toolCamera(context.Background(), "camera.bomb"); err == nil {
		t.Fatal("toolCamera accepted image exceeding ImageSideMost")
	}
	if _, err := a.image(context.Background(), &ext.ImageRequest{
		UIImageParams: wire.UIImageParams{Contribution: pageUI, Ref: cameraRefPrefix + "1:camera.bomb"},
	}); err == nil {
		t.Fatal("cameraImage accepted image exceeding ImageSideMost")
	}

	// Oversized stream must hit the 8 MiB snapshotMax wire cap instead of reading all 12.8 MiB.
	clientBytesRead.Store(0)
	if _, err := a.toolCamera(context.Background(), "camera.huge"); err == nil {
		t.Fatal("toolCamera accepted >8 MiB response")
	} else if !strings.Contains(err.Error(), "8 MB") {
		t.Fatalf("expected 8 MB wire limit error, got: %v", err)
	}
	if got := clientBytesRead.Load(); got != snapshotMax+1 {
		t.Fatalf("client read %d bytes from camera stream, want exact wire limit %d", got, snapshotMax+1)
	}
}

func TestTapStripsFloorAndLabelID(t *testing.T) {
	f := newFakeHA(t)
	a := newTestApp(t, f, Config{})
	if _, err := a.tap(context.Background(), "light.living", "svc", `turn_off|{"floor_id":"ground","label_id":"all_lights","transition":1}`, nil); err != nil {
		t.Fatalf("tap: %v", err)
	}
	got := f.lastCall()
	if strings.Contains(got, "floor_id") || strings.Contains(got, "label_id") {
		t.Fatalf("tap forwarded floor_id/label_id to Home Assistant: %s", got)
	}
	if !strings.Contains(got, "transition") {
		t.Fatalf("tap stripped legitimate service parameter: %s", got)
	}
}

func TestHiddenAreasEnforcedAcrossToolsAndActions(t *testing.T) {
	f := newFakeHA(t)
	f.mu.Lock()
	f.state["automation.secret_auto"] = State{
		EntityID: "automation.secret_auto",
		State:    "on",
		Attributes: map[string]any{
			"friendly_name": "秘密自动化",
			"id":            "sec_auto_1",
		},
	}
	f.state["sensor.secret_stat"] = State{
		EntityID:   "sensor.secret_stat",
		State:      "10",
		Attributes: map[string]any{"friendly_name": "秘密传感器"},
	}
	f.areas = `[["living","客厅",["light.living"]],["away","别处",["light.other_home","automation.secret_auto","sensor.secret_stat"]]]`
	f.mu.Unlock()
	f.more = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/api/config/automation/config/sec_auto_1" {
			_, _ = io.WriteString(w, `{"id":"sec_auto_1","alias":"秘密自动化","triggers":[],"actions":[]}`)
			return true
		}
		return false
	}

	a := newTestApp(t, f, Config{HiddenAreas: []string{"别处"}})
	if _, err := a.home(context.Background(), 0); err != nil {
		t.Fatal(err)
	}

	// 1. automation_config must reject hidden automation by entity_id AND by config id.
	if _, err := a.toolAutomationConfig(context.Background(), "automation.secret_auto"); err == nil {
		t.Fatal("toolAutomationConfig leaked hidden automation by entity_id")
	}
	if _, err := a.toolAutomationConfig(context.Background(), "sec_auto_1"); err == nil {
		t.Fatal("toolAutomationConfig leaked hidden automation by config id")
	}

	// 2. homeassistant_run must reject hidden automation.
	if _, err := connector(t, a, "actions.describe", map[string]any{
		"contribution": id, "name": runAction,
		"args": map[string]any{"entity_id": "automation.secret_auto", "op": "trigger"},
	}); err == nil {
		t.Fatal("homeassistant_run allowed hidden automation")
	}

	// 3. homeassistant_call must reject hidden entity.
	if _, err := connector(t, a, "actions.describe", map[string]any{
		"contribution": id, "name": callAction,
		"args": map[string]any{"entity_id": "light.other_home", "service": "turn_off"},
	}); err == nil {
		t.Fatal("homeassistant_call allowed hidden entity")
	}

	// 4. homeassistant_statistics must reject whitespace-padded hidden entity in array form.
	if _, err := connector(t, a, "tools.call", map[string]any{
		"contribution": id, "name": id + "_statistics",
		"args": map[string]any{"entity_id": []string{" sensor.secret_stat "}},
	}); err == nil {
		t.Fatal("homeassistant_statistics allowed whitespace-padded hidden entity")
	}
}

func TestActionIdempotencyAndPinCanonicalization(t *testing.T) {
	f := newFakeHA(t)
	a := newTestApp(t, f, Config{})
	a.mu.Lock()
	a.dataDir = t.TempDir()
	a.mu.Unlock()
	a.watch.load(a.dataDir)

	// 1. Retrying actions.do with the same request_id after watch add must succeed idempotently.
	addArgs := map[string]any{"op": "add", "entity_id": "binary_sensor.front_door", "to": "on"}
	first, err := connector(t, a, "actions.do", map[string]any{
		"contribution": id, "name": watchAction, "args": addArgs, "request_id": "watch-add-1",
	})
	if err != nil {
		t.Fatalf("first watch add: %v", err)
	}
	retry, err := connector(t, a, "actions.do", map[string]any{
		"contribution": id, "name": watchAction, "args": addArgs, "request_id": "watch-add-1",
	})
	if err != nil {
		t.Fatalf("idempotent retry of watch add failed: %v", err)
	}
	if first["text"] != retry["text"] {
		t.Fatalf("retry result mismatch: first=%q retry=%q", first["text"], retry["text"])
	}

	// 1b. Retrying actions.do with the same request_id after watch remove must also succeed idempotently.
	rules := a.watch.rules()
	if len(rules) != 1 {
		t.Fatalf("expected 1 watch rule, got %d", len(rules))
	}
	rmArgs := map[string]any{"op": "remove", "id": rules[0].ID}
	rmFirst, err := connector(t, a, "actions.do", map[string]any{
		"contribution": id, "name": watchAction, "args": rmArgs, "request_id": "watch-rm-1",
	})
	if err != nil {
		t.Fatalf("first watch remove: %v", err)
	}
	rmRetry, err := connector(t, a, "actions.do", map[string]any{
		"contribution": id, "name": watchAction, "args": rmArgs, "request_id": "watch-rm-1",
	})
	if err != nil {
		t.Fatalf("idempotent retry of watch remove failed: %v", err)
	}
	if rmFirst["text"] != rmRetry["text"] {
		t.Fatalf("remove retry mismatch: first=%q retry=%q", rmFirst["text"], rmRetry["text"])
	}

	// 2. Reusing the same request_id for a different action/args must fail with conflict.
	if _, err := connector(t, a, "actions.do", map[string]any{
		"contribution": id, "name": callAction,
		"args": map[string]any{"entity_id": "light.living", "service": "turn_off"}, "request_id": "watch-add-1",
	}); err == nil {
		t.Fatal("reusing request_id for a different action succeeded instead of rejecting conflict")
	}

	// 3. Confirmation pin check must NOT be bypassed by JSON key order or whitespace differences.
	pinMu.Lock()
	clear(pins)
	pinMu.Unlock()
	h, _, _ := a.client()
	if _, err := a.home(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.reg = &Registry{
		Entities: map[string]RegEntity{"light.living": {EntityID: "light.living"}},
		Devices:  map[string]RegDevice{},
		ByDevice: map[string][]string{},
	}
	h.regAt = time.Now()
	h.mu.Unlock()

	// Describe with compact JSON key order A.
	descRaw := []byte(`{"contribution":"homeassistant","name":"homeassistant_call","args":{"area":"客厅","domain":"light","service":"turn_off"}}`)
	if _, err := a.connector(context.Background(), "actions.describe", descRaw); err != nil {
		t.Fatalf("describe: %v", err)
	}

	// Mutate cached area entities (a second light appears in 客厅).
	h.mu.Lock()
	h.states = append(h.states, State{EntityID: "light.extra", State: "on", Attributes: map[string]any{"friendly_name": "新灯"}})
	for i := range h.areas {
		if h.areas[i].ID == "living" {
			h.areas[i].Entities = append(h.areas[i].Entities, "light.extra")
		}
	}
	h.mu.Unlock()

	// Call actions.do with differently formatted/ordered JSON keys: MUST trigger pin conflict!
	doRaw := []byte(`{"contribution":"homeassistant","name":"homeassistant_call","request_id":"pin-reformat","args":{ "service": "turn_off", "domain": "light", "area": "客厅" }}`)
	if _, err := a.connector(context.Background(), "actions.do", doRaw); err == nil {
		t.Fatal("reformatted JSON keys bypassed confirmation pin check after area entities changed")
	}
}

func TestStrictJSONDecodingToolsAndActions(t *testing.T) {
	f := newFakeHA(t)
	a := newTestApp(t, f, Config{})

	cases := []struct {
		name    string
		method  string
		raw     string
		wantSub string
	}{
		{
			name:    "envelope duplicate key",
			method:  "tools.call",
			raw:     `{"contribution":"homeassistant","name":"homeassistant_overview","name":"homeassistant_watches"}`,
			wantSub: "invalid JSON",
		},
		{
			name:    "overview unknown field",
			method:  "tools.call",
			raw:     `{"contribution":"homeassistant","name":"homeassistant_overview","args":{"unknown":1}}`,
			wantSub: "参数不对",
		},
		{
			name:    "logbook array entity_id",
			method:  "tools.call",
			raw:     `{"contribution":"homeassistant","name":"homeassistant_logbook","args":{"entity_id":["light.living"]}}`,
			wantSub: "参数不对",
		},
		{
			name:    "camera array entity_id",
			method:  "tools.call",
			raw:     `{"contribution":"homeassistant","name":"homeassistant_camera_snapshot","args":{"entity_id":["camera.porch"]}}`,
			wantSub: "参数不对",
		},
		{
			name:    "statistics wrong tool field hours",
			method:  "tools.call",
			raw:     `{"contribution":"homeassistant","name":"homeassistant_statistics","args":{"entity_id":"sensor.living_temp","hours":5}}`,
			wantSub: "参数不对",
		},
		{
			name:    "call unknown field",
			method:  "actions.describe",
			raw:     `{"contribution":"homeassistant","name":"homeassistant_call","args":{"entity_id":"light.living","service":"turn_on","extra":true}}`,
			wantSub: "参数要有",
		},
		{
			name:    "call case-insensitive duplicate key",
			method:  "actions.describe",
			raw:     `{"contribution":"homeassistant","name":"homeassistant_call","args":{"entity_id":"light.living","service":"turn_on","Service":"turn_off"}}`,
			wantSub: "参数要有",
		},
		{
			name:    "watch typo for instead of for_seconds",
			method:  "actions.describe",
			raw:     `{"contribution":"homeassistant","name":"homeassistant_watch","args":{"op":"add","entity_id":"binary_sensor.door","to":"on","for":60}}`,
			wantSub: "参数要有",
		},
		{
			name:    "run duplicate op key",
			method:  "actions.describe",
			raw:     `{"contribution":"homeassistant","name":"homeassistant_run","args":{"entity_id":"script.a","op":"run","op":"stop"}}`,
			wantSub: "invalid JSON",
		},
		{
			name:    "run case-insensitive shadowed op key",
			method:  "actions.describe",
			raw:     `{"contribution":"homeassistant","name":"homeassistant_run","args":{"entity_id":"script.a","op":"run","OP":"stop"}}`,
			wantSub: "参数要有",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := a.connector(context.Background(), tc.method, json.RawMessage(tc.raw))
			if err == nil {
				t.Fatalf("%s: expected strict JSON rejection, got nil error", tc.name)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("%s: err = %q, want substring %q", tc.name, err.Error(), tc.wantSub)
			}
		})
	}

	// Forward compatibility: unknown top-level envelope field must still be tolerated.
	if _, err := a.connector(context.Background(), "status", json.RawMessage(`{"contribution":"homeassistant","future_hub_field":{"ok":true}}`)); err != nil {
		t.Fatalf("envelope rejected unknown forward-compatible field: %v", err)
	}
}

func TestViewBoundariesShortcutChoicesScenePinsAndDuplicateRemoteTitles(t *testing.T) {
	f := newFakeHA(t)
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	// 1. 55 switchable lights (> wire.MultiChoicesMost == 50) must still pass CheckView on shortcutPage.
	f.mu.Lock()
	f.state = map[string]State{}
	var livingEnts []string
	for i := range 55 {
		eid := fmt.Sprintf("light.lamp_%02d", i)
		f.state[eid] = State{
			EntityID:    eid,
			State:       "on",
			Attributes:  map[string]any{"friendly_name": fmt.Sprintf("客厅灯 %02d", i)},
			LastChanged: at,
		}
		livingEnts = append(livingEnts, eid)
	}

	// 2. IR remote with two extra buttons sharing the same last word ("温度") and one matching "开机".
	btnOn := "button.ac_turn_on"
	btnOff := "button.ac_turn_off"
	btnDup1 := "button.ac_cool_temp"
	btnDup2 := "button.ac_heat_temp"
	f.state[btnOn] = State{EntityID: btnOn, State: "unknown", Attributes: map[string]any{"friendly_name": "客厅空调 开机"}, LastChanged: at}
	f.state[btnOff] = State{EntityID: btnOff, State: "unknown", Attributes: map[string]any{"friendly_name": "客厅空调 关机"}, LastChanged: at}
	f.state[btnDup1] = State{EntityID: btnDup1, State: "unknown", Attributes: map[string]any{"friendly_name": "客厅空调 制冷 温度"}, LastChanged: at}
	f.state[btnDup2] = State{EntityID: btnDup2, State: "unknown", Attributes: map[string]any{"friendly_name": "客厅空调 制热 温度"}, LastChanged: at}
	livingEnts = append(livingEnts, btnOn, btnOff, btnDup1, btnDup2)

	areasRaw, _ := json.Marshal([][]any{{"living", "客厅", livingEnts}})
	f.areas = string(areasRaw)
	f.mu.Unlock()

	reg := &Registry{
		Entities: map[string]RegEntity{
			btnOn:   {EntityID: btnOn, DeviceID: "dev_ac"},
			btnOff:  {EntityID: btnOff, DeviceID: "dev_ac"},
			btnDup1: {EntityID: btnDup1, DeviceID: "dev_ac"},
			btnDup2: {EntityID: btnDup2, DeviceID: "dev_ac"},
		},
		Devices:  map[string]RegDevice{"dev_ac": {ID: "dev_ac", Name: "客厅空调"}},
		ByDevice: map[string][]string{"dev_ac": {btnOn, btnOff, btnDup1, btnDup2}},
	}

	a := newTestApp(t, f, Config{})
	h, _, _ := a.client()
	h.mu.Lock()
	h.reg, h.regAt = reg, time.Now()
	h.mu.Unlock()

	// Shortcut form with 55 devices must pass wire.CheckView.
	scView, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		UIVersion: 6,
		State:     ext.EncodeState(pageState{SC: "persona_test1"}),
	}})
	if err != nil {
		t.Fatalf("shortcut render: %v", err)
	}
	if err := wire.CheckView(scView); err != nil {
		t.Fatalf("shortcutPage with 55 devices failed wire.CheckView: %v", err)
	}

	// Room/Home page with duplicate remote button titles must pass wire.CheckView.
	roomView, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		UIVersion: 6,
		State:     ext.EncodeState(pageState{Area: "living"}),
	}})
	if err != nil {
		t.Fatalf("room render: %v", err)
	}
	if err := wire.CheckView(roomView); err != nil {
		t.Fatalf("roomPage with duplicate remote button words failed wire.CheckView: %v", err)
	}

	// 3. Large home with 3D scene (80 device pins) on UI version 11 must pass wire.CheckView (<= 300 items).
	dir := t.TempDir()
	usdz := buildMinimalUSDZ(t)
	if err := os.WriteFile(filepath.Join(dir, homeUSDZFile), usdz, 0o600); err != nil {
		t.Fatal(err)
	}
	var devs []fixDevice
	f.mu.Lock()
	var areas2 [][]any
	for i := range 55 {
		aid := fmt.Sprintf("room_%02d", i)
		aname := fmt.Sprintf("房间 %02d", i)
		light := fmt.Sprintf("light.r%02d", i)
		offSw := fmt.Sprintf("switch.off_%02d", i)
		f.state[light] = State{EntityID: light, State: "on", Attributes: map[string]any{"friendly_name": aname + "灯", "brightness": 128.0}, LastChanged: at}
		f.state[offSw] = State{EntityID: offSw, State: "unavailable", Attributes: map[string]any{"friendly_name": aname + "离线开关"}, LastChanged: at}
		areas2 = append(areas2, []any{aid, aname, []string{light, offSw}})
		devs = append(devs, fixDevice{Entity: light, At: []float64{float64(i%10) * 0.4, float64(i/10) * 0.4}})
	}
	for i := range 55 {
		aid := fmt.Sprintf("quiet_%02d", i)
		aname := fmt.Sprintf("储物 %02d", i)
		lk := fmt.Sprintf("lock.q_%02d", i)
		f.state[lk] = State{EntityID: lk, State: "locked", Attributes: map[string]any{"friendly_name": aname + "锁"}, LastChanged: at}
		areas2 = append(areas2, []any{aid, aname, []string{lk}})
		if len(devs) < 85 {
			devs = append(devs, fixDevice{Entity: lk, At: []float64{float64(i%10)*0.4 + 0.1, float64(i/10)*0.4 + 0.1}})
		}
	}
	for i := range 20 {
		sc := fmt.Sprintf("scene.s_%02d", i)
		f.state[sc] = State{EntityID: sc, State: "2026-01-02T00:00:00Z", Attributes: map[string]any{"friendly_name": fmt.Sprintf("场景 %02d", i)}, LastChanged: at}
	}
	for i := range 15 {
		al := fmt.Sprintf("binary_sensor.leak_%02d", i)
		f.state[al] = State{EntityID: al, State: "on", Attributes: map[string]any{"friendly_name": fmt.Sprintf("漏水 %02d", i), "device_class": "moisture"}, LastChanged: at}
	}
	areas2Raw, _ := json.Marshal(areas2)
	f.areas = string(areas2Raw)
	f.mu.Unlock()

	fixRaw, _ := json.Marshal(sceneFix{Devices: devs})
	if err := os.WriteFile(filepath.Join(dir, sceneFixFile), fixRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	a2 := newTestApp(t, f, Config{})
	a2.mu.Lock()
	a2.dataDir = dir
	a2.mu.Unlock()

	v11, err := a2.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		UIVersion: 11,
		State:     ext.EncodeState(pageState{Lost: true, Rooms: true}),
	}})
	if err != nil {
		t.Fatalf("v11 render: %v", err)
	}
	if err := wire.CheckView(v11); err != nil {
		t.Fatalf("large home with 3D scene pins on UI v11 failed wire.CheckView: %v", err)
	}
}

func buildMinimalUSDZ(t *testing.T) []byte {
	t.Helper()
	usda := `#usda 1.0
(
    metersPerUnit = 1
)
def Xform "Root" {
    def Xform "Wall1" (
        customData = {
            string Category = "Wall"
        }
    ) {
        def Mesh "Wall1Mesh" {
            point3f[] points = [(-2, 0, -0.05), (2, 0, -0.05), (2, 2.4, 0.05), (-2, 2.4, 0.05)]
        }
    }
    def Xform "Floor1" (
        customData = {
            string Category = "Floor"
        }
    ) {
        def Mesh "Floor1Mesh" {
            point3f[] points = [(-2, 0, -2), (2, 0, -2), (2, 0, 2), (-2, 0, 2)]
        }
    }
}
`
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("room.usda")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(usda)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
