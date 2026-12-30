package relay

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func testFCMRSAKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate ephemeral RSA key: %v", err)
	}
	return k
}

func TestFCMConfigConfigured(t *testing.T) {
	if (FCMConfig{}).Configured() {
		t.Fatal("empty config should not be configured")
	}
	if !(FCMConfig{ServiceAccountPath: "/tmp/sa.json"}).Configured() {
		t.Fatal("non-empty path should be configured")
	}
}

func TestFCMSendDataMessageAndTokenCache(t *testing.T) {
	var tokenCalls atomic.Int32
	var gotPath, gotAuth string
	var gotBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			n := tokenCalls.Add(1)
			if r.FormValue("grant_type") != fcmJWTGrantType || r.FormValue("assertion") == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "tok-" + string(rune('0'+n)),
				"expires_in":   3600,
			})
		case "/v1/projects/demo-proj/messages:send":
			gotPath = r.URL.Path
			gotAuth = r.Header.Get("Authorization")
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"name":"projects/demo-proj/messages/1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client, err := NewFCMWithKey("demo-proj", "fcm@demo.iam.gserviceaccount.com", testFCMRSAKey(t), srv.URL, srv.URL+"/token")
	if err != nil {
		t.Fatal(err)
	}
	req := FCMRequest{
		Token:       "fcm_device_token_0123456789abcdef",
		Priority:    "high",
		CollapseKey: "abc123",
		Data:        map[string]string{"e": "c2VhbGVk"},
	}
	res, err := client.Send(context.Background(), req)
	if err != nil || res.Status != http.StatusOK || res.Gone() {
		t.Fatalf("first send: res=%+v err=%v", res, err)
	}
	if gotPath != "/v1/projects/demo-proj/messages:send" || gotAuth != "Bearer tok-1" {
		t.Fatalf("unexpected path=%q auth=%q", gotPath, gotAuth)
	}
	msg, _ := gotBody["message"].(map[string]any)
	android, _ := msg["android"].(map[string]any)
	data, _ := msg["data"].(map[string]any)
	if msg["notification"] != nil {
		t.Fatalf("FCM push must be data-only, got notification=%v", msg["notification"])
	}
	if android["priority"] != "high" || android["collapse_key"] != "abc123" || data["e"] != "c2VhbGVk" {
		t.Fatalf("unexpected payload: %+v", gotBody)
	}

	if _, err := client.Send(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if tokenCalls.Load() != 1 {
		t.Fatalf("expected cached token reuse (1 exchange), got %d", tokenCalls.Load())
	}
}

func TestFCMSendUnregisteredAnd401Refresh(t *testing.T) {
	var tokenCalls atomic.Int32
	var sendCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			n := tokenCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "tok-" + string(rune('0'+n)),
				"expires_in":   3600,
			})
		default:
			if sendCalls.Add(1) == 1 {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"status":"UNAUTHENTICATED","message":"expired"}}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"status":"NOT_FOUND","message":"Requested entity was not found.","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"UNREGISTERED"}]}}`))
		}
	}))
	defer srv.Close()

	client, err := NewFCMWithKey("demo-proj", "fcm@demo.iam.gserviceaccount.com", testFCMRSAKey(t), srv.URL, srv.URL+"/token")
	if err != nil {
		t.Fatal(err)
	}
	res, err := client.Send(context.Background(), FCMRequest{
		Token:    "fcm_device_token_0123456789abcdef",
		Priority: "normal",
		Data:     map[string]string{"e": "c2VhbGVk"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if tokenCalls.Load() != 2 || sendCalls.Load() != 2 {
		t.Fatalf("expected 401 token refresh retry, got tokenCalls=%d sendCalls=%d", tokenCalls.Load(), sendCalls.Load())
	}
	if !res.Gone() || res.ErrorCode != "UNREGISTERED" {
		t.Fatalf("expected UNREGISTERED Gone result, got %+v", res)
	}
}

func TestNewFCMFromServiceAccountFileAndInvalidToken(t *testing.T) {
	key := testFCMRSAKey(t)
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	saPath := filepath.Join(t.TempDir(), "sa.json")
	raw, _ := json.Marshal(map[string]any{
		"project_id":   "from-file",
		"client_email": "sender@from-file.iam.gserviceaccount.com",
		"private_key":  pemText,
		"token_uri":    "https://oauth2.example/token",
	})
	if err := os.WriteFile(saPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	client, err := NewFCM(FCMConfig{ServiceAccountPath: saPath})
	if err != nil {
		t.Fatal(err)
	}
	client.now = func() time.Time { return time.Unix(1_700_000_000, 0) }
	if _, err := client.Send(context.Background(), FCMRequest{Token: "bad token with spaces"}); !errors.Is(err, ErrInvalidFCMToken) {
		t.Fatalf("expected ErrInvalidFCMToken, got %v", err)
	}
}
