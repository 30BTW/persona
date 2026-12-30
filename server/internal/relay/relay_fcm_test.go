package relay

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/fcm"
	"github.com/nwverse/persona/server/internal/pushcrypto"
	"github.com/nwverse/persona/server/internal/relayproto"
)

type fakeFCM struct {
	mu   sync.Mutex
	got  []fcm.Request
	resp fcm.Result
	err  error
}

func (f *fakeFCM) Send(_ context.Context, r fcm.Request) (fcm.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, r)
	if f.err != nil {
		return fcm.Result{}, f.err
	}
	if f.resp.Status == 0 {
		return fcm.Result{Status: http.StatusOK}, nil
	}
	return f.resp, nil
}

const fcmDevToken = "fcm_token_example_0123456789abcdef_ABCDEFGHIJKLMNOPQRSTUVWXYZ"

func testSealedPayload(t *testing.T, plain string) string {
	t.Helper()
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := pushcrypto.Seal(priv.PublicKey(), []byte(plain))
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(sealed)
}

func TestHealthReportsFCMCapability(t *testing.T) {
	s, _, h := newTest(t)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/relay/v1/health", nil))
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["fcm"] != false {
		t.Fatalf("health before SetFCM: fcm=%v, want false", out["fcm"])
	}

	s.SetFCM(&fakeFCM{})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/relay/v1/health", nil))
	out = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["fcm"] != true {
		t.Fatalf("health after SetFCM: fcm=%v, want true", out["fcm"])
	}
}

func TestFCMRegisterAndPushFlow(t *testing.T) {
	s, apnsFake, h := newTest(t)
	fcmFake := &fakeFCM{}
	s.SetFCM(fcmFake)

	// Register an FCM token under an allowed topic.
	code, out := call(h, "/relay/v1/register", "", map[string]any{
		"service":   relayproto.ServiceFCM,
		"fcm_token": fcmDevToken,
		"topic":     topic,
	})
	if code != http.StatusOK {
		t.Fatalf("register fcm: %d %v", code, out)
	}
	grantStr, _ := out["grant"].(string)
	if grantStr == "" {
		t.Fatalf("missing grant: %v", out)
	}

	// Send an alert push: high priority, data-only with ciphertext in "e".
	sealed := testSealedPayload(t, `{"aps":{"alert":{"title":"Test","body":"Secret"}},"iat":1700000000}`)
	code, out = call(h, "/relay/v1/push", grantStr, map[string]any{
		"type":        "alert",
		"priority":    "10",
		"collapse_id": "abcdef0123456789",
		"sealed":      sealed,
	})
	if code != http.StatusOK || out["ok"] != true {
		t.Fatalf("push fcm alert: %d %v", code, out)
	}

	// Send a background push: normal priority.
	code, out = call(h, "/relay/v1/push", grantStr, map[string]any{
		"type":     "background",
		"priority": "10", // background must always be downgraded to normal
		"sealed":   sealed,
	})
	if code != http.StatusOK || out["ok"] != true {
		t.Fatalf("push fcm background: %d %v", code, out)
	}

	if len(apnsFake.got) != 0 {
		t.Fatalf("expected 0 APNs calls, got %d", len(apnsFake.got))
	}
	if len(fcmFake.got) != 2 {
		t.Fatalf("expected 2 FCM calls, got %d", len(fcmFake.got))
	}
	if fcmFake.got[0].Token != fcmDevToken || fcmFake.got[0].Priority != "high" ||
		fcmFake.got[0].CollapseKey != "abcdef0123456789" || fcmFake.got[0].Data["e"] != sealed {
		t.Fatalf("unexpected alert FCM request: %+v", fcmFake.got[0])
	}
	if fcmFake.got[1].Priority != "normal" || fcmFake.got[1].Data["e"] != sealed {
		t.Fatalf("unexpected background FCM request: %+v", fcmFake.got[1])
	}
}

func TestFCMValidationAndErrorMapping(t *testing.T) {
	s, _, h := newTest(t)

	// Invalid FCM token rejected.
	code, _ := call(h, "/relay/v1/register", "", map[string]any{
		"service":   "fcm",
		"fcm_token": "short",
		"topic":     topic,
	})
	if code != http.StatusBadRequest {
		t.Fatalf("short token: got %d, want 400", code)
	}

	// Unserved topic and .voip suffix rejected for FCM.
	for _, badTopic := range []string{"other.app", topic + relayproto.VoIPTopicSuffix} {
		code, _ = call(h, "/relay/v1/register", "", map[string]any{
			"service":   "fcm",
			"fcm_token": fcmDevToken,
			"topic":     badTopic,
		})
		if code != http.StatusForbidden {
			t.Fatalf("topic %q: got %d, want 403", badTopic, code)
		}
	}

	// Register succeeds even when FCM sender is not configured yet, but push returns 503.
	code, out := call(h, "/relay/v1/register", "", map[string]any{
		"service":   "fcm",
		"fcm_token": fcmDevToken,
		"topic":     topic,
	})
	if code != http.StatusOK {
		t.Fatalf("register without fcm sender: %d %v", code, out)
	}
	grantStr := out["grant"].(string)
	sealed := testSealedPayload(t, `{"iat":1700000000}`)

	code, _ = call(h, "/relay/v1/push", grantStr, map[string]any{
		"type":   "alert",
		"sealed": sealed,
	})
	if code != http.StatusServiceUnavailable {
		t.Fatalf("push without fcm sender: got %d, want 503", code)
	}

	// LiveActivity and VoIP push types are rejected for FCM grants.
	fcmFake := &fakeFCM{}
	s.SetFCM(fcmFake)
	for _, badType := range []string{"liveactivity", "voip"} {
		code, _ = call(h, "/relay/v1/push", grantStr, map[string]any{
			"type":   badType,
			"sealed": sealed,
		})
		if code != http.StatusBadRequest {
			t.Fatalf("fcm push type %q: got %d, want 400", badType, code)
		}
	}

	// UNREGISTERED maps to 410 Gone.
	fcmFake.resp = fcm.Result{Status: http.StatusNotFound, ErrorCode: "UNREGISTERED"}
	code, out = call(h, "/relay/v1/push", grantStr, map[string]any{
		"type":   "alert",
		"sealed": sealed,
	})
	if code != http.StatusGone || out["reason"] != "UNREGISTERED" {
		t.Fatalf("UNREGISTERED: got %d %v, want 410", code, out)
	}

	// Upstream 503 maps to 502 Bad Gateway.
	fcmFake.resp = fcm.Result{Status: http.StatusServiceUnavailable, ErrorCode: "UNAVAILABLE"}
	code, _ = call(h, "/relay/v1/push", grantStr, map[string]any{
		"type":   "alert",
		"sealed": sealed,
	})
	if code != http.StatusBadGateway {
		t.Fatalf("upstream 503: got %d, want 502", code)
	}
}
