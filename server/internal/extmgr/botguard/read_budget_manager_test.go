package botguard_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/rpc"
)

// TestMain refuses non-flag subcommand invocations so this test binary can never recursively fork itself
// if an extension host ever attempts to exec os.Executable().
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && !strings.HasPrefix(os.Args[1], "-") {
		os.Exit(99)
	}
	os.Exit(m.Run())
}

const (
	rbSettingsKey = "bots.feishu"
	rbAskChat     = "oc_read_budget_group"
	rbOtherChat   = "oc_read_budget_other"
	rbOwnerChat   = "oc_read_budget_dm"
	rbOwnerOpenID = "ou_read_budget_owner"
	rbBotOpenID   = "ou_read_budget_bot"
)

type rbHTTPCall struct {
	path     string
	uuid     string
	inThread bool
	msgType  string
}

type rbFakeLarkHTTP struct {
	srv     *httptest.Server
	mu      sync.Mutex
	replies []rbHTTPCall
	onReply func(w http.ResponseWriter, r *http.Request, call rbHTTPCall) bool
}

func newRBFakeLarkHTTP(t *testing.T, onReply func(w http.ResponseWriter, r *http.Request, call rbHTTPCall) bool) *rbFakeLarkHTTP {
	t.Helper()
	f := &rbFakeLarkHTTP{onReply: onReply}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		p := r.URL.Path
		replyJSON := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch {
		case p == "/open-apis/auth/v3/tenant_access_token/internal":
			replyJSON(map[string]any{"code": 0, "tenant_access_token": "t-rb", "expire": 7200})
		case p == "/open-apis/bot/v3/info":
			replyJSON(map[string]any{"code": 0, "bot": map[string]any{"app_name": "Persona", "open_id": rbBotOpenID}})
		case p == "/callback/ws/endpoint":
			replyJSON(map[string]any{"code": 1, "msg": "no ws in test"})
		case r.Method == "POST" && strings.HasPrefix(p, "/open-apis/im/v1/messages/") && strings.HasSuffix(p, "/reply"):
			var payload struct {
				UUID          string `json:"uuid"`
				MsgType       string `json:"msg_type"`
				ReplyInThread bool   `json:"reply_in_thread"`
			}
			_ = json.Unmarshal(body, &payload)
			call := rbHTTPCall{path: p, uuid: payload.UUID, inThread: payload.ReplyInThread, msgType: payload.MsgType}
			f.mu.Lock()
			f.replies = append(f.replies, call)
			n := len(f.replies)
			hook := f.onReply
			f.mu.Unlock()
			if hook != nil && hook(w, r, call) {
				return
			}
			replyJSON(map[string]any{"code": 0, "data": map[string]any{"message_id": fmt.Sprintf("om_reply_%d", n)}})
		case r.Method == "POST" && strings.HasPrefix(p, "/open-apis/im/v1/messages"):
			var payload struct {
				UUID    string `json:"uuid"`
				MsgType string `json:"msg_type"`
			}
			_ = json.Unmarshal(body, &payload)
			f.mu.Lock()
			f.replies = append(f.replies, rbHTTPCall{path: p, uuid: payload.UUID, msgType: payload.MsgType})
			n := len(f.replies)
			f.mu.Unlock()
			replyJSON(map[string]any{"code": 0, "data": map[string]any{"message_id": fmt.Sprintf("om_send_%d", n)}})
		default:
			replyJSON(map[string]any{"code": 404, "msg": "not faked: " + p})
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *rbFakeLarkHTTP) replyCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.replies)
}

type rbMemStore struct {
	mu      sync.Mutex
	vals    map[string][]byte
	putHook func(key string, raw []byte, commit func()) error
}

func newRBMemStore() *rbMemStore {
	return &rbMemStore{vals: map[string][]byte{}}
}

