package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/app"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

// managedKeyHost models the hub managed-secret store. getErr simulates a
// transient hub failure; an empty key means the secret does not exist yet.
type managedKeyHost struct {
	key    string
	getErr bool
	gets   int
	puts   int
	putErr bool
}

func (h *managedKeyHost) answerGet() func(json.RawMessage) (any, error) {
	return func(raw json.RawMessage) (any, error) {
		h.gets++
		var params wire.SecretsKeyParams
		if err := json.Unmarshal(raw, &params); err != nil || params.Key != store.SecretKeyName {
			return nil, &ext.Error{Code: "invalid_params", Message: "unexpected secret request"}
		}
		if h.getErr {
			return nil, &ext.Error{Code: "unavailable", Message: "simulated hub outage"}
		}
		return wire.SecretsGetResult{Exists: h.key != "", Value: h.key}, nil
	}
}

func (h *managedKeyHost) answerPut() func(json.RawMessage) (any, error) {
	return func(raw json.RawMessage) (any, error) {
		h.puts++
		var params wire.SecretsPutParams
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, err
		}
		if params.Key != store.SecretKeyName || !params.IfAbsent {
			return nil, &ext.Error{Code: "invalid_params", Message: "managed key must use PutIfAbsent"}
		}
		if h.putErr {
			return nil, &ext.Error{Code: "unavailable", Message: "simulated hub outage"}
		}
		if h.key != "" {
			return wire.SecretsPutResult{Created: false}, nil
		}
		h.key = params.Value
		return wire.SecretsPutResult{Created: true, UpdatedAt: time.Now().UTC()}, nil
	}
}

// startLockedService runs the real Init through the test hub with the given
// data directory, but installs the hub answers before Init so the first read
// is observed. manualKey simulates a key the owner typed in the secret field.
func (h *managedKeyHost) startLockedService(t *testing.T, dir, manualKey string, opts ...func(*app.Service)) (*app.Service, ext.Page, context.Context) {
	t.Helper()
	// Never reach the real Feishu platform from recovery tests.
	openAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "test fake", http.StatusNotFound)
	}))
	t.Cleanup(openAPI.Close)
	svc := app.New(version, manifest).WithFeishuClientFactory(func(appID, appSecret, domain string) *feishu.Client {
		return feishu.NewClient(appID, appSecret, domain).WithBaseURL(openAPI.URL)
	})
	for _, opt := range opts {
		opt(svc)
	}
	prog := svc.Program()
	var initIn *ext.Init
	var hub *ext.Hub
	originalInit := prog.Init
	prog.Init = func(ctx context.Context, in *ext.Init, client *ext.Hub) (map[string]any, error) {
		initIn, hub = in, client
		return nil, nil
	}
	exttestHost := exttest.StartWith(t, manifest, exttest.Serve(t, prog), func(p *wire.InitializeParams) {
		p.Extension.DataDir = dir
		if manualKey != "" {
			if p.Secrets == nil {
				p.Secrets = map[string]string{}
			}
			p.Secrets[store.SecretKeyName] = manualKey
		}
	})
	exttestHost.Answer("secrets.get", h.answerGet())
	exttestHost.Answer("secrets.put", h.answerPut())
	ctx := t.Context()
	if _, err := originalInit(ctx, initIn, hub); err != nil {
		t.Fatalf("init failed: %v", err)
	}
	return svc, prog.UI[app.ExtensionID], ctx
}

