package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/meeting"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestResumeDoesNotCancelInFlightRegistrationPoll: a recovery pass must skip
// a bot whose registration poller is already running instead of replacing it,
// so a one-time device-code ticket returned mid-poll is not lost.
func TestResumeDoesNotCancelInFlightRegistrationPoll(t *testing.T) {
	dir := t.TempDir()
	st, _ := store.Open(dir)
	kr, _ := store.NewKeyRing(testRegHexKey)
	if err := st.SetKeyRing(kr); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertBot(store.BotConfig{ID: "b1", Name: "B1", Enabled: true, AppID: "cli_b1", AppSecret: "sec_b1"}); err != nil {
		t.Fatal(err)
	}

	var (
		pollHits int
		mu       sync.Mutex
		entered  = make(chan struct{})
		release  = make(chan struct{})
	)
	once := sync.Once{}
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("action") == "poll" {
			mu.Lock()
			pollHits++
			close(entered)
			mu.Unlock()
			<-release
			_ = json.NewEncoder(w).Encode(map[string]any{
				"client_id":     "cli_new",
				"client_secret": "one_time_secret",
				"user_info":     map[string]any{"open_id": "ou_1", "tenant_brand": "feishu"},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"device_code":               "dev-code",
			"user_code":                 "USER",
			"verification_uri_complete": "https://example.invalid/device",
			"expires_in":                600,
			"interval":                  1,
		})
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc := New("0.0.0", nil).
		WithRegistrar(feishu.NewRegistrar().WithHost(srv.URL)).
		WithFeishuClientFactory(func(appID, appSecret, domain string) *feishu.Client {
			return feishu.NewClient(appID, appSecret, domain).WithBaseURL(srv.URL)
		})
	svc.store = st
	svc.meeting = meeting.NewManager(st, nil, nil)
	svc.ctx = ctx

	if _, err := svc.StartRegistration(ctx, RegisterStartOpts{BotID: "b1"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("poll did not start")
	}

	svc.mu.Lock()
	handleBefore := svc.regPollers["b1"]
	svc.mu.Unlock()
	svc.resumePendingRegistrations()
	svc.mu.Lock()
	handleAfter := svc.regPollers["b1"]
	svc.mu.Unlock()
	if handleBefore == nil || handleAfter != handleBefore {
		t.Fatal("resume replaced the running poller")
	}

	once.Do(func() { close(release) })
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if b, ok := st.GetBot("b1"); ok && b.AppSecret == "one_time_secret" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	bot, ok := st.GetBot("b1")
	if !ok || bot.AppSecret != "one_time_secret" {
		t.Fatalf("one-time credential was not saved: %+v", bot)
	}
	mu.Lock()
	hits := pollHits
	mu.Unlock()
	if hits != 1 {
		t.Fatalf("poll requests=%d, want 1 (no replacement poller)", hits)
	}
}

// TestResumeDoesNotCancelInFlightCalendarPoll mirrors the registration case
// for calendar OAuth tokens.
func TestResumeDoesNotCancelInFlightCalendarPoll(t *testing.T) {
	dir := t.TempDir()
	st, _ := store.Open(dir)
	kr, _ := store.NewKeyRing(testRegHexKey)
	if err := st.SetKeyRing(kr); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertBot(store.BotConfig{ID: "b1", Name: "B1", Enabled: true, AppID: "cli_b1", AppSecret: "sec_b1"}); err != nil {
		t.Fatal(err)
	}

	var (
		pollHits int
		mu       sync.Mutex
		entered  = make(chan struct{})
		release  = make(chan struct{})
	)
	once := sync.Once{}
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case feishu.DeviceAuthPath:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_code":               "cal-dev",
				"user_code":                 "CAL",
				"verification_uri_complete": "https://example.invalid/cal",
				"expires_in":                600,
				"interval":                  1,
			})
		case feishu.UserOAuthTokenPath:
			mu.Lock()
			pollHits++
			close(entered)
			mu.Unlock()
			<-release
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "access_token": "cal-access", "refresh_token": "cal-refresh",
				"expires_in": 7200, "refresh_expires_in": 2592000,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc := New("0.0.0", nil).
		WithUserOAuth(feishu.NewUserOAuthClient().WithHosts(srv.URL, srv.URL)).
		WithFeishuClientFactory(func(appID, appSecret, domain string) *feishu.Client {
			return feishu.NewClient(appID, appSecret, domain).WithBaseURL(srv.URL)
		})
	svc.store = st
	svc.meeting = meeting.NewManager(st, nil, nil)
	svc.ctx = ctx

	if _, err := svc.StartCalendarAuth(ctx, "b1"); err != nil {
		t.Fatalf("start calendar auth: %v", err)
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("calendar poll did not start")
	}

	svc.mu.Lock()
	handleBefore := svc.calAuthPollers["b1"]
	svc.mu.Unlock()
	svc.resumePendingCalendarAuths()
	svc.mu.Lock()
	handleAfter := svc.calAuthPollers["b1"]
	svc.mu.Unlock()
	if handleBefore == nil || handleAfter != handleBefore {
		t.Fatal("resume replaced the running calendar poller")
	}

	once.Do(func() { close(release) })
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if b, ok := st.GetBot("b1"); ok && b.Meeting.CalendarUserToken == "cal-access" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	bot, _ := st.GetBot("b1")
	if bot.Meeting.CalendarUserToken != "cal-access" {
		t.Fatalf("calendar token was not saved: %+v", bot.Meeting)
	}
	mu.Lock()
	hits := pollHits
	mu.Unlock()
	if hits != 1 {
		t.Fatalf("calendar poll requests=%d, want 1", hits)
	}
}