func (s *rbMemStore) Setting(_ context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	raw, ok := s.vals[key]
	s.mu.Unlock()
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (s *rbMemStore) PutSetting(_ context.Context, key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	commit := func() {
		s.mu.Lock()
		s.vals[key] = raw
		s.mu.Unlock()
	}
	s.mu.Lock()
	hook := s.putHook
	s.mu.Unlock()
	if hook != nil {
		return hook(key, raw, commit)
	}
	commit()
	return nil
}

func (s *rbMemStore) setRaw(key string, raw []byte) {
	s.mu.Lock()
	s.vals[key] = append([]byte(nil), raw...)
	s.mu.Unlock()
}

func (s *rbMemStore) sourceReplies(t *testing.T, msgID string) (int, int) {
	t.Helper()
	s.mu.Lock()
	raw := s.vals[rbSettingsKey]
	s.mu.Unlock()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal stored settings: %v", err)
	}
	list, _ := m["ai_sources"].([]any)
	for _, it := range list {
		src, _ := it.(map[string]any)
		if src["message_id"] == msgID {
			replies, _ := src["replies"].(float64)
			slots, _ := src["read_replies"].([]any)
			return int(replies), len(slots)
		}
	}
	t.Fatalf("source %s not found in stored settings: %v", msgID, m)
	return 0, 0
}

func rbSeedSettings(t *testing.T, st *rbMemStore, domain string, sources []map[string]any) {
	t.Helper()
	doc := map[string]any{
		"enabled": true,
		"domain":  domain,
		"features": map[string]any{
			"main":       true,
			"cards":      true,
			"read_group": true,
		},
		"owner": map[string]any{
			"open_id": rbOwnerOpenID,
			"chat_id": rbOwnerChat,
			"at":      time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano),
		},
		"ai_sources": sources,
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	st.setRaw(rbSettingsKey, raw)
}

func rbTestModules() moduleswitch.Set {
	off := modapi.OptInModules()
	for _, program := range builtinext.StandardExtensions(moduleswitch.Set{}) {
		if program.EnabledByDefault && program.Module != "lark" {
			off = append(off, program.Module)
		}
	}
	return moduleswitch.Off(off...)
}

func rbStartManager(t *testing.T, st extmgr.Store, domain string) *extmgr.Manager {
	t.Helper()
	m, stop := rbStartManagerWithStop(t, st, domain)
	t.Cleanup(stop)
	return m
}

func rbStartManagerWithStop(t *testing.T, st extmgr.Store, domain string) (*extmgr.Manager, func()) {
	t.Helper()
	if !botport.InBuild() {
		t.Skip("lark bot client not in build")
	}
	dir := t.TempDir()
	cfg := &extmgr.Config{
		Token:     "synthetic",
		PublicURL: "http://hub.example",
		Listen:    ":0",
		Bots: extmgr.BotsConfig{
			Feishu: extmgr.FeishuBotConfig{
				AppID:     "cli_rb_test",
				AppSecret: "s3cret",
				Domain:    domain,
			},
		},
	}
	m := extmgr.New(extmgr.Options{
		Dir:               filepath.Join(dir, "home"),
		Store:             st,
		Lang:              func() i18n.Lang { return i18n.En },
		Config:            cfg,
		Logf:              func(string, ...any) {},
		Modules:           rbTestModules(),
		BuiltinExecutable: filepath.Join(dir, "disabled-builtin-binary"),
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- m.Run(ctx) }()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			<-done
		})
	}
	select {
	case <-m.Started():
	case <-time.After(15 * time.Second):
		stop()
		t.Fatal("manager did not start")
	}
	if _, ok, err := m.AppCall(context.Background(), assistantwire.AppCall{
		AppID:  assistantwire.AppFeishu,
		Method: assistantwire.FeishuStatusGet,
	}); !ok || err != nil {
		stop()
		t.Fatalf("feishu.status: handled=%v err=%v", ok, err)
	}
	return m, stop
}

