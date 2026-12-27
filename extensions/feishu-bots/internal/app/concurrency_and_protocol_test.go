package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestCardActionCrossBotIDORAndEmptyOwnerFailClosed(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kr, err := store.NewKeyRing(testRegHexKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKeyRing(kr); err != nil {
		t.Fatal(err)
	}

	botA, err := st.UpsertBot(store.BotConfig{
		ID: "bot-a", Name: "Bot A", Enabled: true, AppID: "cli_a", AppSecret: "sec_a", OwnerOpenID: "ou_alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	botB, err := st.UpsertBot(store.BotConfig{
		ID: "bot-b", Name: "Bot B", Enabled: true, AppID: "cli_b", AppSecret: "sec_b", OwnerOpenID: "ou_bob",
	})
	if err != nil {
		t.Fatal(err)
	}
	botNoOwner, err := st.UpsertBot(store.BotConfig{
		ID: "bot-no-owner", Name: "No Owner", Enabled: true, AppID: "cli_c", AppSecret: "sec_c", OwnerOpenID: "",
	})
	if err != nil {
		t.Fatal(err)
	}

	cfA, err := st.SaveConfirm(store.PendingConfirm{
		BotID: botA.ID, ChatID: "oc_secret_group", SourceMessageID: "om_1", Draft: "Alice confidential draft",
	})
	if err != nil {
		t.Fatal(err)
	}
	pmA, err := st.SavePendingPermit(store.PendingPermit{
		BotID: botA.ID, ChatID: "oc_secret_group", MessageID: "om_2", SenderOpenID: "ou_mallory", Text: "run tool",
	})
	if err != nil {
		t.Fatal(err)
	}
	cfNoOwner, err := st.SaveConfirm(store.PendingConfirm{
		BotID: botNoOwner.ID, ChatID: "oc_g", SourceMessageID: "om_3", Draft: "draft",
	})
	if err != nil {
		t.Fatal(err)
	}

	svc := New("0.1.19", nil)
	svc.store = st
	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
	}))
	defer fakeFeishu.Close()

	runnerB := &botRunner{cfg: botB, client: feishu.NewClient("cli_b", "sec_b", "feishu").WithBaseURL(fakeFeishu.URL), chatCache: map[string]cachedChat{}}
	runnerNoOwner := &botRunner{cfg: botNoOwner, client: feishu.NewClient("cli_c", "sec_c", "feishu").WithBaseURL(fakeFeishu.URL), chatCache: map[string]cachedChat{}}

	// 1. Cross-bot IDOR: Bot B's owner clicks confirm_send / permit_user with Bot A's IDs.
	var evConfirm feishu.CardActionEvent
	evConfirm.Operator.OpenID = "ou_bob"
	evConfirm.Action.Value = map[string]string{"action": "confirm_send", "id": cfA.ID}
	svc.handleCardAction(context.Background(), runnerB, evConfirm)

	if _, claimed, _ := st.ClaimConfirmForBot(botA.ID, cfA.ID, "sent"); !claimed {
		t.Fatal("Bot B hijacked Bot A's pending confirmation via cross-bot IDOR")
	}

	var evPermit feishu.CardActionEvent
	evPermit.Operator.OpenID = "ou_bob"
	evPermit.Action.Value = map[string]string{"action": "permit_user", "id": pmA.ID}
	svc.handleCardAction(context.Background(), runnerB, evPermit)
	if st.IsPermitted(botB.ID, "oc_secret_group", "ou_mallory") {
		t.Fatal("Bot B granted permit using Bot A's pending permit ID")
	}
	if _, claimed, _ := st.ClaimPendingPermitForBot(botA.ID, pmA.ID, "allowed"); !claimed {
		t.Fatal("Bot B hijacked Bot A's pending permit via cross-bot IDOR")
	}

	// 2. Empty OwnerOpenID MUST fail closed on card actions.
	var evAnon feishu.CardActionEvent
	evAnon.Operator.OpenID = "ou_stranger"
	evAnon.Action.Value = map[string]string{"action": "confirm_send", "id": cfNoOwner.ID}
	svc.handleCardAction(context.Background(), runnerNoOwner, evAnon)
	if _, claimed, _ := st.ClaimConfirmForBot(botNoOwner.ID, cfNoOwner.ID, "sent"); !claimed {
		t.Fatal("handleCardAction failed open when bot OwnerOpenID was empty")
	}
}

