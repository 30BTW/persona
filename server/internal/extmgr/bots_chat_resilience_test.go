package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/i18n"
)

type fakeResilienceBotClient struct {
	botport.Client

	appID  string
	domain string

	mu            sync.Mutex
	messageCalls  []string
	messageBudget []time.Duration
	messageFn     func(ctx context.Context, messageID string) ([]botcard.Item, error)
	userNameCalls []string
	userNameFn    func(ctx context.Context, openID string) (string, error)
}

func (f *fakeResilienceBotClient) AppID() string {
	if f.appID != "" {
		return f.appID
	}
	return "cli_resilience"
}

func (f *fakeResilienceBotClient) Domain() string {
	if f.domain != "" {
		return f.domain
	}
	return "https://open.example.test"
}

func (f *fakeResilienceBotClient) Message(ctx context.Context, messageID string) ([]botcard.Item, error) {
	f.mu.Lock()
	f.messageCalls = append(f.messageCalls, messageID)
	if deadline, ok := ctx.Deadline(); ok {
		f.messageBudget = append(f.messageBudget, time.Until(deadline))
	}
	fn := f.messageFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, messageID)
	}
	return nil, nil
}

func (f *fakeResilienceBotClient) UserName(ctx context.Context, openID string) (string, error) {
	f.mu.Lock()
	f.userNameCalls = append(f.userNameCalls, openID)
	fn := f.userNameFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, openID)
	}
	return "", nil
}

func (f *fakeResilienceBotClient) Send(_ context.Context, _, _, _, _, _ string) (string, error) {
	return "om_fake_send", nil
}

func (f *fakeResilienceBotClient) Reply(_ context.Context, _, _, _, _ string, _ bool) (string, error) {
	return "om_fake_reply", nil
}

func (f *fakeResilienceBotClient) messageCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.messageCalls)
}

func (f *fakeResilienceBotClient) userNameCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.userNameCalls)
}

func newResilienceHarness(t *testing.T, client *fakeResilienceBotClient, now *time.Time, lang *i18n.Lang) (*Manager, *fakeAssistant) {
	t.Helper()
	h := newTestManager(t)
	h.store = newBotStore()
	if lang != nil {
		h.opts.Lang = func() i18n.Lang { return *lang }
	}
	a := withAssistant(h)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	h.bots.mu.Lock()
	h.bots.loaded = true
	h.bots.base = ctx
	h.bots.api = client
	h.bots.set = FeishuBotSettings{
		Enabled:  true,
		AppID:    client.AppID(),
		Features: defaultBotFeatures,
		Owner: &BotOwner{
			OpenID: "ou_owner",
			ChatID: "oc_owner_dm",
			At:     now.UTC(),
		},
		TopicChats: []BotChat{
			{ChatID: "oc_topic_1", At: now.UTC()},
		},
	}
	h.bots.now = func() time.Time { return *now }
	h.bots.mu.Unlock()
	return h, a
}

func makeInboundMessageEvent(msgID, chatID, chatType, threadID, senderOpenID, createTime, text string) (botcard.MessageEvent, json.RawMessage) {
	var ev botcard.MessageEvent
	ev.Sender.SenderType = "user"
	ev.Sender.SenderID.OpenID = senderOpenID
	ev.Message.MessageID = msgID
	ev.Message.ChatID = chatID
	ev.Message.ChatType = chatType
	ev.Message.ThreadID = threadID
	ev.Message.CreateTime = createTime
	ev.Message.MessageType = "text"
	ev.Message.Content = textContent(text)
	raw, _ := json.Marshal(ev)
	return ev, raw
}

func dispatchBotMessageSync(t *testing.T, h *Manager, ev botcard.MessageEvent, raw json.RawMessage) {
	t.Helper()
	h.bots.mu.Lock()
	queued, claimed := h.bots.claimBotMessageLocked(ev)
	h.bots.mu.Unlock()
	if !claimed {
		t.Fatalf("claimBotMessageLocked(%s) = false, want true", ev.Message.MessageID)
	}
	done := make(chan struct{})
	h.botMessage(ev, raw, time.Now(), nil, done, queued)
	select {
	case <-done:
	default:
		t.Fatalf("botMessage(%s) returned without closing done", ev.Message.MessageID)
	}
}

func handedMessageIDs(a *fakeAssistant) []string {
	var ids []string
	for _, p := range a.got(assistantwire.MethodFeishuMessage) {
		var m struct {
			Event struct {
				Message struct {
					ID string `json:"message_id"`
				} `json:"message"`
			} `json:"event"`
		}
		_ = json.Unmarshal(p, &m)
		ids = append(ids, m.Event.Message.ID)
	}
	return ids
}