func rbPost(m *extmgr.Manager, params map[string]any) error {
	raw, _ := json.Marshal(params)
	_, ok, err := m.AppCall(context.Background(), assistantwire.AppCall{
		AppID:  assistantwire.AppFeishu,
		Method: assistantwire.FeishuPost,
		Params: raw,
	})
	if !ok {
		return errors.New("feishu.post not handled")
	}
	return err
}

func rbSampleCard(label string) string {
	return botcard.NewCard("Title", botcard.Green, label).Markdown(label).JSON()
}

func rbRPCCode(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

// Fake Lark HTTP transport accepts a card then returns an ambiguous 502 error; retrying with the same key
// reuses its reserved slot within the 8-slot cap (including at the 8th slot) so remaining cards still deliver.
func TestReadReplyBudgetAmbiguousRetryReusesSlotUpToCap(t *testing.T) {
	var mu sync.Mutex
	accepted := map[string]bool{}
	var failAll atomic.Bool
	api := newRBFakeLarkHTTP(t, func(w http.ResponseWriter, _ *http.Request, call rbHTTPCall) bool {
		mu.Lock()
		accepted[call.uuid] = true
		mu.Unlock()
		if failAll.Load() {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte("ambiguous gateway failure after accept"))
			return true
		}
		return false
	})
	st := newRBMemStore()
	rbSeedSettings(t, st, api.srv.URL, []map[string]any{{
		"chat_id":    rbAskChat,
		"message_id": "om_rsrc_retry",
		"at":         time.Now().UTC().Format(time.RFC3339Nano),
		"kind":       "read",
	}})
	m := rbStartManager(t, st, api.srv.URL)

	// Consume slots 1..6 cleanly.
	for i := 1; i <= 6; i++ {
		if err := rbPost(m, map[string]any{
			"reply_to": "om_rsrc_retry",
			"card":     rbSampleCard(fmt.Sprintf("card-%d", i)),
			"uuid":     fmt.Sprintf("rd-card-%d", i),
		}); err != nil {
			t.Fatalf("card %d: %v", i, err)
		}
	}
	// Slot 7 suffers 3 ambiguous transport failures before succeeding on retry #4: must still consume only 1 slot.
	failAll.Store(true)
	for attempt := 1; attempt <= 3; attempt++ {
		if err := rbPost(m, map[string]any{
			"reply_to": "om_rsrc_retry",
			"card":     rbSampleCard("card-7"),
			"uuid":     "rd-card-7",
		}); err == nil {
			t.Fatalf("card 7 attempt %d unexpectedly succeeded", attempt)
		}
	}
	failAll.Store(false)
	if err := rbPost(m, map[string]any{
		"reply_to": "om_rsrc_retry",
		"card":     rbSampleCard("card-7"),
		"uuid":     "rd-card-7",
	}); err != nil {
		t.Fatalf("card 7 retry success: %v", err)
	}
	// Slot 8 (the 8th and final card) is STILL deliverable! And retrying card 8 at the 8-slot cap ALSO succeeds.
	failAll.Store(true)
	if err := rbPost(m, map[string]any{
		"reply_to": "om_rsrc_retry",
		"card":     rbSampleCard("card-8"),
		"uuid":     "rd-card-8",
	}); err == nil {
		t.Fatal("card 8 first attempt unexpectedly succeeded")
	}
	failAll.Store(false)
	if err := rbPost(m, map[string]any{
		"reply_to": "om_rsrc_retry",
		"card":     rbSampleCard("card-8"),
		"uuid":     "rd-card-8",
	}); err != nil {
		t.Fatalf("card 8 retry at cap: %v", err)
	}
	// A 9th distinct key is refused with CodeChatDenied without calling HTTP.
	beforeCalls := api.replyCount()
	if err := rbPost(m, map[string]any{
		"reply_to": "om_rsrc_retry",
		"card":     rbSampleCard("card-9"),
		"uuid":     "rd-card-9",
	}); rbRPCCode(err) != assistantwire.CodeChatDenied {
		t.Fatalf("card 9: got %v (code=%q), want %s", err, rbRPCCode(err), assistantwire.CodeChatDenied)
	}
	if api.replyCount() != beforeCalls {
		t.Fatal("refused 9th card still called Lark HTTP transport")
	}
	if replies, slots := st.sourceReplies(t, "om_rsrc_retry"); replies != 8 || slots != 8 {
		t.Fatalf("stored replies=%d slots=%d, want 8/8", replies, slots)
	}
	mu.Lock()
	distinctUUIDs := len(accepted)
	mu.Unlock()
	if distinctUUIDs != 8 {
		t.Fatalf("distinct Lark uuids=%d, want 8", distinctUUIDs)
	}
}

