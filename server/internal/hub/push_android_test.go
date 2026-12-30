//go:build !hub_shard || hub_push

package hub

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hub/push"
	"github.com/nwverse/persona/server/internal/pushcrypto"
	"github.com/nwverse/persona/server/internal/relayproto"
)

func testAndroidPushKey(t *testing.T) (*ecdh.PrivateKey, string) {
	t.Helper()
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return priv, base64.StdEncoding.EncodeToString(priv.PublicKey().Bytes())
}

func TestValidUnifiedPushEndpointRejectsSSRF(t *testing.T) {
	valid := []string{
		"https://ntfy.sh/up_topic_12345",
		"https://push.example.com:8443/UP?token=abc",
		"https://93.184.216.34/up",
	}
	for _, u := range valid {
		if !push.ValidUnifiedPushEndpoint(u) {
			t.Errorf("ValidUnifiedPushEndpoint(%q) = false, want true", u)
		}
	}
	invalid := []string{
		"",
		"http://ntfy.sh/up_topic",
		"https://localhost/up",
		"https://sub.localhost/up",
		"https://127.0.0.1/up",
		"https://[::1]/up",
		"https://10.0.0.1/up",
		"https://192.168.1.10/up",
		"https://169.254.169.254/latest/meta-data/",
		"https://100.64.0.1/up",
		"https://user:pass@ntfy.sh/up",
		"https://ntfy.sh/up#frag",
		`https://ntfy.sh/up\evil`,
	}
	for _, u := range invalid {
		if push.ValidUnifiedPushEndpoint(u) {
			t.Errorf("ValidUnifiedPushEndpoint(%q) = true, want false", u)
		}
	}
}

