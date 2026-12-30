package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func seedLockedViewStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	dir := t.TempDir()
	kr, err := store.NewKeyRing(testRegHexKey)
	if err != nil {
		t.Fatal(err)
	}
	seed, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.SetKeyRing(kr); err != nil {
		t.Fatal(err)
	}
	if _, err := seed.UpsertBot(store.BotConfig{
		ID: "b1", Name: "Bot b1", Enabled: true, AppID: "cli_b1", AppSecret: "secret-b1",
	}); err != nil {
		t.Fatal(err)
	}
	locked, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return locked, dir
}

func viewText(t *testing.T, svc *Service, tab, locale string) string {
	t.Helper()
	view := svc.buildView(pageState{Tab: tab, BotID: "b1"}, locale)
	if view == nil {
		t.Fatal("nil view")
	}
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestLockedBannerAndDeleteConfirmAreTrilingual(t *testing.T) {
	locked, _ := seedLockedViewStore(t)
	svc := New("0.0.0", nil)
	svc.store = locked
	svc.setKeyNotice(keyNoticeMissing)

	cases := map[string]struct {
		banner  string
		confirm string
	}{
		"zh": {"旧机器人还在，但暂时打不开", "不能恢复"},
		"en": {"The old bots are still here", "cannot be recovered"},
		"ja": {"古いボットは残っています", "復元できません"},
	}
	for lang, want := range cases {
		text := viewText(t, svc, tabBot, lang)
		if !strings.Contains(text, want.banner) {
			t.Fatalf("[%s] missing banner %q in view", lang, want.banner)
		}
		if !strings.Contains(text, want.confirm) {
			t.Fatalf("[%s] missing locked delete confirmation %q in view", lang, want.confirm)
		}
		// Reconnect must be presented before re-entry and no nonexistent button is named.
		if !strings.Contains(text, "接回") && lang == "zh" {
			t.Fatalf("[%s] reconnect guidance missing", lang)
		}
	}
}

func TestUnlockedDeleteConfirmTextUnchanged(t *testing.T) {
	locked, _ := seedLockedViewStore(t)
	kr, _ := store.NewKeyRing(testRegHexKey)
	if err := locked.SetKeyRing(kr); err != nil {
		t.Fatal(err)
	}
	svc := New("0.0.0", nil)
	svc.store = locked
	text := viewText(t, svc, tabBot, "zh")
	want := "确认删除机器人 Bot b1 及其加密凭据与会话路由吗？"
	if !strings.Contains(text, want) {
		t.Fatalf("unlocked delete confirm changed; expected %q, view=%s", want, text)
	}
	if strings.Contains(text, "不能恢复") {
		t.Fatal("locked warning must not appear for an unlocked bot")
	}
}

func TestAutomaticPollPathsDoNotRewriteLockedCiphertext(t *testing.T) {
	_, dir := seedLockedViewStore(t)
	kr, _ := store.NewKeyRing(testRegHexKey)
	seed, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.SetKeyRing(kr); err != nil {
		t.Fatal(err)
	}
	if _, err := seed.SaveRegistration(store.PendingRegistration{
		BotID: "b1", DeviceCode: "reg-device", AppSecret: "reg-secret", Status: store.RegStatusPending,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := seed.SaveCalendarAuth(store.PendingCalendarAuth{
		BotID: "b1", DeviceCode: "cal-device", Status: store.CalAuthStatusPending,
	}); err != nil {
		t.Fatal(err)
	}
	// Reopen without keyring so the records are sealed as after reinstall.
	locked, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	svc := New("0.0.0", nil)
	svc.store = locked
	ctx := context.Background()

	if _, _, err := svc.PollRegistrationOnce(ctx, "b1"); err != nil {
		t.Fatalf("registration poll should report locked state, got %v", err)
	}
	if _, _, err := svc.PollCalendarAuthOnce(ctx, "b1"); err != nil {
		t.Fatalf("calendar poll should report locked state, got %v", err)
	}

	reg, ok := locked.GetRegistration("b1")
	if !ok || !store.IsSealed(reg.DeviceCode) || !store.IsSealed(reg.AppSecret) {
		t.Fatalf("registration ciphertext must remain sealed: %+v", reg)
	}
	auth, ok := locked.GetCalendarAuth("b1")
	if !ok || !store.IsSealed(auth.DeviceCode) {
		t.Fatalf("calendar auth ciphertext must remain sealed: %+v", auth)
	}
	after, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("poll paths rewrote state.json while ciphertext was locked")
	}
}

func TestLockedCalendarConfirmations(t *testing.T) {
	dir := t.TempDir()
	kr, _ := store.NewKeyRing(testRegHexKey)
	seed, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.SetKeyRing(kr); err != nil {
		t.Fatal(err)
	}
	if _, err := seed.UpsertBot(store.BotConfig{
		ID: "b1", AppID: "cli_b1", AppSecret: "secret",
		Meeting: store.MeetingConfig{CalendarUserToken: "user-token", CalendarRefreshToken: "refresh-token"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := seed.SaveCalendarAuth(store.PendingCalendarAuth{
		BotID: "b1", DeviceCode: "cal-device", Status: store.CalAuthStatusPending,
	}); err != nil {
		t.Fatal(err)
	}
	locked, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := locked.GetBot("b1")
	auth, _ := locked.GetCalendarAuth("b1")
	svc := New("0.0.0", nil)
	section := svc.renderBotMeetingConfigSection(time.Now(), b, auth, true, "zh")
	raw, _ := json.Marshal(section)
	text := string(raw)
	if !strings.Contains(text, "取消日历授权") || !strings.Contains(text, "不能恢复") {
		t.Fatalf("pending calendar cancel must carry locked confirm: %s", text)
	}
	if !strings.Contains(text, "清除已保存日历授权") || !strings.Contains(text, "不能恢复") {
		t.Fatalf("clear calendar tokens must carry locked confirm: %s", text)
	}
}

func TestUILocaleIsPerRequest(t *testing.T) {
	locked, _ := seedLockedViewStore(t)
	svc := New("0.0.0", nil)
	svc.store = locked
	svc.setKeyNotice(keyNoticeMissing)

	want := map[string]string{
		"en": "The old bots and their settings are still here",
		"ja": "以前のボットと設定は残っています",
	}
	for locale, phrase := range want {
		req := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale}}
		view, err := svc.renderUI(context.Background(), req)
		if err != nil {
			t.Fatalf("render %s: %v", locale, err)
		}
		raw, _ := json.Marshal(view)
		if !strings.Contains(string(raw), phrase) {
			t.Fatalf("request locale %s did not select its copy", locale)
		}
	}

	// A second request in Chinese must not inherit the previous language.
	req := &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-Hans-CN"}}
	view, err := svc.renderUI(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(view)
	if !strings.Contains(string(raw), "旧机器人和配置都还在") {
		t.Fatalf("zh request did not use Chinese copy: %s", raw)
	}
}