// Distinct keys, different in_thread routes, unrelated sources, wrong chat, expired source, and >1h window expiry.
func TestReadReplyBudgetIsolationAndWindowExpiry(t *testing.T) {
	api := newRBFakeLarkHTTP(t, nil)
	now := time.Now().UTC()
	st := newRBMemStore()
	rbSeedSettings(t, st, api.srv.URL, []map[string]any{
		{
			"chat_id":    rbAskChat,
			"message_id": "om_src_a",
			"at":         now.Format(time.RFC3339Nano),
			"kind":       "read",
			"replies":    1,
			"read_replies": []map[string]any{{
				"key": "rd-stale",
				"at":  now.Add(-time.Hour - time.Second).Format(time.RFC3339Nano),
			}},
		},
		{
			"chat_id":    rbAskChat,
			"message_id": "om_src_b",
			"at":         now.Format(time.RFC3339Nano),
			"kind":       "read",
		},
		{
			"chat_id":    rbAskChat,
			"message_id": "om_src_full_stale",
			"at":         now.Format(time.RFC3339Nano),
			"kind":       "read",
			"replies":    8,
			"read_replies": []map[string]any{{
				"key": "rd-stale-full",
				"at":  now.Add(-time.Hour - time.Second).Format(time.RFC3339Nano),
			}},
		},
		{
			"chat_id":    rbAskChat,
			"message_id": "om_src_expired",
			"at":         now.Add(-91 * 24 * time.Hour).Format(time.RFC3339Nano),
			"kind":       "read",
		},
	})
	m := rbStartManager(t, st, api.srv.URL)

	// 1. >1h window expired on non-full source: consumes a new slot (1 -> 2).
	if err := rbPost(m, map[string]any{"reply_to": "om_src_a", "card": rbSampleCard("stale"), "uuid": "rd-stale"}); err != nil {
		t.Fatalf("stale key on non-full source: %v", err)
	}
	if replies, _ := st.sourceReplies(t, "om_src_a"); replies != 2 {
		t.Fatalf("expired >1h reservation must charge a new slot: replies=%d, want 2", replies)
	}

	// 2. >1h window expired on full source: refused with CodeChatDenied.
	if err := rbPost(m, map[string]any{"reply_to": "om_src_full_stale", "card": rbSampleCard("stale-full"), "uuid": "rd-stale-full"}); rbRPCCode(err) != assistantwire.CodeChatDenied {
		t.Fatalf("expired >1h key on full source: got %v, want %s", err, assistantwire.CodeChatDenied)
	}

	// 3. Same key on different in_thread routes consumes separate slots (2 -> 3 -> 4).
	if err := rbPost(m, map[string]any{"reply_to": "om_src_a", "card": rbSampleCard("plain"), "uuid": "rd-route", "in_thread": false}); err != nil {
		t.Fatalf("plain route: %v", err)
	}
	if err := rbPost(m, map[string]any{"reply_to": "om_src_a", "card": rbSampleCard("thread"), "uuid": "rd-route", "in_thread": true}); err != nil {
		t.Fatalf("thread route: %v", err)
	}
	if replies, _ := st.sourceReplies(t, "om_src_a"); replies != 4 {
		t.Fatalf("distinct in_thread routes must charge separately: replies=%d, want 4", replies)
	}

	// 4. Same key on unrelated source om_src_b charges om_src_b independently.
	if err := rbPost(m, map[string]any{"reply_to": "om_src_b", "card": rbSampleCard("other-src"), "uuid": "rd-route"}); err != nil {
		t.Fatalf("unrelated source: %v", err)
	}
	if replies, _ := st.sourceReplies(t, "om_src_b"); replies != 1 {
		t.Fatalf("om_src_b replies=%d, want 1", replies)
	}

	// 5. Wrong chat_id refused without charging or sending.
	before := api.replyCount()
	if err := rbPost(m, map[string]any{"reply_to": "om_src_b", "chat_id": rbOtherChat, "card": rbSampleCard("wrong"), "uuid": "rd-wrong"}); rbRPCCode(err) != assistantwire.CodeChatDenied {
		t.Fatalf("wrong chat: got %v, want %s", err, assistantwire.CodeChatDenied)
	}
	if api.replyCount() != before {
		t.Fatal("wrong chat sent to Lark")
	}

	// 6. Expired source (>90d) refused without sending.
	if err := rbPost(m, map[string]any{"reply_to": "om_src_expired", "chat_id": rbAskChat, "card": rbSampleCard("exp"), "uuid": "rd-exp"}); rbRPCCode(err) != assistantwire.CodeChatDenied {
		t.Fatalf("expired source: got %v, want %s", err, assistantwire.CodeChatDenied)
	}
	if api.replyCount() != before {
		t.Fatal("expired source sent to Lark")
	}
}