func TestLateRecalledMessageDroppedWhenDeleted(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

	t.Run("dm late deleted message is silently dropped and marked canceled", func(t *testing.T) {
		client := &fakeResilienceBotClient{
			messageFn: func(ctx context.Context, messageID string) ([]botcard.Item, error) {
				if _, ok := ctx.Deadline(); !ok {
					t.Error("expected timeout deadline on late recall check context")
				}
				return []botcard.Item{{MessageID: messageID, Deleted: true}}, nil
			},
		}
		h, a := newResilienceHarness(t, client, &now, nil)
		ev, raw := makeInboundMessageEvent(
			"om_late_deleted", "oc_owner_dm", "p2p", "", "ou_owner",
			strconv.FormatInt(now.Add(-61*time.Second).UnixMilli(), 10),
			"please run deployment",
		)
		dispatchBotMessageSync(t, h, ev, raw)

		if got := handedMessageIDs(a); len(got) != 0 {
			t.Fatalf("deleted late message was dispatched: %v", got)
		}
		if got := client.messageCallCount(); got != 1 {
			t.Fatalf("api.Message calls = %d, want 1", got)
		}
		client.mu.Lock()
		budget := client.messageBudget[0]
		client.mu.Unlock()
		if budget <= 0 || budget > botLateRecallTimeout {
			t.Fatalf("check context budget = %v, want in (0, %v]", budget, botLateRecallTimeout)
		}
		ref := botMessageReference(client, "ou_owner", "oc_owner_dm", "om_late_deleted")
		h.bots.mu.Lock()
		state := h.bots.recentMessages[ref]
		_, redeliverClaimed := h.bots.claimBotMessageLocked(ev)
		h.bots.mu.Unlock()
		if state != botMessageCanceled {
			t.Fatalf("recentMessages state = %v, want botMessageCanceled", state)
		}
		if redeliverClaimed {
			t.Fatal("redelivery of late deleted message was claimed again")
		}
	})

	t.Run("topic group late deleted message is silently dropped", func(t *testing.T) {
		client := &fakeResilienceBotClient{
			messageFn: func(_ context.Context, messageID string) ([]botcard.Item, error) {
				return []botcard.Item{{MessageID: messageID, Deleted: true}}, nil
			},
		}
		h, a := newResilienceHarness(t, client, &now, nil)
		ev, raw := makeInboundMessageEvent(
			"om_group_late_deleted", "oc_topic_1", "group", "omt_1", "ou_owner",
			strconv.FormatInt(now.Add(-2*time.Minute).UnixMilli(), 10),
			"recalled topic instruction",
		)
		dispatchBotMessageSync(t, h, ev, raw)

		if got := handedMessageIDs(a); len(got) != 0 {
			t.Fatalf("deleted late topic message was dispatched: %v", got)
		}
		if got := client.messageCallCount(); got != 1 {
			t.Fatalf("api.Message calls = %d, want 1", got)
		}
	})

	t.Run("merge_forward parent not dropped when only a child item is deleted", func(t *testing.T) {
		client := &fakeResilienceBotClient{
			messageFn: func(_ context.Context, messageID string) ([]botcard.Item, error) {
				return []botcard.Item{
					{MessageID: messageID, Deleted: false},
					{MessageID: "om_child_deleted", UpperMessageID: messageID, Deleted: true},
				}, nil
			},
		}
		h, a := newResilienceHarness(t, client, &now, nil)
		ev, raw := makeInboundMessageEvent(
			"om_mf_parent", "oc_owner_dm", "p2p", "", "ou_owner",
			strconv.FormatInt(now.Add(-90*time.Second).UnixMilli(), 10),
			"forwarded thread",
		)
		dispatchBotMessageSync(t, h, ev, raw)

		if got := handedMessageIDs(a); len(got) != 1 || got[0] != "om_mf_parent" {
			t.Fatalf("handed = %v, want [om_mf_parent]", got)
		}
	})
}