// TestSaveHandlersOnlyTriggerRecoveryOnSecretEntry: renaming/prompt saves must
// not restart recovery; submitting a new secret may unlock the bot and does.
func TestSaveHandlersOnlyTriggerRecoveryOnSecretEntry(t *testing.T) {
	dir := t.TempDir()
	st, _ := store.Open(dir)
	kr, _ := store.NewKeyRing(testRegHexKey)
	if err := st.SetKeyRing(kr); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertBot(store.BotConfig{ID: "b1", Name: "B1", Enabled: true, AppID: "cli_b1", AppSecret: "sec_b1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveRegistration(store.PendingRegistration{
		BotID: "b1", DeviceCode: "dev", AppSecret: "reg", Status: store.RegStatusPending,
		IntervalSec: 60,
	}); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc := New("0.0.0", nil).
		WithRegistrar(feishu.NewRegistrar().WithHost(srv.URL)).
		WithFeishuClientFactory(func(appID, appSecret, domain string) *feishu.Client {
			return feishu.NewClient(appID, appSecret, domain).WithBaseURL(srv.URL)
		})
	svc.store = st
	svc.meeting = meeting.NewManager(st, nil, nil)
	svc.ctx = ctx

	req := func(values map[string]string) *ext.UIRequest {
		return &ext.UIRequest{UIParams: wire.UIParams{Values: values}}
	}
	if _, err := svc.handleSaveBot(ctx, req(map[string]string{"bot_id": "b1", "name": "Renamed"}), pageState{Tab: tabBot, BotID: "b1"}); err != nil {
		t.Fatal(err)
	}
	svc.mu.Lock()
	_, regPolling := svc.regPollers["b1"]
	svc.mu.Unlock()
	if regPolling {
		t.Fatal("ordinary save must not trigger recovery pollers")
	}

	if _, err := svc.handleSaveBot(ctx, req(map[string]string{"bot_id": "b1", "app_secret": "new_secret"}), pageState{Tab: tabBot, BotID: "b1"}); err != nil {
		t.Fatal(err)
	}
	svc.mu.Lock()
	_, regPolling = svc.regPollers["b1"]
	svc.mu.Unlock()
	if !regPolling {
		t.Fatal("secret save should trigger recovery for the unlocked bot")
	}
}

// TestSaveBotCalendarTokenTriggersRecovery: the bot form also accepts a
// calendar token; unlocking via that token must resume recovery too.
func TestSaveBotCalendarTokenTriggersRecovery(t *testing.T) {
	dir := t.TempDir()
	st, _ := store.Open(dir)
	kr, _ := store.NewKeyRing(testRegHexKey)
	if err := st.SetKeyRing(kr); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertBot(store.BotConfig{ID: "b2", Name: "B2", Enabled: true, AppID: "cli_b2", AppSecret: "sec_b2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveRegistration(store.PendingRegistration{
		BotID: "b2", DeviceCode: "dev2", AppSecret: "reg2", Status: store.RegStatusPending, IntervalSec: 60,
	}); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc := New("0.0.0", nil).
		WithRegistrar(feishu.NewRegistrar().WithHost(srv.URL)).
		WithFeishuClientFactory(func(appID, appSecret, domain string) *feishu.Client {
			return feishu.NewClient(appID, appSecret, domain).WithBaseURL(srv.URL)
		})
	svc.store = st
	svc.meeting = meeting.NewManager(st, nil, nil)
	svc.ctx = ctx

	req := &ext.UIRequest{UIParams: wire.UIParams{Values: map[string]string{
		"bot_id": "b2", "meeting_calendar_user_token": "cal-token",
	}}}
	if _, err := svc.handleSaveBot(ctx, req, pageState{Tab: tabBot, BotID: "b2"}); err != nil {
		t.Fatal(err)
	}
	svc.mu.Lock()
	_, polling := svc.regPollers["b2"]
	svc.mu.Unlock()
	if !polling {
		t.Fatal("calendar-token save should trigger recovery for b2")
	}
}