// Unkeyed, invalid, and over-length (truncated >46 bytes) keys keep per-attempt counting.
func TestReadReplyBudgetUnkeyedInvalidAndTruncatedKeepPerAttemptCounting(t *testing.T) {
	api := newRBFakeLarkHTTP(t, nil)
	st := newRBMemStore()
	rbSeedSettings(t, st, api.srv.URL, []map[string]any{{
		"chat_id":    rbAskChat,
		"message_id": "om_src_per_attempt",
		"at":         time.Now().UTC().Format(time.RFC3339Nano),
		"kind":       "read",
	}})
	m := rbStartManager(t, st, api.srv.URL)

	overlong := strings.Repeat("a", 47) // > feishuMaxUUID-4 (46): truncated by callerKey
	keys := []string{"", "", "bad key/1", "bad key/1", overlong, overlong}
	for i, k := range keys {
		if err := rbPost(m, map[string]any{
			"reply_to": "om_src_per_attempt",
			"card":     rbSampleCard("c"),
			"uuid":     k,
		}); err != nil {
			t.Fatalf("attempt %d (key=%q): %v", i+1, k, err)
		}
	}
	if replies, slots := st.sourceReplies(t, "om_src_per_attempt"); replies != 6 || slots != 0 {
		t.Fatalf("unkeyed/invalid/truncated keys must charge per attempt with 0 reservations: replies=%d slots=%d", replies, slots)
	}
}