func TestOnFeishuPayloadRejectsMismatchedAppID(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	botA, err := st.UpsertBot(store.BotConfig{
		ID: "bot-a", Name: "Bot A", Enabled: true, AppID: "cli_mine", OwnerOpenID: "ou_owner",
	})
	if err != nil {
		t.Fatal(err)
	}
	cf, err := st.SaveConfirm(store.PendingConfirm{BotID: botA.ID, ChatID: "oc_1", Draft: "draft"})
	if err != nil {
		t.Fatal(err)
	}

	svc := New("0.1.19", nil)
	svc.store = st
	runner := &botRunner{botID: botA.ID, appID: botA.AppID, cfg: botA, chatCache: map[string]cachedChat{}}

	// Card action event carrying another app's header.app_id must be ignored.
	payload := []byte(fmt.Sprintf(`{
		"schema":"2.0",
		"header":{"event_id":"ev_bad_app","event_type":"card.action.trigger","app_id":"cli_other_app"},
		"event":{"operator":{"open_id":"ou_owner"},"action":{"value":{"action":"confirm_dismiss","id":%q}}}
	}`, cf.ID))
	res, err := svc.onFeishuPayload(context.Background(), runner, payload)
	if err != nil || res != nil {
		t.Fatalf("expected mismatched app_id event to be ignored silently, got res=%#v err=%v", res, err)
	}
	if _, ok, _ := st.ClaimConfirmForBot(botA.ID, cf.ID, "dismissed"); !ok {
		t.Fatal("mismatched app_id event unexpectedly resolved bot-a confirm")
	}
}

func TestServiceRunnerCfgConcurrentSyncNoRace(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 1, "msg": "test stop"})
	}))
	defer fakeFeishu.Close()

	svc := New("0.1.19", nil).WithFeishuClientFactory(func(appID, appSecret, domain string) *feishu.Client {
		return feishu.NewClient(appID, appSecret, domain).WithBaseURL(fakeFeishu.URL)
	})
	prog := svc.Program()
	if _, err := prog.Init(ctx, &ext.Init{
		InitializeParams: wire.InitializeParams{
			Extension: &wire.ExtensionInfo{ID: ExtensionID, Version: "0.1.19", DataDir: t.TempDir()},
			Secrets:   map[string]string{store.SecretKeyName: testRegHexKey},
		},
	}, nil); err != nil {
		t.Fatal(err)
	}

	cfg, err := svc.store.UpsertBot(store.BotConfig{
		ID: "race-bot", Name: "Race Bot", Enabled: true, AppID: "cli_race", AppSecret: "sec_race", Domain: "feishu",
	})
	if err != nil {
		t.Fatal(err)
	}
	svc.syncAllRunners()
	runner := svc.currentRunner("race-bot")
	if runner == nil {
		t.Fatal("expected running bot runner")
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			cfg.Name = "Race Bot " + string(rune('A'+i%26))
			_, _ = svc.store.UpsertBot(cfg)
			svc.syncAllRunners()
		}
	}()
	go func() {
		defer wg.Done()
		payload := []byte(`{"schema":"2.0","header":{"event_id":"e1","event_type":"im.message.receive_v1","app_id":"cli_race"},"event":{"message":{"message_id":"om_race"}}}`)
		for i := 0; i < 100; i++ {
			_, _ = svc.onFeishuPayload(ctx, runner, payload)
		}
	}()
	wg.Wait()
}

