//go:build !assistant_shard || assistant_channels_ext

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	_ "github.com/nwverse/persona/server/internal/modules/all" // link the built-in Lark module
	"github.com/nwverse/persona/server/internal/proto"
)

const pluginGroupChat = "oc_plugin_group"

// A scheduled task with an explicit group destination must still reach that group once the Feishu channel is owned by
// an extension. The generic plugin mirror deliberately skips that group, so the Feishu route carrying ThreadChatID is
// the only path; it must not stand aside, degrade to a private copy or send twice.
func TestPluginOwnedFeishuStillDeliversScheduledGroupResult(t *testing.T) {
	items := []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Run the report",
			Source: &proto.MessageSource{Kind: proto.SourcePatrol}},
		{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Build passed"},
	}
	hub := newChannelReplyMirrorHub(items, false)
	hub.channelsViews = []channel.View{{
		ID: channel.Feishu, Name: "Feishu", Kind: channel.KindIM, Source: channel.SourcePlugin,
		Installed: true, Enabled: true, State: channel.StateConnected,
	}}
	hub.feishuSyncOn = true
	hub.feishuOwnerDM = "oc_owner_dm"
	hub.feishuChats = []string{"oc_owner_dm", pluginGroupChat}

	store := &platformtest.ChannelStore{}
	if err := store.PutSetting(t.Context(), "assistant", assistant.Settings{MachineID: machine, Main: "main"}); err != nil {
		t.Fatal(err)
	}
	task := schedule.Task{
		ID: "group-report", Title: "Group report", Prompt: "Report", Repeat: schedule.RepeatOnce,
		Enabled: true, Push: schedule.PushEvery, RunMachineID: machine, RunSessionID: session,
		Delivery: &assistantwire.TaskDelivery{Channel: channel.Feishu, ChatID: assistantwire.FeishuChatID(pluginGroupChat)},
	}
	raw, err := json.Marshal([]schedule.Task{task})
	if err != nil {
		t.Fatal(err)
	}
	store.SetRaw(schedule.TasksKey, raw)

	s := assistant.New(assistant.Options{
		Hub:   hub,
		Store: func() assistant.Store { return store },
		Logf:  func(string, ...any) {},
		ID:    "assistant",
	})
	t.Cleanup(s.Close)

	s.TurnEnded(context.Background(), assistant.SessionRef{MachineID: machine, SessionID: session})

	waitUntil(t, "the group card is posted once", func() bool {
		posts := hub.snapshotFeishuPosts()
		return len(posts) == 1 && posts[0]["chat_id"] == pluginGroupChat
	})
	for _, send := range hub.sendsByChannel(channel.Feishu) {
		if send["channel"] == channel.Feishu {
			t.Fatalf("the generic plugin mirror must not send the explicit group as a private copy: %+v", send)
		}
	}
	if posts := hub.snapshotFeishuPosts(); len(posts) != 1 || posts[0]["chat_id"] != pluginGroupChat {
		t.Fatalf("exactly one group post expected, got %+v", posts)
	}
}