// Persistence failure rolls back memory, sends zero HTTP, returns CodeFeishuReplyBudgetUnavailable,
// and subsequent recovery succeeds without double-charging.
// Committed-write timeout recovers cleanly across manager restart without double-charging, even at the 8th slot.
func TestReadReplyBudgetPersistenceRollbackAndRestartRecovery(t *testing.T) {
	t.Run("write failure rolls back and recovers cleanly", func(t *testing.T) {
		api := newRBFakeLarkHTTP(t, nil)
		st := newRBMemStore()
		rbSeedSettings(t, st, api.srv.URL, []map[string]any{{
			"chat_id":    rbAskChat,
			"message_id": "om_src_persist",
			"at":         time.Now().UTC().Format(time.RFC3339Nano),
			"kind":       "read",
		}})
		m := rbStartManager(t, st, api.srv.URL)

		var failPut atomic.Bool
		failPut.Store(true)
		st.mu.Lock()
		st.putHook = func(key string, _ []byte, commit func()) error {
			if key == rbSettingsKey && failPut.Load() {
				return errors.New("synthetic postgres write error")
			}
			commit()
			return nil
		}
		st.mu.Unlock()

		err := rbPost(m, map[string]any{"reply_to": "om_src_persist", "card": rbSampleCard("p1"), "uuid": "rd-p1"})
		if rbRPCCode(err) != assistantwire.CodeFeishuReplyBudgetUnavailable {
			t.Fatalf("write failure error = %v (code=%q), want %s", err, rbRPCCode(err), assistantwire.CodeFeishuReplyBudgetUnavailable)
		}
		if api.replyCount() != 0 {
			t.Fatalf("sent %d HTTP replies after persistence failure, want 0", api.replyCount())
		}

		// Recover storage and retry with the same key: succeeds and consumes exactly 1 slot.
		failPut.Store(false)
		if err := rbPost(m, map[string]any{"reply_to": "om_src_persist", "card": rbSampleCard("p1"), "uuid": "rd-p1"}); err != nil {
			t.Fatalf("retry after storage recovery: %v", err)
		}
		if api.replyCount() != 1 {
			t.Fatalf("reply count=%d, want 1", api.replyCount())
		}
		if replies, slots := st.sourceReplies(t, "om_src_persist"); replies != 1 || slots != 1 {
			t.Fatalf("stored replies=%d slots=%d, want 1/1", replies, slots)
		}
	})

	t.Run("committed-write timeout recovers across manager restart at 8th slot", func(t *testing.T) {
		api := newRBFakeLarkHTTP(t, nil)
		st := newRBMemStore()
		rbSeedSettings(t, st, api.srv.URL, []map[string]any{{
			"chat_id":    rbAskChat,
			"message_id": "om_src_restart",
			"at":         time.Now().UTC().Format(time.RFC3339Nano),
			"kind":       "read",
			"replies":    7, // 7 slots already used; next card is the 8th and final slot
		}})
		m1, stopM1 := rbStartManagerWithStop(t, st, api.srv.URL)

		st.mu.Lock()
		st.putHook = func(key string, _ []byte, commit func()) error {
			commit() // write commits durably in Postgres...
			if key == rbSettingsKey {
				return context.DeadlineExceeded // ...but reply times out to manager 1
			}
			return nil
		}
		st.mu.Unlock()

		err := rbPost(m1, map[string]any{"reply_to": "om_src_restart", "card": rbSampleCard("slot-8"), "uuid": "rd-slot-8"})
		if rbRPCCode(err) != assistantwire.CodeFeishuReplyBudgetUnavailable {
			stopM1()
			t.Fatalf("committed timeout error = %v (code=%q), want %s", err, rbRPCCode(err), assistantwire.CodeFeishuReplyBudgetUnavailable)
		}
		if api.replyCount() != 0 {
			stopM1()
			t.Fatalf("sent %d HTTP replies after committed-write timeout, want 0", api.replyCount())
		}
		// Explicitly stop m1 before starting m2, and confirm the 8th-slot reservation is already durable.
		stopM1()
		if replies, slots := st.sourceReplies(t, "om_src_restart"); replies != 8 || slots != 1 {
			t.Fatalf("persisted state before restart: replies=%d slots=%d, want 8/1", replies, slots)
		}

		// Install a write-failing hook before m2 starts to prove m2 reuses the persisted slot with zero store writes.
		var writesDuringM2 atomic.Int32
		st.mu.Lock()
		st.putHook = func(key string, _ []byte, _ func()) error {
			if key == rbSettingsKey {
				writesDuringM2.Add(1)
				return errors.New("unexpected bot settings write during persisted slot reuse")
			}
			return nil
		}
		st.mu.Unlock()
		m2 := rbStartManager(t, st, api.srv.URL)

		// Retrying the 8th card with the same key reuses the committed reservation without double-charging or writing.
		if err := rbPost(m2, map[string]any{"reply_to": "om_src_restart", "card": rbSampleCard("slot-8"), "uuid": "rd-slot-8"}); err != nil {
			t.Fatalf("retry after manager restart at 8th slot: %v", err)
		}
		if writesDuringM2.Load() != 0 {
			t.Fatalf("m2 performed %d bot settings writes during slot reuse, want 0", writesDuringM2.Load())
		}
		if api.replyCount() != 1 {
			t.Fatalf("reply count=%d, want 1", api.replyCount())
		}
		if replies, slots := st.sourceReplies(t, "om_src_restart"); replies != 8 || slots != 1 {
			t.Fatalf("stored replies=%d slots=%d, want 8/1", replies, slots)
		}
	})
}