func TestPollerRestartDoesNotCorruptCancelHandle(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var beginSeq atomic.Int32
	var regSrv *httptest.Server
	regSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := beginSeq.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"device_code":               fmt.Sprintf("dev_%d", n),
			"user_code":                 fmt.Sprintf("UC%d", n),
			"verification_uri_complete": regSrv.URL + "/verify?code=1",
			"expires_in":                600,
			"interval":                  60,
		})
	}))
	defer regSrv.Close()

	svc := New("0.1.19", nil).
		WithRegistrar(feishu.NewRegistrar().WithHost(regSrv.URL)).
		WithUserOAuth(feishu.NewUserOAuthClient().WithHosts(regSrv.URL, regSrv.URL))
	prog := svc.Program()
	if _, err := prog.Init(ctx, &ext.Init{
		InitializeParams: wire.InitializeParams{
			Extension: &wire.ExtensionInfo{ID: ExtensionID, Version: "0.1.19", DataDir: t.TempDir()},
			Secrets:   map[string]string{store.SecretKeyName: testRegHexKey},
		},
	}, nil); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.store.UpsertBot(store.BotConfig{ID: "reg-bot", Name: "Reg Bot", AppID: "cli_1", AppSecret: "sec_1"}); err != nil {
		t.Fatal(err)
	}

	// Restart registration poller twice; poller #1 exiting must NOT delete poller #2's handle.
	if _, err := svc.StartRegistration(ctx, RegisterStartOpts{BotID: "reg-bot"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.StartRegistration(ctx, RegisterStartOpts{BotID: "reg-bot"}); err != nil {
		t.Fatal(err)
	}
	// Restart calendar auth poller twice too.
	if _, err := svc.StartCalendarAuth(ctx, "reg-bot"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.StartCalendarAuth(ctx, "reg-bot"); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 64; i++ {
		runtime.Gosched()
		svc.mu.Lock()
		hasReg := svc.regPollers["reg-bot"] != nil
		hasCal := svc.calAuthPollers["reg-bot"] != nil
		svc.mu.Unlock()
		if !hasReg {
			t.Fatal("stale poller #1 deleted active poller #2 from regPollers")
		}
		if !hasCal {
			t.Fatal("stale calendar poller #1 deleted active poller #2 from calAuthPollers")
		}
	}

	// CancelRegistration & CancelCalendarAuth must cleanly stop poller #2 and remove handles.
	if removed, err := svc.CancelRegistration(ctx, "reg-bot"); err != nil || !removed {
		t.Fatalf("CancelRegistration = (%v, %v)", removed, err)
	}
	if removed, err := svc.CancelCalendarAuth(ctx, "reg-bot"); err != nil || !removed {
		t.Fatalf("CancelCalendarAuth = (%v, %v)", removed, err)
	}
	svc.mu.Lock()
	if svc.regPollers["reg-bot"] != nil || svc.calAuthPollers["reg-bot"] != nil {
		t.Fatal("expected cancel to remove poller handles")
	}
	svc.mu.Unlock()
}

func TestMCPStrictDecodingAndConcurrentSingleflight(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var beginCalls atomic.Int32
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var regSrv *httptest.Server
	regSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := beginCalls.Add(1)
		if n == 1 {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"device_code":               "dev_sf",
			"user_code":                 "UCSF",
			"verification_uri_complete": regSrv.URL + "/verify?code=sf",
			"expires_in":                600,
			"interval":                  60,
		})
	}))
	defer regSrv.Close()

	svc := New("0.1.19", nil).WithRegistrar(feishu.NewRegistrar().WithHost(regSrv.URL))
	prog := svc.Program()
	if _, err := prog.Init(ctx, &ext.Init{
		InitializeParams: wire.InitializeParams{
			Extension: &wire.ExtensionInfo{ID: ExtensionID, Version: "0.1.19", DataDir: t.TempDir()},
			Secrets:   map[string]string{store.SecretKeyName: testRegHexKey},
		},
	}, nil); err != nil {
		t.Fatal(err)
	}
	mcpHandler := prog.Namespaces[ext.MCPToolsNamespace]

	// 1. Strict decoding: unknown fields rejected on both describe and do.
	badUpsertDesc, _ := json.Marshal(wire.MCPToolCallParams{
		Contribution: "feishubots_upsert_bot",
		Args:         wire.MCPToolArguments(`{"bot_id":"b1","app_secret":"sec_should_be_rejected"}`),
	})
	if _, err := mcpHandler(ctx, "describe", badUpsertDesc); err == nil {
		t.Fatal("expected describe feishubots_upsert_bot to reject unknown field app_secret")
	}
	badUpsertDo, _ := json.Marshal(wire.MCPToolDoParams{
		Contribution: "feishubots_upsert_bot",
		RequestID:    "req-bad-unknown",
		Args:         wire.MCPToolArguments(`{"bot_id":"b1","app_secret":"sec_should_be_rejected"}`),
	})
	if _, err := mcpHandler(ctx, "do", badUpsertDo); err == nil {
		t.Fatal("expected do feishubots_upsert_bot to reject unknown field app_secret")
	}

	// 2. Strict decoding: malformed JSON & trailing tokens rejected on read tools.
	badList, _ := json.Marshal(wire.MCPToolCallParams{
		Contribution: "feishubots_list",
		Args:         wire.MCPToolArguments(`{"bot_id": 123}`),
	})
	if _, err := mcpHandler(ctx, "call", badList); err == nil {
		t.Fatal("expected feishubots_list to reject malformed JSON args")
	}
	trailingList, _ := json.Marshal(wire.MCPToolCallParams{
		Contribution: "feishubots_list",
		Args:         wire.MCPToolArguments(`{}{}`),
	})
	if _, err := mcpHandler(ctx, "call", trailingList); err == nil {
		t.Fatal("expected feishubots_list to reject trailing JSON tokens")
	}

	// 3. Concurrent same-request_id executes only once, while differing args conflict immediately.
	doSame, _ := json.Marshal(wire.MCPToolDoParams{
		Contribution: "feishubots_register_start",
		RequestID:    "req-concurrent-1",
		Args:         wire.MCPToolArguments(`{"bot_id":"sf-bot"}`),
	})
	doDiff, _ := json.Marshal(wire.MCPToolDoParams{
		Contribution: "feishubots_register_start",
		RequestID:    "req-concurrent-1",
		Args:         wire.MCPToolArguments(`{"bot_id":"other-bot"}`),
	})

	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, errs[0] = mcpHandler(ctx, "do", doSame)
	}()
	<-entered

	// Concurrent differing args with same request_id must immediately fail with conflict.
	_, diffErr := mcpHandler(ctx, "do", doDiff)
	var extErr *ext.Error
	if !errors.As(diffErr, &extErr) || extErr.Code != "conflict" {
		close(release)
		wg.Wait()
		t.Fatalf("expected immediate conflict for concurrent differing args, got %v", diffErr)
	}

	// Concurrent identical args with same request_id must wait and coalesce.
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, errs[1] = mcpHandler(ctx, "do", doSame)
	}()

	// Let goroutine 2 enter wait state, then release leader.
	for i := 0; i < 16; i++ {
		runtime.Gosched()
	}
	close(release)
	wg.Wait()

	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("unexpected concurrent errors: %v", errs)
	}
	if got := beginCalls.Load(); got != 1 {
		t.Fatalf("concurrent same-request_id executed %d times, want 1", got)
	}

	// 4. FIFO receipt eviction keeps recent receipts instead of clearing all.
	for i := 0; i < maxWriteReceipts+5; i++ {
		raw, _ := json.Marshal(wire.MCPToolDoParams{
			Contribution: "feishubots_upsert_bot",
			RequestID:    wire.MCPToolRequestID(fmt.Sprintf("fifo-%04d", i)),
			Args:         wire.MCPToolArguments(`{"bot_id":"fifo-bot","name":"FIFO"}`),
		})
		if _, err := mcpHandler(ctx, "do", raw); err != nil {
			t.Fatalf("fifo upsert %d failed: %v", i, err)
		}
	}
	svc.mu.Lock()
	_, hasNewest := svc.receipts[fmt.Sprintf("fifo-%04d", maxWriteReceipts+4)]
	_, hasOldest := svc.receipts["fifo-0000"]
	receiptCount := len(svc.receipts)
	svc.mu.Unlock()
	if !hasNewest || hasOldest || receiptCount != maxWriteReceipts {
		t.Fatalf("FIFO receipt eviction failed: hasNewest=%v hasOldest=%v count=%d", hasNewest, hasOldest, receiptCount)
	}
}