// deliverBackend builds a real Service whose Feishu channel is plugin-owned and returns its c5c2 Deliver backend.
func deliverBackend(t *testing.T, hub *channelReplyMirrorHub) (*assistant.Service, interface {
	Deliver(context.Context, meetingbook.DeliverRequest) (meetingbook.DeliverResult, error)
}) {
	t.Helper()
	store := &platformtest.ChannelStore{}
	if err := store.PutSetting(t.Context(), "assistant", assistant.Settings{MachineID: machine, Main: "main"}); err != nil {
		t.Fatal(err)
	}
	prefs, err := json.Marshal(map[string]any{
		channel.Feishu: map[string]any{"features": map[string]bool{channel.FeaturePushes: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	store.SetRaw("channels", prefs)
	s := assistant.New(assistant.Options{
		Hub:   hub,
		Store: func() assistant.Store { return store },
		Logf:  func(string, ...any) {},
		ID:    "assistant",
	})
	t.Cleanup(s.Close)
	bridge, ok := s.RecordingBridge().(interface{ HostC5c2Port() any })
	if !ok {
		t.Fatalf("recording bridge does not expose HostC5c2Port: %T", s.RecordingBridge())
	}
	backend, ok := bridge.HostC5c2Port().(interface {
		Deliver(context.Context, meetingbook.DeliverRequest) (meetingbook.DeliverResult, error)
	})
	if !ok {
		t.Fatalf("c5c2 port does not expose Deliver: %T", bridge.HostC5c2Port())
	}
	return s, backend
}

func pluginFeishuHub() *channelReplyMirrorHub {
	hub := newChannelReplyMirrorHub(nil, false)
	hub.failSend = map[string]error{}
	hub.channelsViews = []channel.View{
		{
			ID: channel.Feishu, Name: "Feishu", Kind: channel.KindIM, Source: channel.SourcePlugin,
			Installed: true, Enabled: true, State: channel.StateConnected,
			Capabilities: channel.Capabilities{Push: true, MaxText: 4000},
		},
		{
			ID: "otherchat", Name: "Other", Kind: channel.KindIM, Source: channel.SourcePlugin,
			Installed: true, Enabled: true, State: channel.StateConnected,
			Capabilities: channel.Capabilities{Push: true, MaxText: 4000},
		},
	}
	hub.channelPrefs = map[string]map[string]bool{
		channel.Feishu: {channel.FeaturePushes: true},
		"otherchat":    {channel.FeaturePushes: true},
	}
	return hub
}

func resultState(out meetingbook.DeliverResult, destination string) string {
	for _, r := range out.Results {
		if r.Destination == destination {
			return r.State
		}
	}
	return ""
}

// The first day-recap/minutes push carries both Feishu and generic channels. Under plugin ownership the native Feishu
// sender is skipped and the copy goes through the generic fan-out once: Feishu must be recorded sent when that channel
// took it, never as unknown (which would retry the recap for 24h) and never sent twice.
func TestPluginOwnedFeishuFirstPushReconcilesWithChannels(t *testing.T) {
	hub := pluginFeishuHub()
	_, backend := deliverBackend(t, hub)

	out, err := backend.Deliver(t.Context(), meetingbook.DeliverRequest{
		Kind:          meetingbook.DeliverDayRecap,
		OccurrenceKey: "day_recap_first",
		Title:         "Day recap",
		Body:          "Done today.",
		Destinations:  []string{meetingbook.DestinationFeishu, meetingbook.DestinationChannels},
	})
	if err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	if got := resultState(out, meetingbook.DestinationFeishu); got != "sent" {
		t.Fatalf("Feishu = %q, want sent once: %+v", got, out.Results)
	}
	if got := resultState(out, meetingbook.DestinationChannels); got != "sent" {
		t.Fatalf("channels = %q, want sent: %+v", got, out.Results)
	}
	if out.Unknown {
		t.Fatalf("the fan-out succeeded; no destination may be unknown: %+v", out.Results)
	}
	feishuSends := hub.sendsByChannel(channel.Feishu)
	if len(feishuSends) != 1 {
		t.Fatalf("the plugin Feishu channel must take the copy exactly once, got %+v", feishuSends)
	}
	if posts := hub.snapshotFeishuPosts(); len(posts) != 0 {
		t.Fatalf("the native sender must not post under plugin ownership: %+v", posts)
	}
}

// If the generic fan-out cannot deliver the Feishu plugin channel, the held Feishu result becomes unknown (not a false
// sent), so the retry path keeps it outstanding.
func TestPluginOwnedFeishuFirstPushFailureIsUnknown(t *testing.T) {
	hub := pluginFeishuHub()
	hub.failSend[channel.Feishu] = errors.New("feishu plugin unavailable")
	_, backend := deliverBackend(t, hub)

	out, err := backend.Deliver(t.Context(), meetingbook.DeliverRequest{
		Kind:          meetingbook.DeliverDayRecap,
		OccurrenceKey: "day_recap_failed",
		Title:         "Day recap",
		Body:          "Done today.",
		Destinations:  []string{meetingbook.DestinationFeishu, meetingbook.DestinationChannels},
	})
	if err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	if got := resultState(out, meetingbook.DestinationFeishu); got != "unknown" {
		t.Fatalf("Feishu = %q, want unknown: %+v", got, out.Results)
	}
	if !out.Unknown {
		t.Fatalf("a failed Feishu plugin send must mark the aggregate unknown: %+v", out.Results)
	}
}

// A Feishu-only retry (RecapPushTook already holds the other channels) sends through the Feishu plugin channel alone,
// skipping every other plugin channel, and is recorded sent once it lands.
func TestPluginOwnedFeishuOnlyRetrySendsThroughPlugin(t *testing.T) {
	hub := pluginFeishuHub()
	_, backend := deliverBackend(t, hub)

	out, err := backend.Deliver(t.Context(), meetingbook.DeliverRequest{
		Kind:          meetingbook.DeliverDayRecap,
		OccurrenceKey: "day_recap_retry",
		Title:         "Day recap",
		Body:          "Done today.",
		Destinations:  []string{meetingbook.DestinationFeishu},
	})
	if err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	if got := resultState(out, meetingbook.DestinationFeishu); got != "sent" {
		t.Fatalf("Feishu retry = %q, want sent: %+v", got, out.Results)
	}
	if got := resultState(out, meetingbook.DestinationChannels); got != "" {
		t.Fatalf("the channels destination was not requested, got %q: %+v", got, out.Results)
	}
	feishuSends := hub.sendsByChannel(channel.Feishu)
	if len(feishuSends) != 1 {
		t.Fatalf("the Feishu plugin channel must receive exactly one retry copy, got %+v", feishuSends)
	}
	if other := hub.sendsByChannel("otherchat"); len(other) != 0 {
		t.Fatalf("a Feishu-only retry must not fan out to other channels: %+v", other)
	}
}

// A Feishu-only retry whose plugin send fails must stay unknown (so RecapPushTook does not mark Feishu delivered).
func TestPluginOwnedFeishuOnlyRetryFailureIsUnknown(t *testing.T) {
	hub := pluginFeishuHub()
	hub.failSend[channel.Feishu] = errors.New("feishu plugin refused")
	_, backend := deliverBackend(t, hub)

	out, err := backend.Deliver(t.Context(), meetingbook.DeliverRequest{
		Kind:          meetingbook.DeliverDayRecap,
		OccurrenceKey: "day_recap_retry_fail",
		Title:         "Day recap",
		Body:          "Done today.",
		Destinations:  []string{meetingbook.DestinationFeishu},
	})
	if err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	if got := resultState(out, meetingbook.DestinationFeishu); got != "unknown" {
		t.Fatalf("Feishu retry = %q, want unknown: %+v", got, out.Results)
	}
	if !out.Unknown {
		t.Fatalf("a failed Feishu retry must mark the aggregate unknown: %+v", out.Results)
	}
	if other := hub.sendsByChannel("otherchat"); len(other) != 0 {
		t.Fatalf("the failed retry must not fan out to other channels: %+v", other)
	}
}