// Concurrent same-key and distinct-key calls under -race respect the 8-slot cap without racing on snapshots.
func TestReadReplyBudgetConcurrentSameAndDistinctKeys(t *testing.T) {
	api := newRBFakeLarkHTTP(t, nil)
	st := newRBMemStore()
	rbSeedSettings(t, st, api.srv.URL, []map[string]any{
		{
			"chat_id":    rbAskChat,
			"message_id": "om_src_same",
			"at":         time.Now().UTC().Format(time.RFC3339Nano),
			"kind":       "read",
		},
		{
			"chat_id":    rbAskChat,
			"message_id": "om_src_distinct",
			"at":         time.Now().UTC().Format(time.RFC3339Nano),
			"kind":       "read",
		},
	})
	m := rbStartManager(t, st, api.srv.URL)

	// 1. 12 concurrent calls with the SAME key must consume exactly 1 slot.
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for range 12 {
		wg.Go(func() {
			errs <- rbPost(m, map[string]any{
				"reply_to": "om_src_same",
				"card":     rbSampleCard("same"),
				"uuid":     "rd-concurrent-same",
			})
		})
	}
	// Concurrent status readers exercise settings snapshot deep-cloning under -race.
	for range 4 {
		wg.Go(func() {
			_, _, _ = m.AppCall(context.Background(), assistantwire.AppCall{
				AppID:  assistantwire.AppFeishu,
				Method: assistantwire.FeishuStatusGet,
			})
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent same-key call failed: %v", err)
		}
	}
	if replies, slots := st.sourceReplies(t, "om_src_same"); replies != 1 || slots != 1 {
		t.Fatalf("concurrent same-key stored replies=%d slots=%d, want 1/1", replies, slots)
	}

	// 2. 12 concurrent calls with DISTINCT keys must admit exactly 8 and reject 4 with CodeChatDenied.
	results := make(chan error, 12)
	for i := range 12 {
		wg.Go(func() {
			results <- rbPost(m, map[string]any{
				"reply_to": "om_src_distinct",
				"card":     rbSampleCard(fmt.Sprintf("d-%d", i)),
				"uuid":     fmt.Sprintf("rd-concurrent-d-%d", i),
			})
		})
	}
	wg.Wait()
	close(results)
	var okCount, deniedCount int
	for err := range results {
		switch {
		case err == nil:
			okCount++
		case rbRPCCode(err) == assistantwire.CodeChatDenied:
			deniedCount++
		default:
			t.Fatalf("unexpected error in concurrent distinct-key test: %v", err)
		}
	}
	if okCount != 8 || deniedCount != 4 {
		t.Fatalf("concurrent distinct keys: ok=%d denied=%d, want 8/4", okCount, deniedCount)
	}
	if replies, slots := st.sourceReplies(t, "om_src_distinct"); replies != 8 || slots != 8 {
		t.Fatalf("concurrent distinct-key stored replies=%d slots=%d, want 8/8", replies, slots)
	}
}