func TestLateRecalledMessageDroppedWhenMessageGone(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

	for _, code := range []int{230011, 230110} {
		t.Run(fmt.Sprintf("code_%d", code), func(t *testing.T) {
			client := &fakeResilienceBotClient{
				messageFn: func(_ context.Context, _ string) ([]botcard.Item, error) {
					return nil, &botcard.APIError{Op: "read message", Code: code, Msg: "message gone"}
				},
			}
			h, a := newResilienceHarness(t, client, &now, nil)
			ev, raw := makeInboundMessageEvent(
				fmt.Sprintf("om_gone_%d", code), "oc_owner_dm", "p2p", "", "ou_owner",
				strconv.FormatInt(now.Add(-90*time.Second).UnixMilli(), 10),
				"do not run",
			)
			dispatchBotMessageSync(t, h, ev, raw)

			if got := handedMessageIDs(a); len(got) != 0 {
				t.Fatalf("code %d late message was dispatched: %v", code, got)
			}
			if got := client.messageCallCount(); got != 1 {
				t.Fatalf("api.Message calls = %d, want 1", got)
			}
		})
	}
}

func TestLateRecalledMessageFailsOpenOnErrors(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

	origTimeout := botLateRecallTimeout
	botLateRecallTimeout = 30 * time.Millisecond
	t.Cleanup(func() { botLateRecallTimeout = origTimeout })

	cases := []struct {
		name string
		fn   func(ctx context.Context, messageID string) ([]botcard.Item, error)
	}{
		{
			name: "timeout",
			fn: func(ctx context.Context, _ string) ([]botcard.Item, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			},
		},
		{
			name: "http_500",
			fn: func(_ context.Context, _ string) ([]botcard.Item, error) {
				return nil, &botcard.APIError{Op: "read message", Code: 500, Msg: "internal server error"}
			},
		},
		{
			name: "http_403_no_permission",
			fn: func(_ context.Context, _ string) ([]botcard.Item, error) {
				return nil, errors.New("feishu read message: HTTP 403")
			},
		},
		{
			name: "scope_denied_99991672",
			fn: func(_ context.Context, _ string) ([]botcard.Item, error) {
				return nil, &botcard.APIError{Op: "read message", Code: 99991672, Msg: "Access denied"}
			},
		},
		{
			name: "empty_items",
			fn: func(_ context.Context, _ string) ([]botcard.Item, error) {
				return nil, nil
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := &fakeResilienceBotClient{messageFn: tc.fn}
			h, a := newResilienceHarness(t, client, &now, nil)
			msgID := "om_failopen_" + tc.name
			ev, raw := makeInboundMessageEvent(
				msgID, "oc_owner_dm", "p2p", "", "ou_owner",
				strconv.FormatInt(now.Add(-2*time.Minute).UnixMilli(), 10),
				"keep going",
			)
			dispatchBotMessageSync(t, h, ev, raw)

			if got := handedMessageIDs(a); len(got) != 1 || got[0] != msgID {
				t.Fatalf("handed = %v, want [%s]", got, msgID)
			}
			if got := client.messageCallCount(); got != 1 {
				t.Fatalf("api.Message calls = %d, want 1", got)
			}
		})
	}
}

func TestLateRecallCheckSkippedForRealtimeMessages(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name       string
		createTime string
	}{
		{
			name:       "fresh_1s_old",
			createTime: strconv.FormatInt(now.Add(-1*time.Second).UnixMilli(), 10),
		},
		{
			name:       "exact_60s_boundary",
			createTime: strconv.FormatInt(now.Add(-60*time.Second).UnixMilli(), 10),
		},
		{
			name:       "missing_create_time",
			createTime: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := &fakeResilienceBotClient{
				messageFn: func(_ context.Context, messageID string) ([]botcard.Item, error) {
					t.Fatalf("unexpected api.Message(%s) call for real-time message", messageID)
					return nil, nil
				},
			}
			h, a := newResilienceHarness(t, client, &now, nil)
			msgID := "om_live_" + tc.name
			ev, raw := makeInboundMessageEvent(
				msgID, "oc_owner_dm", "p2p", "", "ou_owner",
				tc.createTime,
				"hello now",
			)
			dispatchBotMessageSync(t, h, ev, raw)

			if got := handedMessageIDs(a); len(got) != 1 || got[0] != msgID {
				t.Fatalf("handed = %v, want [%s]", got, msgID)
			}
			if got := client.messageCallCount(); got != 0 {
				t.Fatalf("api.Message calls = %d, want 0", got)
			}
		})
	}
}