func TestUninitializedAndNilInputGuardsAndReInitDrain(t *testing.T) {
	// 1. Pre-init calls must return coded errors without panicking.
	uninit := New("0.1.19", nil)
	prog := uninit.Program()
	if _, err := prog.UI[ExtensionID].Render(context.Background(), nil); err == nil {
		t.Fatal("expected pre-init Render error")
	}
	if _, err := prog.UI[ExtensionID].Action(context.Background(), nil); err == nil {
		t.Fatal("expected nil UIRequest Action error")
	}
	listRaw, _ := json.Marshal(wire.MCPToolCallParams{Contribution: "feishubots_list", Args: wire.MCPToolArguments(`{}`)})
	if _, err := prog.Namespaces[ext.MCPToolsNamespace](context.Background(), "call", listRaw); err == nil {
		t.Fatal("expected pre-init MCP tool error")
	}

	// 2. init with nil *ext.Init must not panic (falls back to env data dir).
	t.Setenv("PERSONA_EXTENSION_DATA", t.TempDir())
	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	if _, err := prog.Init(ctx1, nil, nil); err != nil {
		t.Fatalf("init(nil) with env data dir failed: %v", err)
	}

	// Capture generation-1 context, then re-init with generation-2 context.
	uninit.mu.Lock()
	gen1Ctx := uninit.ctx
	uninit.mu.Unlock()
	if gen1Ctx == nil || gen1Ctx.Err() != nil {
		t.Fatal("expected live gen1Ctx after first init")
	}

	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	if _, err := prog.Init(ctx2, &ext.Init{
		InitializeParams: wire.InitializeParams{
			Extension: &wire.ExtensionInfo{ID: ExtensionID, Version: "0.1.19", DataDir: t.TempDir()},
			Secrets:   map[string]string{store.SecretKeyName: testRegHexKey},
		},
	}, nil); err != nil {
		t.Fatalf("second init failed: %v", err)
	}
	if gen1Ctx.Err() == nil {
		t.Fatal("re-init did not cancel prior generation context")
	}
}

