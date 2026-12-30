package push

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/pushcrypto"
	"github.com/nwverse/persona/server/internal/relayproto"
)

func TestValidUnifiedPushEndpointRejectsSSRF(t *testing.T) {
	valid := []string{
		"https://ntfy.sh/up_topic_12345",
		"https://push.example.com:8443/UP?token=abc",
		"https://93.184.216.34/up",
	}
	for _, u := range valid {
		if !ValidUnifiedPushEndpoint(u) {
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
		if ValidUnifiedPushEndpoint(u) {
			t.Errorf("ValidUnifiedPushEndpoint(%q) = true, want false", u)
		}
	}
}

func TestNormalizeDevicePushAndRoutes(t *testing.T) {
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubB64 := base64.StdEncoding.EncodeToString(priv.PublicKey().Bytes())

	// Valid FCM device routes through relay.
	fcmDev := db.Device{
		DeviceID:    "android-pixel",
		Name:        "Pixel",
		Kind:        "android",
		PushService: "FCM",
		PushToken:   "fcm_token_example_0123456789abcdef",
		RelayURL:    "https://relay.example/relay/",
		RelayGrant:  "grant-1",
		PushKey:     pubB64,
		APNSToken:   "should-be-cleared",
	}
	NormalizeDevicePush(&fcmDev, false, func(string, ...any) {})
	if fcmDev.PushService != relayproto.ServiceFCM || fcmDev.APNSToken != "" || fcmDev.RelayURL != "https://relay.example/relay" {
		t.Fatalf("unexpected normalized FCM device: %+v", fcmDev)
	}
	route, active := RouteFor(fcmDev, false, true, false)
	if !active || route.Route != RouteRelay {
		t.Fatalf("FCM route = %+v active=%v, want relay/true", route, active)
	}

	// Valid UnifiedPush device routes direct unless privateOnly is set.
	upDev := db.Device{
		DeviceID:     "android-graphene",
		Name:         "GrapheneOS",
		Kind:         "android",
		PushService:  relayproto.ServiceUnifiedPush,
		PushEndpoint: "https://ntfy.sh/up_topic_12345",
		PushKey:      pubB64,
	}
	NormalizeDevicePush(&upDev, false, func(string, ...any) {})
	route, active = RouteFor(upDev, false, false, false)
	if !active || route.Route != RouteDirect {
		t.Fatalf("UnifiedPush route = %+v active=%v, want direct/true", route, active)
	}
	route, active = RouteFor(upDev, false, false, true)
	if active || route.Route != RouteNone {
		t.Fatalf("UnifiedPush in privateOnly = %+v active=%v, want none/false", route, active)
	}

	// SSRF endpoint is stripped during normalization.
	badUP := db.Device{
		DeviceID:     "bad-up",
		PushService:  relayproto.ServiceUnifiedPush,
		PushEndpoint: "https://127.0.0.1/internal",
		PushKey:      pubB64,
	}
	NormalizeDevicePush(&badUP, false, func(string, ...any) {})
	if badUP.PushEndpoint != "" {
		t.Fatalf("expected loopback endpoint stripped, got %q", badUP.PushEndpoint)
	}
}

func TestPostUnifiedPushOnceHeadersAndStatuses(t *testing.T) {
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := pushcrypto.Seal(priv.PublicKey(), []byte(`{"aps":{"alert":{"title":"Hi","body":"Sealed"}},"iat":1760000000}`))
	if err != nil {
		t.Fatal(err)
	}

	var gotBody []byte
	var gotHeader http.Header
	statusToReturn := http.StatusCreated
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		gotHeader = r.Header.Clone()
		if statusToReturn == http.StatusMovedPermanently {
			w.Header().Set("Location", "https://other.example/redirect")
		}
		w.WriteHeader(statusToReturn)
	}))
	defer srv.Close()

	// 201 Created delivers raw HPKE ciphertext with WebPush headers.
	gone, status, err := PostUnifiedPushOnce(srv.Client(), srv.URL+"/up", "alert", "10", RelayCollapseID("card-1"), sealed)
	if err != nil || gone || status != http.StatusCreated {
		t.Fatalf("201 send: gone=%v status=%d err=%v", gone, status, err)
	}
	if gotHeader.Get("Content-Type") != "application/octet-stream" ||
		gotHeader.Get("Urgency") != "high" ||
		gotHeader.Get("TTL") != "86400" ||
		gotHeader.Get("Topic") != RelayCollapseID("card-1") {
		t.Fatalf("unexpected headers: %v", gotHeader)
	}
	plain, err := pushcrypto.Open(priv, gotBody)
	if err != nil || len(plain) == 0 {
		t.Fatalf("failed to open posted HPKE payload: %v", err)
	}

	// Background push uses normal urgency and 3600 TTL.
	_, _, err = PostUnifiedPushOnce(srv.Client(), srv.URL+"/up", "background", "10", "", sealed)
	if err != nil || gotHeader.Get("Urgency") != "normal" || gotHeader.Get("TTL") != "3600" {
		t.Fatalf("unexpected background headers: %v err=%v", gotHeader, err)
	}

	// 404 and 410 report gone=true.
	for _, code := range []int{http.StatusNotFound, http.StatusGone} {
		statusToReturn = code
		gone, status, err = PostUnifiedPushOnce(srv.Client(), srv.URL+"/up", "alert", "10", "", sealed)
		if err != nil || !gone || status != code {
			t.Fatalf("status %d: gone=%v status=%d err=%v", code, gone, status, err)
		}
	}

	// 503 returns retryable error with status 503.
	statusToReturn = http.StatusServiceUnavailable
	gone, status, err = PostUnifiedPushOnce(srv.Client(), srv.URL+"/up", "alert", "10", "", sealed)
	if err == nil || gone || status != http.StatusServiceUnavailable {
		t.Fatalf("503: gone=%v status=%d err=%v", gone, status, err)
	}

	// Production SSRF client refuses dialing loopback.
	_, _, err = PostUnifiedPushOnce(NewUnifiedPushClient(), srv.URL+"/up", "alert", "10", "", sealed)
	if err == nil {
		t.Fatalf("expected SSRF client to refuse dialing loopback %s", srv.URL)
	}
}