// seedEncryptedBots writes bots and an expired pending registration encrypted
// with the given key, exactly like an installation that kept its data.
func seedEncryptedBots(t *testing.T, dir string, keyHex string, botIDs ...string) {
	t.Helper()
	kr, err := store.NewKeyRing(keyHex)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKeyRing(kr); err != nil {
		t.Fatal(err)
	}
	for _, id := range botIDs {
		if _, err := st.UpsertBot(store.BotConfig{
			ID:        id,
			Name:      "Bot " + id,
			Enabled:   true,
			AppID:     "cli_" + id,
			AppSecret: "plain-secret-" + id,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.SaveRegistration(store.PendingRegistration{
		BotID:      botIDs[0],
		Region:     "feishu",
		DeviceCode: "pending-device-code",
		AppSecret:  "pending-reg-secret",
		Status:     store.RegStatusPending,
		ExpiresAt:  time.Now().Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
}

func readRawState(t *testing.T, dir string) []byte {
	t.Helper()
	raw, err := os.ReadFile(dir + "/state.json")
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func renderView(t *testing.T, page ext.Page, ctx context.Context) string {
	t.Helper()
	view, err := page.Render(ctx, &ext.UIRequest{UIParams: wire.UIParams{Contribution: app.ExtensionID}})
	if err != nil {
		t.Fatalf("render failed: %v", err)
	}
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func runAction(t *testing.T, page ext.Page, ctx context.Context, action string, values map[string]string) *wire.ActionResult {
	t.Helper()
	res, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{Contribution: app.ExtensionID, Action: action, Values: values},
	})
	if err != nil {
		t.Fatalf("action %s failed: %v", action, err)
	}
	return res
}

func TestLockedReinstallDoesNotCreateKeyOrRewriteSpace(t *testing.T) {
	dir := t.TempDir()
	seedEncryptedBots(t, dir, testBotSecretsKey, "b1")
	before := readRawState(t, dir)

	h := &managedKeyHost{}
	_, page, ctx := h.startLockedService(t, dir, "")

	if h.puts != 0 {
		t.Fatalf("missing key must not be provisioned, puts=%d", h.puts)
	}
	if h.gets != 1 {
		t.Fatalf("expected one read of the managed key, gets=%d", h.gets)
	}
	after := readRawState(t, dir)
	if !bytesEqual(before, after) {
		t.Fatal("init in locked state rewrote state.json; the retained space must stay untouched for restore")
	}

	view := renderView(t, page, ctx)
	if !strings.Contains(view, "接回") || !strings.Contains(view, "重新填写") {
		t.Fatalf("page must explain reconnecting retained data or re-entering secrets: %s", view)
	}

	// The expired pending registration must keep its sealed ciphertext.
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	reg, ok := st.GetRegistration("b1")
	if !ok || !store.IsSealed(reg.DeviceCode) || !store.IsSealed(reg.AppSecret) {
		t.Fatalf("locked registration ciphertext was altered: %+v", reg)
	}
	b1, ok := st.GetBot("b1")
	if !ok || !store.IsSealed(b1.AppSecret) {
		t.Fatalf("locked bot ciphertext was altered: %+v", b1)
	}

	// The locked delete entry stays available, but its confirmation warns that
	// the credentials are deleted unrecoverably and reconnecting must come first.
	if !strings.Contains(view, "不能恢复") || !strings.Contains(view, "接回") {
		t.Fatalf("locked delete confirmation must warn about unrecoverable deletion and reconnect-first: %s", view)
	}
}

func TestTransientKeyReadErrorIsDistinctFromMissingAndRetriable(t *testing.T) {
	dir := t.TempDir()
	seedEncryptedBots(t, dir, testBotSecretsKey, "b1")
	h := &managedKeyHost{getErr: true}
	_, page, ctx := h.startLockedService(t, dir, "")

	if h.puts != 0 {
		t.Fatalf("read failure must not create a key, puts=%d", h.puts)
	}
	view := renderView(t, page, ctx)
	if !strings.Contains(view, "暂时读不到钥匙") || !strings.Contains(view, "旧凭据没有改动") {
		t.Fatalf("expected transient-unavailable wording, got %s", view)
	}

	// Retry while the hub is still down reports the same transient state.
	res := runAction(t, page, ctx, "retry_key", nil)
	if !strings.Contains(res.Toast, "读不到") || !strings.Contains(res.Toast, "稍后") {
		t.Fatalf("expected retry failure toast, got %q", res.Toast)
	}

	// Hub recovers but the key is genuinely absent: now say so, still no create.
	h.getErr = false
	res = runAction(t, page, ctx, "retry_key", nil)
	if h.puts != 0 {
		t.Fatalf("retry after recovery must not create a key, puts=%d", h.puts)
	}
	if !strings.Contains(string(mustMarshal(t, res.View)), "接回") {
		t.Fatalf("expected missing-key guidance after recovery, view=%+v", res.View)
	}

	// Restore brings the old key back; retry unlocks the bots.
	h.key = testBotSecretsKey
	res = runAction(t, page, ctx, "retry_key", nil)
	if res.View == nil {
		t.Fatal("missing view on retry")
	}
	if h.puts != 0 {
		t.Fatalf("retry throughout recovery must never create a key, puts=%d", h.puts)
	}
	view = string(mustMarshal(t, res.View))
	if strings.Contains(view, "接回") || strings.Contains(view, "密钥错误") || strings.Contains(view, "凭据已锁定") {
		t.Fatalf("restored key did not unlock the bots: %s", view)
	}
	st, _ := store.Open(dir)
	kr, _ := store.NewKeyRing(testBotSecretsKey)
	if err := st.SetKeyRing(kr); err != nil {
		t.Fatalf("restored key should decrypt: %v", err)
	}
	got, ok := st.GetBot("b1")
	if !ok || got.AppSecret != "plain-secret-b1" {
		t.Fatalf("bot did not decrypt after restore: %+v", got)
	}
}

const testOtherHexKey = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"

func TestWrongKeyKeepsCiphertextAndNeverProvisions(t *testing.T) {
	dir := t.TempDir()
	seedEncryptedBots(t, dir, testBotSecretsKey, "b1")
	before := readRawState(t, dir)

	h := &managedKeyHost{key: testOtherHexKey}
	_, page, ctx := h.startLockedService(t, dir, "")

	if h.puts != 0 {
		t.Fatalf("wrong stored key must not trigger provisioning, puts=%d", h.puts)
	}
	view := renderView(t, page, ctx)
	if !strings.Contains(view, "密钥错误") && !strings.Contains(view, "锁定") {
		t.Fatalf("expected locked/wrong-key status, got %s", view)
	}
	if !bytesEqual(before, readRawState(t, dir)) {
		t.Fatal("wrong-key attempt rewrote state.json")
	}
}

func TestFreshInstallCreatesKeyOnFirstSecretSave(t *testing.T) {
	dir := t.TempDir()
	h := &managedKeyHost{}
	_, page, ctx := h.startLockedService(t, dir, "")

	if h.gets != 0 {
		t.Fatalf("fresh install has no ciphertext to read a key for, gets=%d", h.gets)
	}
	res := runAction(t, page, ctx, "save_bot", map[string]string{
		"bot_id":     "newbot",
		"name":       "New Bot",
		"app_secret": "fresh-plain-secret",
	})
	if h.puts != 1 {
		t.Fatalf("explicit first secret save must provision a key, puts=%d", h.puts)
	}
	if h.key == "" {
		t.Fatal("host did not store the provisioned key")
	}
	if res.View == nil {
		t.Fatal("missing view")
	}

	st, _ := store.Open(dir)
	kr, err := store.NewKeyRing(h.key)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKeyRing(kr); err != nil {
		t.Fatalf("new key should decrypt the new bot: %v", err)
	}
	got, ok := st.GetBot("newbot")
	if !ok || got.AppSecret != "fresh-plain-secret" {
		t.Fatalf("new bot not decrypted: %+v", got)
	}
}

func TestReenteredBotUsesNewKeyOtherBotsStayLocked(t *testing.T) {
	dir := t.TempDir()
	seedEncryptedBots(t, dir, testBotSecretsKey, "b1", "b2")
	before := readRawState(t, dir)
	b2Cipher := extractBotSecretCiphertext(t, before, "b2")

	h := &managedKeyHost{}
	_, page, ctx := h.startLockedService(t, dir, "")

	res := runAction(t, page, ctx, "save_bot", map[string]string{
		"bot_id":     "b1",
		"name":       "Bot b1",
		"app_secret": "reentered-b1-secret",
	})
	if h.puts != 1 {
		t.Fatalf("explicit re-entry must provision one new key, puts=%d", h.puts)
	}
	view := string(mustMarshal(t, res.View))
	if !strings.Contains(view, "b2") {
		t.Fatalf("view must still list b2: %s", view)
	}

	// The other bot's ciphertext is byte-for-byte unchanged on disk.
	after := readRawState(t, dir)
	if got := extractBotSecretCiphertext(t, after, "b2"); got != b2Cipher {
		t.Fatalf("b2 ciphertext overwritten: before=%q after=%q", b2Cipher, got)
	}

	// The new key opens only the re-entered bot; b2 stays locked.
	st, _ := store.Open(dir)
	kr, err := store.NewKeyRing(h.key)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKeyRing(kr); err == nil {
		t.Fatal("expected quarantine error for still-locked b2")
	}
	b1, ok := st.GetBot("b1")
	if !ok || b1.AppSecret != "reentered-b1-secret" {
		t.Fatalf("re-entered b1 not usable: %+v", b1)
	}
	b2, ok := st.GetBot("b2")
	if !ok || !store.IsSealed(b2.AppSecret) {
		t.Fatalf("b2 must remain sealed, got %+v", b2)
	}
	if st.BotSecretError("b2") == "" {
		t.Fatal("b2 must be marked with a secret error")
	}

	// The owner can explicitly confirm deletion of the still-locked b2; only
	// that bot is removed and the re-entered b1 stays usable.
	del := runAction(t, page, ctx, "delete_bot", map[string]string{"bot_id": "b2"})
	if !strings.Contains(del.Toast, "已删除") {
		t.Fatalf("explicit confirmed delete should succeed, got %q", del.Toast)
	}
	st3, _ := store.Open(dir)
	if _, ok := st3.GetBot("b2"); ok {
		t.Fatal("b2 should be removed after explicit confirmation")
	}
	kr3, _ := store.NewKeyRing(h.key)
	// b1's own App Secret opens with the new key; its old pending registration
	// may still fail to decrypt, which SetKeyRing reports but does not change.
	_ = st3.SetKeyRing(kr3)
	b1After, ok := st3.GetBot("b1")
	if !ok || b1After.AppSecret != "reentered-b1-secret" {
		t.Fatalf("deleting b2 must not affect b1: %+v", b1After)
	}
}

func extractBotSecretCiphertext(t *testing.T, raw []byte, botID string) string {
	t.Helper()
	var state struct {
		Bots map[string]struct {
			AppSecret string `json:"app_secret"`
		} `json:"bots"`
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	b, ok := state.Bots[botID]
	if !ok {
		t.Fatalf("bot %s missing from state", botID)
	}
	return b.AppSecret
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func bytesEqual(a, b []byte) bool {
	return string(a) == string(b)
}

func TestLockedExplicitDeleteOnlyAffectsClickedBot(t *testing.T) {
	dir := t.TempDir()
	seedEncryptedBots(t, dir, testBotSecretsKey, "b1", "b2")
	b2Cipher := extractBotSecretCiphertext(t, readRawState(t, dir), "b2")

	h := &managedKeyHost{}
	_, page, ctx := h.startLockedService(t, dir, "")

	view := renderView(t, page, ctx)
	confirm := findActionConfirm(t, view, "bot-delete-b1")
	for _, want := range []string{"不能恢复", "接回"} {
		if !strings.Contains(confirm, want) {
			t.Fatalf("locked delete confirm %q missing %q", confirm, want)
		}
	}
	// Non-locked confirm wording is unchanged for an unlocked bot (covered in
	// the app package view test); here only b1 is deleted.
	res := runAction(t, page, ctx, "delete_bot", map[string]string{"bot_id": "b1"})
	if !strings.Contains(res.Toast, "已删除") {
		t.Fatalf("expected confirmed delete success, got %q", res.Toast)
	}

	st, _ := store.Open(dir)
	if _, ok := st.GetBot("b1"); ok {
		t.Fatal("b1 should be deleted")
	}
	b2, ok := st.GetBot("b2")
	if !ok || !store.IsSealed(b2.AppSecret) {
		t.Fatalf("b2 must remain locked and present: %+v", b2)
	}
	if got := extractBotSecretCiphertext(t, readRawState(t, dir), "b2"); got != b2Cipher {
		t.Fatalf("b2 ciphertext changed by deleting b1: %q vs %q", got, b2Cipher)
	}
}

func findActionConfirm(t *testing.T, viewJSON, componentKey string) string {
	t.Helper()
	var view wire.View
	if err := json.Unmarshal([]byte(viewJSON), &view); err != nil {
		t.Fatal(err)
	}
	for _, sec := range view.Sections {
		for _, item := range sec.Items {
			if item.Key == componentKey && item.Action != nil {
				return item.Action.Confirm
			}
		}
	}
	t.Fatalf("action %q not found", componentKey)
	return ""
}

func TestLockedCalendarAuthDoesNotMintKey(t *testing.T) {
	dir := t.TempDir()
	seedEncryptedBots(t, dir, testBotSecretsKey, "b1")
	before := readRawState(t, dir)

	h := &managedKeyHost{}
	svc, _, ctx := h.startLockedService(t, dir, "")

	_, err := svc.StartCalendarAuth(ctx, "b1")
	if err == nil || !strings.Contains(err.Error(), "锁定") {
		t.Fatalf("locked bot must be refused before any OAuth begin, got err=%v", err)
	}
	if h.puts != 0 {
		t.Fatalf("calendar auth must not create a key while locked, puts=%d", h.puts)
	}
	if !bytesEqual(before, readRawState(t, dir)) {
		t.Fatal("failed calendar auth rewrote state.json")
	}
}

func TestLockedRegistrationBeginFailureDoesNotMintKey(t *testing.T) {
	dir := t.TempDir()
	seedEncryptedBots(t, dir, testBotSecretsKey, "b1")
	before := readRawState(t, dir)

	beginFailed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "begin failed", http.StatusInternalServerError)
	}))
	defer beginFailed.Close()

	h := &managedKeyHost{}
	svc, _, ctx := h.startLockedService(t, dir, "", func(s *app.Service) {
		s.WithRegistrar(feishu.NewRegistrar().WithHost(beginFailed.URL))
	})

	_, err := svc.StartRegistration(ctx, app.RegisterStartOpts{BotID: "b1"})
	if err == nil {
		t.Fatal("expected registration Begin failure")
	}
	if h.puts != 0 {
		t.Fatalf("key must not be created before Begin succeeds, puts=%d", h.puts)
	}
	if !bytesEqual(before, readRawState(t, dir)) {
		t.Fatal("failed registration begin rewrote state.json")
	}
}

func writeRawState(t *testing.T, dir string, mutate func(map[string]any)) {
	t.Helper()
	path := dir + "/state.json"
	var state map[string]any
	if raw, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(raw, &state); err != nil {
			t.Fatal(err)
		}
	} else {
		state = map[string]any{}
	}
	mutate(state)
	raw, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPlaintextOnlyCredentialsProvisionKeyAndMigrate(t *testing.T) {
	dir := t.TempDir()
	writeRawState(t, dir, func(state map[string]any) {
		state["bots"] = map[string]any{
			"b1": map[string]any{
				"id": "b1", "name": "B1", "enabled": true, "app_id": "cli_b1",
				"app_secret": "legacy-plain-secret", "domain": "feishu",
			},
		}
	})

	h := &managedKeyHost{}
	_, page, ctx := h.startLockedService(t, dir, "")
	if h.puts != 1 {
		t.Fatalf("plaintext-only credentials should provision a key once, puts=%d", h.puts)
	}
	raw := readRawState(t, dir)
	if strings.Contains(string(raw), "legacy-plain-secret") || !strings.Contains(string(raw), "sealed:v1:") {
		t.Fatalf("plaintext must be migrated to sealed ciphertext: %s", raw)
	}

	// Ordinary settings save still works after migration.
	res := runAction(t, page, ctx, "save_settings", map[string]string{
		"default_domain": "feishu", "default_route_mode": "per_thread",
		"default_permit_mode": "ask_owner",
	})
	if strings.Contains(res.Toast, "失败") {
		t.Fatalf("settings save failed after migration: %q", res.Toast)
	}
}

func TestMixedCiphertextAndPlaintextDoesNotProvisionOrRewrite(t *testing.T) {
	dir := t.TempDir()
	seedEncryptedBots(t, dir, testBotSecretsKey, "b1")
	// Add a legacy plaintext bot alongside the sealed one.
	writeRawState(t, dir, func(state map[string]any) {
		bots, _ := state["bots"].(map[string]any)
		if bots == nil {
			bots = map[string]any{}
		}
		bots["b2"] = map[string]any{
			"id": "b2", "name": "B2", "enabled": true, "app_id": "cli_b2",
			"app_secret": "legacy-plain-b2", "domain": "feishu",
		}
		state["bots"] = bots
	})
	before := readRawState(t, dir)

	h := &managedKeyHost{}
	_, _, _ = h.startLockedService(t, dir, "")
	if h.puts != 0 {
		t.Fatalf("ciphertext present must stay read-only, puts=%d", h.puts)
	}
	if !bytesEqual(before, readRawState(t, dir)) {
		t.Fatal("mixed state.json rewritten in read-only locked init")
	}
}