func TestDedupeBoundedAndExpiresEntries(t *testing.T) {
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	svc := New("0.1.19", nil)
	svc.nowFn = func() time.Time { return now }

	if !svc.dedupe("bot:join:oc_1") {
		t.Fatal("first key must be admitted")
	}
	if svc.dedupe("bot:join:oc_1") {
		t.Fatal("duplicate within TTL must be suppressed")
	}

	// After TTL, key expires and is admitted again (e.g. bot re-added to group).
	now = now.Add(dedupeTTL + time.Second)
	if !svc.dedupe("bot:join:oc_1") {
		t.Fatal("expired key must be admitted again after TTL")
	}

	// Burst exceeding maxSeenMsg within TTL must stay strictly bounded.
	for i := 0; i < maxSeenMsg+500; i++ {
		if !svc.dedupe(fmt.Sprintf("bot:msg:%d", i)) {
			t.Fatalf("distinct key %d unexpectedly deduplicated", i)
		}
	}
	svc.mu.Lock()
	size := len(svc.seenMsg)
	svc.mu.Unlock()
	if size > maxSeenMsg {
		t.Fatalf("seenMsg grew unbounded to %d (> %d)", size, maxSeenMsg)
	}
}

func TestUIViewSchemaBoundsLongPromptsAndHighCardinality(t *testing.T) {
	svc, page, ctx := newTestUIService(t, "")

	// 1. Bot with valid 3000-rune prompts (within manifest limits, above 2000-rune View Field limit).
	longPrompt := strings.Repeat("你", 3000)
	longSummary := strings.Repeat("摘", 3000)
	longRulePrompt := strings.Repeat("规", 3000)
	if _, err := svc.store.UpsertBot(store.BotConfig{
		ID:           "long-prompt-bot",
		Name:         "Long Prompt Bot",
		SystemPrompt: longPrompt,
		Rules: []store.TriggerRule{
			{ID: "r-long", Name: "Long Rule", ChatID: "*", Mode: store.ModeTriage, Enabled: true, Prompt: longRulePrompt},
		},
		Meeting: store.MeetingConfig{
			SummaryPrompt: longSummary,
		},
	}); err != nil {
		t.Fatal(err)
	}

	view, err := page.Render(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			State:        ext.EncodeState(pageState{Tab: tabBot, BotID: "long-prompt-bot", RuleID: "r-long"}),
		},
	})
	if err != nil {
		t.Fatalf("render failed: %v", err)
	}
	assertValidSplitView(t, view)

	// Saving the UI form with blank prompt fields must preserve >2000-rune prompts instead of wiping them.
	if _, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			Action:       "save_bot",
			State:        view.State,
			Values: map[string]string{
				"bot_id":        "long-prompt-bot",
				"name":          "Long Prompt Bot Renamed",
				"system_prompt": "",
			},
		},
	}); err != nil {
		t.Fatalf("save_bot action failed: %v", err)
	}
	if _, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			Action:       "save_bot_meeting",
			State:        view.State,
			Values: map[string]string{
				"bot_id":                 "long-prompt-bot",
				"meeting_summary_prompt": "",
			},
		},
	}); err != nil {
		t.Fatalf("save_bot_meeting action failed: %v", err)
	}
	if _, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			Action:       "save_rule",
			State:        view.State,
			Values: map[string]string{
				"bot_id":      "long-prompt-bot",
				"rule_id":     "r-long",
				"rule_chat":   "*",
				"rule_mode":   store.ModeTriage,
				"rule_prompt": "",
			},
		},
	}); err != nil {
		t.Fatalf("save_rule action failed: %v", err)
	}

	reloaded, _ := svc.store.GetBot("long-prompt-bot")
	if reloaded.SystemPrompt != longPrompt {
		t.Fatalf("overlong SystemPrompt lost on UI save: len=%d", len([]rune(reloaded.SystemPrompt)))
	}
	if reloaded.Meeting.SummaryPrompt != longSummary {
		t.Fatalf("overlong SummaryPrompt lost on UI save: len=%d", len([]rune(reloaded.Meeting.SummaryPrompt)))
	}
	if len(reloaded.Rules) != 1 || reloaded.Rules[0].Prompt != longRulePrompt {
		t.Fatalf("overlong rule prompt lost on UI save: %+v", reloaded.Rules)
	}

	// 2. High-cardinality store (260 bots + 160 rules on selected bot) stays <= 300 components and keeps selected bot visible.
	var lastBotID string
	for i := 0; i < 260; i++ {
		lastBotID = fmt.Sprintf("zbot-%03d", i)
		rules := make([]store.TriggerRule, 0)
		if i == 259 {
			for r := 0; r < 160; r++ {
				rules = append(rules, store.TriggerRule{
					ID:      fmt.Sprintf("rule-%03d", r),
					ChatID:  "*",
					Mode:    store.ModeTriage,
					Enabled: true,
				})
			}
		}
		if _, err := svc.store.UpsertBot(store.BotConfig{ID: lastBotID, Name: "Bot " + lastBotID, Rules: rules}); err != nil {
			t.Fatal(err)
		}
	}
	viewMany, err := page.Render(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			State:        ext.EncodeState(pageState{Tab: tabBot, BotID: lastBotID, RuleID: "rule-159"}),
		},
	})
	if err != nil {
		t.Fatalf("render high-cardinality view failed: %v", err)
	}
	assertValidSplitView(t, viewMany)
	if findComponentByKey(viewMany, "side-bot-"+lastBotID) == nil {
		t.Fatalf("expected selected bot %s to stay visible in truncated sidebar", lastBotID)
	}
	if findComponentByKey(viewMany, "rule-row-"+lastBotID+"-rule-159") == nil {
		t.Fatalf("expected editing rule-159 to stay visible in truncated rules list")
	}
}

