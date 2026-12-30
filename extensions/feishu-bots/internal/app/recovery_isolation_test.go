package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/meeting"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

// TestRecoveryIsolationOneLockedBot: when one bot was re-entered under a new
// key and another stays locked, startup recovery must resume the usable bot's
// pending flows and leave the locked (even expired) record untouched.
func TestRecoveryIsolationOneLockedBot(t *testing.T) {
	dir := t.TempDir()
	keyA := testRegHexKey
	keyB := "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	krA, _ := store.NewKeyRing(keyA)
	krB, _ := store.NewKeyRing(keyB)

	// b2 and its expired flows were sealed under the old key A.
	stA, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := stA.SetKeyRing(krA); err != nil {
		t.Fatal(err)
	}
	if _, err := stA.UpsertBot(store.BotConfig{ID: "b2", Name: "B2", AppID: "cli_b2", AppSecret: "old-secret-b2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := stA.SaveRegistration(store.PendingRegistration{
		BotID: "b2", Region: "feishu", DeviceCode: "old-reg-device", AppSecret: "old-reg-secret",
		Status: store.RegStatusPending, ExpiresAt: time.Now().Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := stA.SaveCalendarAuth(store.PendingCalendarAuth{
		BotID: "b2", DeviceCode: "old-cal-device", Status: store.CalAuthStatusPending,
	}); err != nil {
		t.Fatal(err)
	}

	// b1 was re-entered and its flows are sealed under the new key B.
	stB, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	_ = stB.SetKeyRing(krB) // b2 fails, but the keyring is still attached.
	if _, err := stB.UpsertBot(store.BotConfig{ID: "b1", Name: "B1", AppID: "cli_b1", AppSecret: "new-secret-b1"}); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Hour)
	if _, err := stB.SaveRegistration(store.PendingRegistration{
		BotID: "b1", Region: "feishu", DeviceCode: "new-reg-device", AppSecret: "new-reg-secret",
		Status: store.RegStatusPending, ExpiresAt: future,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := stB.SaveCalendarAuth(store.PendingCalendarAuth{
		BotID: "b1", DeviceCode: "new-cal-device", Status: store.CalAuthStatusPending, ExpiresAt: future,
	}); err != nil {
		t.Fatal(err)
	}

	// Reopen and attach the current hub key B, as after a restart.
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKeyRing(krB); err == nil {
		t.Fatal("expected b2 quarantine error")
	}
	// Recovery passes the full bot list; the meeting manager skips locked
	// records itself (covered in meeting recovery tests).
	if len(st.ListBots()) != 2 {
		t.Fatalf("expected full bot list to be passed, got %d", len(st.ListBots()))
	}
	b2RegBefore := readRegistrationCipher(t, dir, "b2")

	localAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "authorization_pending"})
	}))
	defer localAPI.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc := New("0.0.0", nil).
		WithRegistrar(feishu.NewRegistrar().WithHost(localAPI.URL)).
		WithUserOAuth(feishu.NewUserOAuthClient().WithHosts(localAPI.URL, localAPI.URL)).
		WithFeishuClientFactory(func(appID, appSecret, domain string) *feishu.Client {
			return feishu.NewClient(appID, appSecret, domain).WithBaseURL(localAPI.URL)
		})
	svc.store = st
	svc.meeting = meeting.NewManager(st, nil, nil)
	svc.ctx = ctx

	// This is the same unlock entry Re-check key uses after a partial unlock.
	svc.afterKeyRingLoaded(st)

	if _, ok := svc.regPollers["b1"]; !ok {
		t.Fatal("usable b1 registration poller should resume")
	}
	if _, ok := svc.regPollers["b2"]; ok {
		t.Fatal("locked b2 registration must not start a poller")
	}
	if _, ok := svc.calAuthPollers["b1"]; !ok {
		t.Fatal("usable b1 calendar auth poller should resume")
	}
	if _, ok := svc.calAuthPollers["b2"]; ok {
		t.Fatal("locked b2 calendar auth must not start a poller")
	}

	if got := readRegistrationCipher(t, dir, "b2"); got != b2RegBefore {
		t.Fatalf("locked expired b2 registration was rewritten: before=%q after=%q", b2RegBefore, got)
	}
	raw, err := os.ReadFile(dir + "/state.json")
	if err != nil {
		t.Fatal(err)
	}
	var state struct {
		Registrations map[string]struct {
			DeviceCode string `json:"device_code"`
		} `json:"pending_registrations"`
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	if state.Registrations["b2"].DeviceCode == "" || state.Registrations["b2"].DeviceCode == "old-reg-device" {
		t.Fatalf("b2 ciphertext must stay sealed on disk: %+v", state.Registrations["b2"])
	}
}

func readRegistrationCipher(t *testing.T, dir, botID string) string {
	t.Helper()
	raw, err := os.ReadFile(dir + "/state.json")
	if err != nil {
		t.Fatal(err)
	}
	var state struct {
		Registrations map[string]struct {
			DeviceCode string `json:"device_code"`
		} `json:"pending_registrations"`
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	return state.Registrations[botID].DeviceCode
}