func TestBotNameTransientErrorsNotCachedAndRecover(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{name: "rate_limit_99991400", err: &botcard.APIError{Op: "user", Code: 99991400, Msg: "frequency limited"}},
		{name: "http_429", err: errors.New("feishu user: HTTP 429")},
		{name: "timeout", err: context.DeadlineExceeded},
		{name: "server_500", err: &botcard.APIError{Op: "user", Code: 500, Msg: "internal error"}},
		{name: "empty_name_without_error", err: nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
			lang := i18n.En
			failFirst := true
			client := &fakeResilienceBotClient{
				userNameFn: func(_ context.Context, openID string) (string, error) {
					if failFirst {
						failFirst = false
						return "", tc.err
					}
					return "Alice", nil
				},
			}
			h, _ := newResilienceHarness(t, client, &now, &lang)

			got1 := h.botName(context.Background(), client, "ou_colleague")
			if got1 != "Someone" {
				t.Fatalf("first botName = %q, want %q", got1, "Someone")
			}
			h.bots.mu.Lock()
			_, inPos := h.bots.names["ou_colleague"]
			_, inNeg := h.bots.nameMisses["ou_colleague"]
			h.bots.mu.Unlock()
			if inPos || inNeg {
				t.Fatalf("transient failure poisoned cache: pos=%t neg=%t", inPos, inNeg)
			}

			got2 := h.botName(context.Background(), client, "ou_colleague")
			if got2 != "Alice" {
				t.Fatalf("second botName = %q, want %q", got2, "Alice")
			}
			got3 := h.botName(context.Background(), client, "ou_colleague")
			if got3 != "Alice" {
				t.Fatalf("third botName = %q, want %q", got3, "Alice")
			}
			if calls := client.userNameCallCount(); calls != 2 {
				t.Fatalf("api.UserName calls = %d, want 2 (transient miss + recovered hit)", calls)
			}
		})
	}
}

func TestBotNameDefinitiveErrorsNegativeCacheAndTTLExpiry(t *testing.T) {
	for _, code := range []int{99992361, 41050, 41012, 40001} {
		t.Run(fmt.Sprintf("code_%d", code), func(t *testing.T) {
			now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
			lang := i18n.En
			allowSuccess := false
			client := &fakeResilienceBotClient{
				userNameFn: func(_ context.Context, _ string) (string, error) {
					if !allowSuccess {
						return "", &botcard.APIError{Op: "user", Code: code, Msg: "definitive contact error"}
					}
					return "Bob", nil
				},
			}
			h, _ := newResilienceHarness(t, client, &now, &lang)

			// First lookup triggers API error and enters bounded short-TTL negative cache.
			if got := h.botName(context.Background(), client, "ou_restricted"); got != "Someone" {
				t.Fatalf("first botName = %q, want %q", got, "Someone")
			}
			if calls := client.userNameCallCount(); calls != 1 {
				t.Fatalf("api.UserName calls = %d, want 1", calls)
			}

			// Within TTL, repeat lookups must hit negative cache with zero extra API calls.
			now = now.Add(botNameMissTTL - time.Second)
			if got := h.botName(context.Background(), client, "ou_restricted"); got != "Someone" {
				t.Fatalf("cached negative botName = %q, want %q", got, "Someone")
			}
			if calls := client.userNameCallCount(); calls != 1 {
				t.Fatalf("api.UserName calls inside TTL = %d, want 1", calls)
			}

			// After TTL expires, re-probe runs and succeeds, promoting the user into the positive cache.
			allowSuccess = true
			now = now.Add(2 * time.Second)
			if got := h.botName(context.Background(), client, "ou_restricted"); got != "Bob" {
				t.Fatalf("post-TTL botName = %q, want %q", got, "Bob")
			}
			if calls := client.userNameCallCount(); calls != 2 {
				t.Fatalf("api.UserName calls after TTL = %d, want 2", calls)
			}
			h.bots.mu.Lock()
			_, inNeg := h.bots.nameMisses["ou_restricted"]
			cachedName := h.bots.names["ou_restricted"]
			h.bots.mu.Unlock()
			if inNeg || cachedName != "Bob" {
				t.Fatalf("post-recovery cache state: inNeg=%t cachedName=%q", inNeg, cachedName)
			}
		})
	}
}