func TestGroupErrorCardSanitizesSecretsAndPaths(t *testing.T) {
	var sentCard string
	fakeHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`internal error reading /home/alice/secret.env api_key=supersecretvalue999`))
	}))
	defer fakeHub.Close()

	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case strings.HasSuffix(r.URL.Path, "/reply"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			sentCard, _ = body["content"].(string)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"message_id": "om_r"}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	defer fakeFeishu.Close()

	st, _ := store.Open(t.TempDir())
	botCfg, _ := st.UpsertBot(store.BotConfig{ID: "err-bot", Name: "Err Bot", Enabled: true, AppID: "cli_e"})
	svc := New("0.1.19", nil)
	svc.store = st
	svc.hub = hub.New(fakeHub.URL, "hub-secret-token")
	runner := &botRunner{cfg: botCfg, client: feishu.NewClient("cli_e", "sec_e", "feishu").WithBaseURL(fakeFeishu.URL), chatCache: map[string]cachedChat{}}

	var ev feishu.MessageEvent
	ev.Message.MessageID = "om_grp_err"
	ev.Message.ChatID = "oc_group_1"
	ev.Message.ChatType = "group"
	svc.runInteractiveTurn(botCfg, runner, ev, "hello")

	if strings.Contains(sentCard, "/home/alice") || strings.Contains(sentCard, "supersecretvalue999") {
		t.Fatalf("group error card leaked local path or secret: %s", sentCard)
	}
}