func TestAndroidFCMRelayEndToEndAndRenewal(t *testing.T) {
	priv, pubB64 := testAndroidPushKey(t)
	fcmToken := "fcm_android_token_0123456789abcdef_XYZ"

	var (
		mu         sync.Mutex
		regReqs    []relayproto.RegisterRequest
		pushReqs   []relayproto.PushRequest
		pushAuths  []string
		pushStatus atomic.Int32
	)
	pushStatus.Store(http.StatusOK)

	relaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/relay/v1/register":
			var req relayproto.RegisterRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			mu.Lock()
			regReqs = append(regReqs, req)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"grant": "renewed-fcm-grant"})
		case "/relay/v1/push":
			var req relayproto.PushRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			auth := r.Header.Get("Authorization")
			mu.Lock()
			pushReqs = append(pushReqs, req)
			pushAuths = append(pushAuths, auth)
			mu.Unlock()
			st := int(pushStatus.Load())
			if st == http.StatusUnauthorized && auth == "Bearer initial-fcm-grant" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"bad grant"}`))
				return
			}
			if st == http.StatusGone {
				w.WriteHeader(http.StatusGone)
				_, _ = w.Write([]byte(`{"reason":"UNREGISTERED"}`))
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer relaySrv.Close()

	h := newTestHub(t)
	h.push.retryWaits = nil
	mux := h.routes()

	body, _ := json.Marshal(map[string]any{
		"device_id":    "android-pixel",
		"name":         "Pixel",
		"kind":         "android",
		"push_service": relayproto.ServiceFCM,
		"push_token":   fcmToken,
		"topic":        "com.example.persona",
		"relay_url":    relaySrv.URL + "/relay",
		"relay_grant":  "initial-fcm-grant",
		"push_key":     pubB64,
		"features":     []string{"withdraw"},
	})
	code, out := call(t, mux, "POST", "/api/v1/devices", h.cfg.Token, string(body))
	if code != http.StatusOK {
		t.Fatalf("register android fcm: %d %v", code, out)
	}
	route, _ := out["push"].(map[string]any)
	if route["route"] != "relay" {
		t.Fatalf("expected relay route, got %v", route)
	}
	if !h.pushReady() {
		t.Fatalf("expected pushReady=true for registered Android FCM device")
	}

	// Send alert; relay returns 401 on initial grant, hub renews grant for FCM and retries.
	pushStatus.Store(http.StatusUnauthorized)
	h.push.send(map[string]any{
		"aps": map[string]any{"alert": map[string]any{"title": "Needs approval", "body": "Run tests"}},
	}, "card-1", nil)
	h.push.sends.Wait()

	mu.Lock()
	if len(regReqs) != 1 || regReqs[0].Service != relayproto.ServiceFCM || regReqs[0].FCMToken != fcmToken || regReqs[0].Topic != "com.example.persona" {
		t.Fatalf("unexpected renewal register request: %+v", regReqs)
	}
	if len(pushReqs) != 2 || pushAuths[0] != "Bearer initial-fcm-grant" || pushAuths[1] != "Bearer renewed-fcm-grant" {
		t.Fatalf("unexpected push auth sequence: %+v", pushAuths)
	}
	sealedB64 := pushReqs[1].Sealed
	mu.Unlock()

	sealed, err := base64.StdEncoding.DecodeString(sealedB64)
	if err != nil {
		t.Fatalf("decode sealed: %v", err)
	}
	plain, err := pushcrypto.Open(priv, sealed)
	if err != nil {
		t.Fatalf("open HPKE payload: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(plain, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if _, ok := payload["iat"]; !ok {
		t.Fatalf("missing iat in decrypted payload: %v", payload)
	}

	// 410 UNREGISTERED forgets the device.
	pushStatus.Store(http.StatusGone)
	h.push.send(map[string]any{
		"aps": map[string]any{"alert": map[string]any{"title": "Again", "body": "Gone"}},
	}, "card-2", nil)
	h.push.sends.Wait()

	if _, exists := h.push.device("android-pixel"); exists {
		t.Fatalf("expected android-pixel to be forgotten after 410 UNREGISTERED")
	}
}

func TestAndroidUnifiedPushDirectSealedAndGone(t *testing.T) {
	priv, pubB64 := testAndroidPushKey(t)

	var (
		mu       sync.Mutex
		bodies   [][]byte
		headers  []http.Header
		attempts atomic.Int32
		mode     atomic.Int32 // 0=503 then 201, 1=404 gone
	)
	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, raw)
		headers = append(headers, r.Header.Clone())
		mu.Unlock()
		n := attempts.Add(1)
		if mode.Load() == 1 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	defer upSrv.Close()

	h := newTestHub(t)
	h.push.allowLoopbackUnifiedPush = true
	h.push.unifiedPush = upSrv.Client()
	h.push.retryWaits = []time.Duration{0}
	mux := h.routes()

	body, _ := json.Marshal(map[string]any{
		"device_id":     "android-graphene",
		"name":          "GrapheneOS",
		"kind":          "android",
		"push_service":  relayproto.ServiceUnifiedPush,
		"push_endpoint": upSrv.URL + "/up/abc123",
		"push_key":      pubB64,
		"features":      []string{"withdraw"},
	})
	code, out := call(t, mux, "POST", "/api/v1/devices", h.cfg.Token, string(body))
	if code != http.StatusOK {
		t.Fatalf("register unifiedpush: %d %v", code, out)
	}
	route, _ := out["push"].(map[string]any)
	if route["route"] != "direct" {
		t.Fatalf("expected direct route for unifiedpush, got %v", route)
	}
	if !h.pushReady() {
		t.Fatalf("expected pushReady=true for UnifiedPush device")
	}

	h.push.send(map[string]any{
		"aps":            map[string]any{"alert": map[string]any{"title": "Question", "body": "Ship it?"}},
		"interaction_id": "ix-42",
	}, "ix-42", nil)
	h.push.sends.Wait()

	mu.Lock()
	if len(bodies) != 2 {
		t.Fatalf("expected 2 attempts (503 retry then 201), got %d", len(bodies))
	}
	hdr := headers[1]
	sealed := bodies[1]
	mu.Unlock()

	if hdr.Get("Content-Type") != "application/octet-stream" || hdr.Get("Urgency") != "high" || hdr.Get("TTL") != "86400" || hdr.Get("Topic") == "" {
		t.Fatalf("unexpected UnifiedPush headers: %v", hdr)
	}
	plain, err := pushcrypto.Open(priv, sealed)
	if err != nil {
		t.Fatalf("open UnifiedPush HPKE bytes: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(plain, &payload); err != nil {
		t.Fatalf("unmarshal UnifiedPush payload: %v", err)
	}
	if payload["interaction_id"] != "ix-42" {
		t.Fatalf("unexpected payload: %v", payload)
	}

	// Private network mode blocks external UnifiedPush route.
	h.push.privateOnly = true
	if r, ok := h.push.routeOfID("android-graphene"); !ok || r.Route != "none" {
		t.Fatalf("expected route none in privateOnly mode, got %+v ok=%v", r, ok)
	}
	h.push.privateOnly = false

	// 404 forgets the UnifiedPush registration.
	mode.Store(1)
	h.push.send(map[string]any{
		"aps": map[string]any{"alert": map[string]any{"title": "Gone", "body": "Bye"}},
	}, "ix-43", nil)
	h.push.sends.Wait()

	if _, exists := h.push.device("android-graphene"); exists {
		t.Fatalf("expected android-graphene to be forgotten after 404")
	}
}
