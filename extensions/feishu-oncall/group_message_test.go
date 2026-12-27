package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGroupMentionFromLarkCLI(t *testing.T) {
	cfg := defaultExtConfig()
	cfg.DataDir = t.TempDir()
	cfg.AllowedChatIDs = "oc_demo,oc_blocked"
	cfg.BlockedChatIDs = "oc_blocked"
	cfg.AppID = "cli_demo"
	cfg.BotName = "群助手"
	store, err := openOncallStore(filepath.Join(cfg.DataDir, "oncall.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	events := &fakeEventSender{}
	b := newFeishuBot(store, cfg, events)
	b.botOpenID = "ou_demo"
	b.disableConsumers = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b.Start(ctx)
	defer b.Stop()
	replies := make(chan string, 8)
	b.customLarkAPI = func(_ context.Context, method, path string, _ map[string]string, data map[string]any) (map[string]any, error) {
		if method == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/messages/") {
			return fixtureMessage(path, "oc_demo", ""), nil
		}

		if method == "POST" {
			replies <- fmt.Sprint(path, " ", data["reply_in_thread"])
			return map[string]any{"message_id": "om_card"}, nil
		}
		if path == "/open-apis/im/v1/messages" {
			return map[string]any{"items": []any{}}, nil
		}
		return map[string]any{"name": "演示群", "chat_mode": "group"}, nil
	}
	send := func(id, chat, mention, sender string) {
		t.Helper()
		msg := map[string]any{
			"message_id": id, "chat_id": chat, "chat_type": "group", "sender_type": sender, "sender_id": "ou_author",
			"content": "@_user_1 排查缓存", "message_type": "text",
			"mentions": []any{map[string]any{"id": mention, "name": cfg.BotName, "key": "@_user_1"}},
		}
		if err := b.HandleMessageEvent(ctx, msg); err != nil {
			t.Fatal(err)
		}
	}
	// Ignored: mentioning someone else, blocked chat, out-of-whitelist chat, unknown bot
	send("om_different", "oc_demo", "ou_other", "user")
	send("om_blocked", "oc_blocked", "cli_demo", "user")
	send("om_out", "oc_other", "cli_demo", "user")
	send("om_loop", "oc_demo", "cli_demo", "app")

	// Valid @bot mentions (both app_id and bot_open_id): redelivery deduped, zero preemptive cards/cases
	for i, mention := range []string{"cli_demo", "ou_demo"} {
		id := fmt.Sprintf("om_question_%d", i)
		send(id, "oc_demo", mention, "user")
		send(id, "oc_demo", mention, "user")
	}
	waitUntil(t, func() bool {
		events.mu.Lock()
		defer events.mu.Unlock()
		return len(events.events) == 2 && b.Status().ActiveRuns == 0
	})
	if total, _, err := store.CountCases(); err != nil || total != 0 || len(replies) != 0 {
		t.Fatalf("Entry B must not create cases/cards: cases=%d replies=%d err=%v", total, len(replies), err)
	}

	// Main Agent dispatches both questions -> replyCard sent with reply_in_thread=false and 2 Cases created
	skipEv := true
	for i := range 2 {
		id := fmt.Sprintf("om_question_%d", i)
		if _, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{
			ChatID: "oc_demo", MessageID: id, Text: "排查缓存", SkipPersonaEvent: &skipEv,
		}); err != nil {
			t.Fatalf("dispatch %s: %v", id, err)
		}
		select {
		case got := <-replies:
			if want := "/open-apis/im/v1/messages/" + id + "/reply false"; got != want {
				t.Fatalf("got %s, want %s", got, want)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("missing reply")
		}
		finishDispatched(t, b)
	}
	if total, _, err := store.CountCases(); err != nil || total != 2 || len(replies) != 0 {
		t.Fatalf("cases=%d extra replies=%d err=%v", total, len(replies), err)
	}
}

func TestAllGroupsWithoutPrivateMessages(t *testing.T) {
	cfg := defaultExtConfig()
	cfg.DataDir = t.TempDir()
	cfg.GroupMessagesOnly = true
	cfg.JoinDebounceMS = 1
	cfg.IncidentGroupsJSON = `{"oc_new":"","oc_blocked":""}`
	cfg.BlockedChatIDs = "oc_blocked"
	cfg.AppID = "cli_demo"
	store, err := openOncallStore(filepath.Join(cfg.DataDir, "oncall.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	events := &fakeEventSender{}
	b := newFeishuBot(store, cfg, events)
	defer b.Stop()
	ctx := context.Background()
	var postCount int
	b.customLarkAPI = func(_ context.Context, method, path string, _ map[string]string, _ map[string]any) (map[string]any, error) {
		if method == "POST" {
			postCount++
			return map[string]any{"message_id": "om_card"}, nil
		}
		if path == "/open-apis/im/v1/messages" {
			return map[string]any{"items": []any{map[string]any{
				"msg_type": "text", "body": map[string]any{"content": `{"text":"缓存异常"}`},
			}}}, nil
		}
		return map[string]any{"name": "测试群", "chat_mode": "group"}, nil
	}
	// Private / unknown chat_type ignored when GroupMessagesOnly=true
	for _, typ := range []string{"p2p", "", "unknown"} {
		err := b.HandleMessageEvent(ctx, map[string]any{
			"chat_type": typ, "chat_id": "oc_private", "message_id": "om_" + typ,
			"mentions": []any{map[string]any{"id": cfg.AppID}},
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	for _, chat := range []string{"oc_blocked", "oc_new"} {
		if err := b.HandleBotAddedEvent(ctx, map[string]any{"chat_id": chat, "name": "测试群"}); err != nil {
			t.Fatal(err)
		}
	}
	waitUntil(t, func() bool {
		events.mu.Lock()
		defer events.mu.Unlock()
		return len(events.events) == 1 && b.Status().ActiveRuns == 0
	})

	if err := b.HandleMessageEvent(ctx, map[string]any{
		"chat_type": "group", "chat_id": "oc_another", "message_id": "om_question",
		"content": "@_user_1 帮忙排查", "mentions": []any{map[string]any{"id": cfg.AppID, "key": "@_user_1"}},
	}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool {
		events.mu.Lock()
		defer events.mu.Unlock()
		return len(events.events) == 2 && b.Status().ActiveRuns == 0
	})
	events.mu.Lock()
	ev0, ev1 := events.events[0], events.events[1]
	events.mu.Unlock()
	if !strings.HasPrefix(ev0.Title, "[诊断助手入群]") || !strings.HasPrefix(ev1.Title, "[诊断助手触发]") {
		t.Fatalf("unexpected events: %+v / %+v", ev0.Title, ev1.Title)
	}
	if total, _, err := store.CountCases(); err != nil || total != 0 || postCount != 0 {
		t.Fatalf("Entry B must not create cases or post cards: cases=%d posts=%d err=%v", total, postCount, err)
	}
}