// TestPropertyServiceConcurrencyAndUIViewInvariants is a bounded seeded property
// test exercising concurrent runner syncs, event/card handling, MCP idempotency,
// dedupe bounds, and randomized UI view schema compliance with anti-vacuity gates.
func TestPropertyServiceConcurrencyAndUIViewInvariants(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 1, "msg": "offline"})
	}))
	defer fakeFeishu.Close()

	svc := New("0.1.19", nil).WithFeishuClientFactory(func(appID, appSecret, domain string) *feishu.Client {
		return feishu.NewClient(appID, appSecret, domain).WithBaseURL(fakeFeishu.URL)
	})
	prog := svc.Program()
	if _, err := prog.Init(ctx, &ext.Init{
		InitializeParams: wire.InitializeParams{
			Extension: &wire.ExtensionInfo{ID: ExtensionID, Version: "0.1.19", DataDir: t.TempDir()},
			Secrets:   map[string]string{store.SecretKeyName: testRegHexKey},
		},
	}, nil); err != nil {
		t.Fatal(err)
	}
	mcpHandler := prog.Namespaces[ext.MCPToolsNamespace]
	page := prog.UI[ExtensionID]

	const secretMarker = "sec_prop_never_leak_999"
	botIDs := []string{"prop-a", "prop-b", "prop-c", "prop-d"}
	for i, id := range botIDs {
		if _, err := svc.store.UpsertBot(store.BotConfig{
			ID:           id,
			Name:         "Prop " + id,
			Enabled:      i%2 == 0,
			AppID:        "cli_" + id,
			AppSecret:    secretMarker,
			OwnerOpenID:  "ou_owner_" + id,
			SystemPrompt: strings.Repeat("P", 2200*(i%2)),
		}); err != nil {
			t.Fatal(err)
		}
	}
	svc.syncAllRunners()

	var (
		upsertOps     atomic.Int32
		syncOps       atomic.Int32
		payloadOps    atomic.Int32
		uiRenderOps   atomic.Int32
		mcpConflictOp atomic.Int32
		dedupeOps     atomic.Int32
	)

	const workers = 6
	const steps = 35
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			rng := rand.New(rand.NewPCG(uint64(442750+workerID), uint64(workerID+11)))
			for s := 0; s < steps; s++ {
				botID := botIDs[rng.IntN(len(botIDs))]
				switch rng.IntN(6) {
				case 0: // MCP upsert with deterministic prompt sizes (including >2000 runes)
					promptLen := 100
					if rng.IntN(3) == 0 {
						promptLen = 2500
					}
					reqID := fmt.Sprintf("prop-req-%d-%d", workerID, s)
					argsJSON, _ := json.Marshal(upsertBotToolInput{
						BotID:        botID,
						Name:         ptrStr(fmt.Sprintf("Bot %s v%d", botID, s)),
						SystemPrompt: ptrStr(strings.Repeat("x", promptLen)),
					})
					doRaw, _ := json.Marshal(wire.MCPToolDoParams{
						Contribution: "feishubots_upsert_bot",
						RequestID:    wire.MCPToolRequestID(reqID),
						Args:         wire.MCPToolArguments(argsJSON),
					})
					res, err := mcpHandler(ctx, "do", doRaw)
					if err != nil {
						t.Errorf("worker %d upsert failed: %v", workerID, err)
						return
					}
					if strings.Contains(res.(wire.MCPToolCallResult).Text, secretMarker) {
						t.Errorf("MCP upsert output leaked secret")
						return
					}
					upsertOps.Add(1)
					// Replay same reqID with conflicting args -> must reject with conflict.
					conflictArgs, _ := json.Marshal(upsertBotToolInput{BotID: botID, Name: ptrStr("conflict")})
					conflictRaw, _ := json.Marshal(wire.MCPToolDoParams{
						Contribution: "feishubots_upsert_bot",
						RequestID:    wire.MCPToolRequestID(reqID),
						Args:         wire.MCPToolArguments(conflictArgs),
					})
					if _, cerr := mcpHandler(ctx, "do", conflictRaw); cerr != nil {
						mcpConflictOp.Add(1)
					} else {
						t.Errorf("worker %d: expected conflict on reused request_id %s", workerID, reqID)
						return
					}
				case 1: // runner resync
					svc.syncAllRunners()
					syncOps.Add(1)
				case 2: // event payload dispatch (valid & mismatched app_id)
					if r := svc.currentRunner(botID); r != nil {
						appID := "cli_" + botID
						if rng.IntN(2) == 0 {
							appID = "cli_wrong_app"
						}
						payload := []byte(fmt.Sprintf(`{"schema":"2.0","header":{"event_id":"ev-%d-%d","event_type":"card.action.trigger","app_id":%q},"event":{"operator":{"open_id":"ou_intruder"},"action":{"value":{"action":"confirm_send","id":"cf_missing"}}}}`, workerID, s, appID))
						_, _ = svc.onFeishuPayload(ctx, r, payload)
						payloadOps.Add(1)
					}
				case 3: // UI render across tabs and validate schema + no secret leak
					tabs := []pageState{
						{Tab: tabSettings},
						{Tab: tabNew, NewMode: newModeQuick},
						{Tab: tabNew, NewMode: newModeManual},
						{Tab: tabBot, BotID: botID},
					}
					chosen := tabs[rng.IntN(len(tabs))]
					v, err := page.Render(ctx, &ext.UIRequest{
						UIParams: wire.UIParams{Contribution: ExtensionID, State: ext.EncodeState(chosen)},
					})
					if err != nil {
						t.Errorf("worker %d renderUI failed: %v", workerID, err)
						return
					}
					rawView, _ := json.Marshal(v)
					if err := exttest.CheckView(rawView, false); err != nil {
						t.Errorf("worker %d CheckView failed for state %+v: %v", workerID, chosen, err)
						return
					}
					if strings.Contains(string(rawView), secretMarker) {
						t.Errorf("UI view leaked secret")
						return
					}
					uiRenderOps.Add(1)
				case 4: // MCP list secret redaction check
					listRaw, _ := json.Marshal(wire.MCPToolCallParams{Contribution: "feishubots_list", Args: wire.MCPToolArguments(`{}`)})
					res, err := mcpHandler(ctx, "call", listRaw)
					if err != nil {
						t.Errorf("worker %d list failed: %v", workerID, err)
						return
					}
					if strings.Contains(res.(wire.MCPToolCallResult).Text, secretMarker) {
						t.Errorf("feishubots_list leaked secret")
						return
					}
				case 5: // dedupe pressure
					_ = svc.dedupe(fmt.Sprintf("prop:msg:%d:%d", workerID, s))
					dedupeOps.Add(1)
				}
			}
		}(w)
	}
	wg.Wait()

	// Anti-vacuity assertions.
	if upsertOps.Load() < 10 || syncOps.Load() < 10 || uiRenderOps.Load() < 10 || mcpConflictOp.Load() < 10 || dedupeOps.Load() < 10 || payloadOps.Load() < 5 {
		t.Fatalf("anti-vacuity failed: upserts=%d syncs=%d payloads=%d uiRenders=%d conflicts=%d dedupes=%d",
			upsertOps.Load(), syncOps.Load(), payloadOps.Load(), uiRenderOps.Load(), mcpConflictOp.Load(), dedupeOps.Load())
	}

	svc.mu.Lock()
	if len(svc.seenMsg) > maxSeenMsg {
		t.Fatalf("seenMsg exceeded bound: %d > %d", len(svc.seenMsg), maxSeenMsg)
	}
	if len(svc.receipts) > maxWriteReceipts {
		t.Fatalf("receipts exceeded bound: %d > %d", len(svc.receipts), maxWriteReceipts)
	}
	svc.mu.Unlock()
}

func ptrStr(s string) *string { return &s }