func TestBotNameCacheBoundsAndLocalizedFallback(t *testing.T) {
	t.Run("positive cache evicts oldest past cap", func(t *testing.T) {
		now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
		lang := i18n.En
		client := &fakeResilienceBotClient{
			userNameFn: func(_ context.Context, openID string) (string, error) {
				return "User " + openID, nil
			},
		}
		h, _ := newResilienceHarness(t, client, &now, &lang)

		total := botNamesCap + 25
		for i := 0; i < total; i++ {
			id := fmt.Sprintf("ou_pos_%d", i)
			if got := h.botName(context.Background(), client, id); got != "User "+id {
				t.Fatalf("botName(%s) = %q", id, got)
			}
		}
		h.bots.mu.Lock()
		nMap, nOrder := len(h.bots.names), len(h.bots.nameOrder)
		_, hasOldest := h.bots.names["ou_pos_0"]
		_, hasNewest := h.bots.names[fmt.Sprintf("ou_pos_%d", total-1)]
		h.bots.mu.Unlock()
		if nMap != botNamesCap || nOrder != botNamesCap {
			t.Fatalf("positive cache size = (%d, %d), want (%d, %d)", nMap, nOrder, botNamesCap, botNamesCap)
		}
		if hasOldest {
			t.Fatal("oldest entry ou_pos_0 was not evicted past cap")
		}
		if !hasNewest {
			t.Fatal("newest entry was evicted unexpectedly")
		}

		beforeCalls := client.userNameCallCount()
		_ = h.botName(context.Background(), client, fmt.Sprintf("ou_pos_%d", total-1))
		if client.userNameCallCount() != beforeCalls {
			t.Fatal("newest cached entry triggered unexpected API call")
		}
		_ = h.botName(context.Background(), client, "ou_pos_0")
		if client.userNameCallCount() != beforeCalls+1 {
			t.Fatal("evicted entry did not re-query API")
		}
	})

	t.Run("negative cache stays bounded at cap", func(t *testing.T) {
		now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
		lang := i18n.En
		client := &fakeResilienceBotClient{
			userNameFn: func(_ context.Context, _ string) (string, error) {
				return "", &botcard.APIError{Op: "user", Code: 41050, Msg: "not visible"}
			},
		}
		h, _ := newResilienceHarness(t, client, &now, &lang)

		total := botNameMissesCap + 25
		for i := 0; i < total; i++ {
			now = now.Add(time.Millisecond)
			_ = h.botName(context.Background(), client, fmt.Sprintf("ou_neg_%d", i))
		}
		h.bots.mu.Lock()
		nNeg := len(h.bots.nameMisses)
		_, hasOldest := h.bots.nameMisses["ou_neg_0"]
		_, hasNewest := h.bots.nameMisses[fmt.Sprintf("ou_neg_%d", total-1)]
		h.bots.mu.Unlock()
		if nNeg != botNameMissesCap {
			t.Fatalf("negative cache size = %d, want %d", nNeg, botNameMissesCap)
		}
		if hasOldest {
			t.Fatal("oldest negative entry ou_neg_0 was not evicted past cap")
		}
		if !hasNewest {
			t.Fatal("newest negative entry was evicted unexpectedly")
		}
	})

	t.Run("localized fallback avoids hardcoded Chinese across en ja zh-Hans", func(t *testing.T) {
		now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
		lang := i18n.En
		client := &fakeResilienceBotClient{
			userNameFn: func(_ context.Context, _ string) (string, error) {
				return "", &botcard.APIError{Op: "user", Code: 99992361, Msg: "cross app"}
			},
		}
		h, _ := newResilienceHarness(t, client, &now, &lang)
		h.hello.Store(&assistantwire.Hello{Owner: "Configured Owner"})

		for _, tc := range []struct {
			lang i18n.Lang
			want string
		}{
			{lang: i18n.En, want: i18n.T(i18n.En, "hub-bots_chat.meeting_someone")},
			{lang: i18n.Ja, want: i18n.T(i18n.Ja, "hub-bots_chat.meeting_someone")},
			{lang: i18n.ZhHans, want: i18n.T(i18n.ZhHans, "hub-bots_chat.meeting_someone")},
		} {
			lang = tc.lang
			got := h.botName(context.Background(), client, "ou_stranger")
			if got != tc.want {
				t.Fatalf("lang=%s botName = %q, want %q", tc.lang, got, tc.want)
			}
			if strings.Contains(got, "\u67d0\u4eba") {
				t.Fatalf("lang=%s returned hardcoded legacy fallback %q", tc.lang, got)
			}
		}
		// Language changes must reflect dynamically even while the negative cache entry is active.
		if calls := client.userNameCallCount(); calls != 1 {
			t.Fatalf("expected negative cache hit across language switches, got %d calls", calls)
		}

		// Owner lookup failure still falls back to the configured hub owner name.
		if got := h.botName(context.Background(), client, "ou_owner"); got != "Configured Owner" {
			t.Fatalf("owner fallback = %q, want %q", got, "Configured Owner")
		}
	})
}
