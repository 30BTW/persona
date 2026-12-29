//go:build !assistant_shard || assistant_channels_ext

package integration

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistantshare"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type ownerStore struct {
	recoveryStore
	receipts chan db.AssistantShareReceipt
}

func (s *ownerStore) PutAssistantShareReceipt(_ context.Context, r db.AssistantShareReceipt) error {
	s.receipts <- r
	return nil
}

type ownerHub struct{ *replyImagesHub }

func (h ownerHub) AppCall(ctx context.Context, call assistant.AppCall) (json.RawMessage, error) {
	if call.AppID == assistant.AppFeishu && call.Method == assistantwire.FeishuStatusGet {
		return json.Marshal(assistantwire.FeishuStatus{
			Ready: true, Enabled: true, Owner: "ou_owner", Chats: []string{"oc_group"},
			Features:       assistantwire.FeishuFeatures{Main: true},
			TopicTodoModes: map[string]assistantwire.TopicTodoMode{"oc_group": assistantwire.TopicAnswerOnly},
		})
	}
	return h.replyImagesHub.AppCall(ctx, call)
}

func ownerService(t *testing.T, id string) (*assistant.Service, *ownerStore, ownerHub) {
	t.Helper()
	store := &ownerStore{receipts: make(chan db.AssistantShareReceipt, 10)}
	store.settled = make(chan db.ChannelAdmission, 1)
	seedSettings(t, &store.ChannelStore)
	h := ownerHub{newReplyImagesHub("local", t.TempDir(), "assistant", channel.KindIM)}
	s := assistant.New(assistant.Options{Hub: h, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})
	t.Cleanup(s.Close)
	t.Cleanup(func() {
		if err := s.ChannelUnbound(context.Background(), assistant.ChannelUnbound{Channel: id}); err != nil {
			t.Error(err)
		}
	})
	return s, store, h
}

func TestFeishuTopicOwnerReceipt(t *testing.T) {
	skipWithoutLarkModule(t)
	s, store, hub := ownerService(t, channel.Feishu)
	// The module processes events in arrival order. The last message is the barrier for the rejected senders.
	for _, tc := range []struct{ id, sender, kind string }{
		{"om_member", "ou_member", "user"},
		{"om_unknown", "", "user"},
		{"om_untyped", "ou_owner", ""},
		{"om_app", "ou_owner", "app"},
		{"om_verified", "ou_owner", "user"},
	} {
		var ev botcard.MessageEvent
		ev.Sender.SenderID.OpenID, ev.Sender.SenderType = tc.sender, tc.kind
		ev.Message.MessageID, ev.Message.ChatID, ev.Message.ThreadID = tc.id, "oc_group", "omt_topic"
		ev.Message.ChatType, ev.Message.MessageType = "group", "text"
		ev.Message.Content = `{"text":"Check the release notes."}`
		raw, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.FeishuMessage(t.Context(), assistant.FeishuMessage{Event: raw}); err != nil {
			t.Fatal(err)
		}
	}
	if !eventually(t, 10*time.Second, func() bool {
		var saved struct{ Runs []channel.Run }
		_, err := store.Setting(t.Context(), "channels.state", &saved)
		return err == nil && len(saved.Runs) == 1 && saved.Runs[0].ReplyTo == "om_verified"
	}) {
		t.Fatal("the verified topic turn did not reach the conversation")
	}
	if len(store.receipts) != 1 {
		t.Fatalf("got %d owner receipts, want one", len(store.receipts))
	}
	r := <-store.receipts
	if r.ClientMsgID != channel.ClientMsgID(channel.Feishu, "om_verified") || r.SessionID != "m1" || r.OwnerTypedText != "Check the release notes." {
		t.Fatalf("unexpected topic receipt: %+v", r)
	}
	hub.mu.Lock()
	defer hub.mu.Unlock()
	var sends []proto.Item
	for _, call := range hub.deviceCalls {
		if call.Method == assistantwire.DeviceSessionSendOnce {
			var item proto.Item
			if err := json.Unmarshal(call.Params, &item); err != nil {
				t.Fatal(err)
			}
			sends = append(sends, item)
		}
	}
	if len(sends) != 1 || sends[0].ClientMsgID != r.ClientMsgID {
		t.Fatalf("unexpected topic sends: %+v", sends)
	}
	it := sends[0]
	it.Role, it.Kind = "user", proto.KindText
	msg, ok := conversationhistory.MessageWithReceipts(it, conversationhistory.NewOwnerReceipts([]db.AssistantShareReceipt{r}), false)
	if !ok || msg.Origin != "human_direct" || msg.SenderKind != "human" || msg.Text != r.OwnerTypedText {
		t.Fatalf("unexpected topic projection: %+v", msg)
	}
}

func TestPluginOwnerReceiptRequiresExplicitAttestation(t *testing.T) {
	for _, tc := range []struct {
		name, target, key string
		owner             *bool
	}{
		{"legacy start", "new", "", nil},
		{"legacy send", "main", "", nil},
		{"verified start", "new", assistantshare.FirstTurnReceiptKey, new(true)},
		{"verified send", "main", channel.ClientMsgID("examplechat", "request"), new(true)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, store, _ := ownerService(t, "examplechat")
			raw, err := json.Marshal(channel.Message{ID: "request", Text: "Review the draft.", Owner: tc.owner, TargetOverride: &channel.Target{Kind: tc.target}})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.ChannelReceive(t.Context(), assistant.ChannelReceive{Channel: "examplechat", Message: raw}); err != nil {
				t.Fatal(err)
			}
			select {
			case row := <-store.settled:
				if row.State != assistantwire.ChannelDelivered {
					t.Fatalf("delivery failed: %s", row.State)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("delivery did not settle")
			}
			select {
			case r := <-store.receipts:
				if tc.key == "" || r.ClientMsgID != tc.key {
					t.Fatalf("unexpected owner receipt: %+v", r)
				}
			default:
				if tc.key != "" {
					t.Fatalf("missing owner receipt for %s", tc.key)
				}
			}
		})
	}
}
