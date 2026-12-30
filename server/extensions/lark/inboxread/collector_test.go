package inboxread

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/formats"
	cli "github.com/nwverse/persona/server/extensions/lark/larkcli"
)

func TestInboxPollKeepsRulesGroupsAndDetectsOwnReply(t *testing.T) {
	c := inboxTestConnector(t, "inbox")
	moved, err := c.Poll(context.Background())
	if err != nil || !moved {
		t.Fatalf("poll = moved=%v err=%v", moved, err)
	}
	items := inboxThings(t, c)
	if len(items) != 3 {
		t.Fatalf("items = %#v", items)
	}
	group := items["larkcli:chat:oc_example_group:thread:omt_topic_one"]
	if group.Thread == "" || !strings.Contains(group.Context, "A second line") || group.Done != doneReplied {
		t.Fatalf("group item = %+v", group)
	}
	if dm := items["larkcli:chat:oc_example_dm"]; dm.Tier != "" || dm.Done != "" { // the Inbox triage tiers it
		t.Fatalf("direct item = %+v", dm)
	}
	if group.Kind != "mention" || group.Title != "Example Group" || len(group.Tags) != 2 ||
		group.Tags[0].Key != tagChat || group.Tags[0].Name != "Example Group" ||
		group.Tags[1].Key != tagSender || group.Tags[1].Value != "ou_example_peer" || group.Tags[1].Name != "Example Peer" {
		t.Fatalf("group title/tag changed = %+v", group)
	}
	// ReplyTo says where the reply goes, not which message it answers (Last does that)
	if group.ReplyTo != "由机器人（不是你本人）发到「Example Group」的这个话题里，群里的人都能看到" || group.Last == "" {
		t.Fatalf("topic reply_to = %q, last = %q", group.ReplyTo, group.Last)
	}
	if topic := items["larkcli:chat:oc_example_group:thread:omt_topic_two"]; topic.Thread == "" {
		t.Fatal("seeded topic reply was dropped")
	}
	if _, ok := items["larkcli:chat:oc_example_group:thread:omt_topic_three"]; ok {
		t.Fatal("unmentioned topic and own-only message entered the Inbox")
	}
}

func TestInboxP2PTitleUsesOtherSender(t *testing.T) {
	c := inboxTestConnector(t, "inbox_p2p")
	if _, err := c.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	items := inboxThings(t, c)
	dm, ok := items["larkcli:chat:oc_example_dm"]
	if !ok {
		t.Fatalf("direct item missing: %#v", items)
	}
	if dm.Kind != "dm" || dm.Title != "Example Peer" || len(dm.Tags) != 2 || dm.Tags[0].Name != "Example Peer" ||
		dm.Tags[1].Key != tagSender || dm.Tags[1].Value != "ou_example_peer" || dm.Tags[1].Name != "Example Peer" {
		t.Fatalf("direct title/tag = %+v", dm)
	}
	if dm.ReplyTo != "由机器人（不是你本人）发到「Example Peer」，会话里的人都能看到" {
		t.Fatalf("direct reply_to = %q", dm.ReplyTo)
	}
	if dm.Done != doneReplied {
		t.Fatalf("own reply was not observed = %+v", dm)
	}
}

// The bot of Persona's channel config can be a different app from the one bound to lark-cli (the user picked another
// lark-cli profile). Its replies in the owner's chat must not come back through Inbox as new conversations, which
// would wake a reply to its own message and loop; an ordinary user message still lands.
func TestInboxDropsChannelBotMessagesWhenLarkCLIIsBoundToAnotherApp(t *testing.T) {
	c := inboxTestConnector(t, "inbox_bot_loop")
	c.ownBotAppID = func(context.Context) string { return "cli_other" } // the channel bot; lark-cli is bound to cli_example
	if _, err := c.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	items := inboxThings(t, c)
	if _, ok := items["larkcli:chat:oc_example_other_dm"]; ok {
		t.Fatalf("channel bot message entered Inbox: %#v", items)
	}
	if _, ok := items["larkcli:chat:oc_example_bound_dm"]; ok {
		t.Fatalf("bound app message entered Inbox: %#v", items)
	}
	user, ok := items["larkcli:chat:oc_example_user_dm"]
	if !ok || user.Kind != "dm" {
		t.Fatalf("ordinary user message did not land: %#v", items)
	}
	c.inboxMu.Lock()
	_, seen := c.inboxSeen["om_example_other_app"]
	c.inboxMu.Unlock()
	if !seen {
		t.Fatal("channel bot message was not marked seen")
	}
}

func TestIsOwnAppMessage(t *testing.T) {
	bot := func(id, appID string) cli.Message {
		return cli.Message{Sender: cli.Sender{ID: id, AppID: appID, IDType: "app_id", SenderType: "app"}}
	}
	user := cli.Message{Sender: cli.Sender{ID: "cli_bot", SenderType: "user", IDType: "open_id"}}
	for name, tc := range map[string]struct {
		msg  cli.Message
		apps []string
		want bool
	}{
		"bound app":            {bot("cli_a", ""), []string{"cli_a", "cli_b"}, true},
		"channel bot":          {bot("cli_b", ""), []string{"cli_a", "cli_b"}, true},
		"channel bot by appid": {bot("", "cli_b"), []string{"cli_a", "cli_b"}, true},
		"foreign bot":          {bot("cli_c", ""), []string{"cli_a", "cli_b"}, false},
		"no own apps":          {bot("cli_a", ""), nil, false},
		"user with same id":    {user, []string{"cli_bot"}, false},
	} {
		if got := isOwnAppMessage(tc.msg, tc.apps); got != tc.want {
			t.Errorf("%s: isOwnAppMessage = %v, want %v", name, got, tc.want)
		}
	}
}

func TestInboxDropsBoundAppMessagesButKeepsOtherBots(t *testing.T) {
	c := inboxTestConnector(t, "inbox_bot_loop")
	moved, err := c.Poll(context.Background())
	if err != nil || !moved {
		t.Fatalf("poll = moved=%v err=%v", moved, err)
	}
	items := inboxThings(t, c)
	if _, ok := items["larkcli:chat:oc_example_bound_dm"]; ok {
		t.Fatalf("bound app message entered Inbox: %#v", items)
	}
	bot, ok := items["larkcli:chat:oc_example_other_dm"]
	if !ok || bot.Kind != "bot" || bot.Tier != "" { // triage decides, not a fixed tier
		t.Fatalf("other app bot = %+v", bot)
	}
	if bot.Tags[1].Key != tagSender || bot.Tags[1].Value != "cli_other" {
		t.Fatalf("other app sender tag = %+v", bot.Tags)
	}
	c.inboxMu.Lock()
	_, seen := c.inboxSeen["om_example_bound_app"]
	c.inboxMu.Unlock()
	if !seen {
		t.Fatal("bound app message was not marked seen")
	}
	moved, err = c.Poll(context.Background())
	if err != nil || moved {
		t.Fatalf("second poll = moved=%v err=%v", moved, err)
	}
}

func TestP2PTitleUsesChatPartnerWhenBatchHasOnlyOwnMessages(t *testing.T) {
	partner := json.RawMessage(`{"open_id":"ou_example_peer","name":"Example Partner","sender_type":"user"}`)
	group := &inboxGroup{chatID: "oc_example_dm", messages: []cli.Message{{
		MessageID: "om_example_mine", ChatID: "oc_example_dm", ChatType: "p2p", Sender: cli.Sender{ID: "ou_example_user", Name: "Example User"}, ChatPartner: partner,
	}}}
	if got := p2pTitle(group, nil, "ou_example_user"); got != "Example Partner" {
		t.Fatalf("title = %q", got)
	}
	// Only ids known: the title falls back to one, ReplyTo names no chat rather than an id
	unnamed := &inboxGroup{chatID: "oc_example_dm", messages: []cli.Message{{
		MessageID: "om_example_mine", ChatID: "oc_example_dm", ChatType: "p2p", Sender: cli.Sender{ID: "ou_example_user"},
		ChatPartner: json.RawMessage(`{"open_id":"ou_example_peer","sender_type":"user"}`),
	}}}
	if title, name := p2pTitle(unnamed, nil, "ou_example_user"), p2pName(unnamed, nil, "ou_example_user"); title != "ou_example_peer" || name != "" {
		t.Fatalf("title = %q, name = %q", title, name)
	}
	if got := replyTo("en", "", false); got != "sent by the bot, not as you, to this chat (everyone in it sees it)" {
		t.Fatalf("unnamed reply_to = %q", got)
	}
	if got := replyTo("en", "", true); got != "sent by the bot, not as you, into this topic (everyone in the chat sees it)" {
		t.Fatalf("unnamed topic reply_to = %q", got)
	}
}

func TestInboxCursorOverlapDedupAndPageCap(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "args.log")
	t.Setenv("LARKCLI_FAKE_LOG", logPath)
	c := inboxTestConnector(t, "inbox_pages")
	c.inboxPageLimit = 1
	if _, err := c.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	first := inboxThings(t, c)
	if len(first) != 1 {
		t.Fatalf("first page items = %d", len(first))
	}
	state := c.inboxStateForTests()
	if state.Cursor == "" {
		t.Fatal("cursor did not advance")
	}
	if _, err := c.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	second := inboxThings(t, c)
	if len(second) != 1 {
		t.Fatalf("overlap or capped page duplicated items: %#v", second)
	}
	b, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(b), "+messages-search") < 3 { // bounded seed plus one page per round
		t.Fatalf("search calls were not paged: %q", b)
	}
}

// The cursor stays inboxCursorOverlap behind the newest message, so one search indexes late is still searched for.
func TestInboxCursorKeepsIndexLagOverlap(t *testing.T) {
	c := inboxTestConnector(t, "inbox")
	if _, err := c.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The newest search result is 12:06.
	if got, want := c.inboxStateForTests().Cursor, "2030-01-01T11:56:00Z"; got != want {
		t.Fatalf("cursor = %q, want %q", got, want)
	}
}

// A direct message search has not indexed yet comes in from the chat's own history, once; one older than the lookback,
// group chats and the chat list's order beyond inboxDirectChats are left to search.
func TestInboxDirectChatsSweepFindsWhatSearchMissed(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "args.log")
	t.Setenv("LARKCLI_FAKE_LOG", logPath)
	c := inboxTestConnector(t, "inbox_lag")
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	moved, err := c.Poll(context.Background())
	if err != nil || !moved {
		t.Fatalf("poll = moved=%v err=%v", moved, err)
	}
	items := inboxThings(t, c)
	if len(items) != 2 {
		t.Fatalf("items = %#v", items)
	}
	dm := items["larkcli:chat:oc_lag_dm"]
	if dm.Kind != "dm" || dm.Title != "Lag Peer" || dm.Last != "om_lag_recent" || !strings.Contains(dm.Preview, "not indexed yet") {
		t.Fatalf("direct item = %+v", dm)
	}
	c.inboxMu.Lock()
	_, oldTaken := c.inboxSeen["om_lag_old"]
	_, recentTaken := c.inboxSeen["om_lag_recent"]
	c.inboxMu.Unlock()
	if oldTaken || !recentTaken {
		t.Fatalf("lookback not applied: old taken=%v, recent taken=%v", oldTaken, recentTaken)
	}
	bot := items["larkcli:chat:oc_lag_bot"]
	if bot.Kind != "bot" || bot.Title != "Approval Bot" || bot.Last != "om_lag_bot" {
		t.Fatalf("bot item = %+v", bot)
	}
	b, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	log := string(b)
	if !strings.Contains(log, "+chat-list --types p2p --sort active_time") ||
		!strings.Contains(log, "+chat-messages-list --chat-id oc_lag_dm --start 2029-12-31T22:00:00Z") {
		t.Fatalf("direct chats were not read from history since the lookback: %q", log)
	}
	if strings.Contains(log, "--chat-id oc_lag_group --start") {
		t.Fatalf("a group chat was swept: %q", log)
	}

	// The next round reads the same history again: nothing new, nothing doubled.
	moved, err = c.Poll(context.Background())
	if err != nil || moved {
		t.Fatalf("second poll = moved=%v err=%v", moved, err)
	}
	if again := inboxThings(t, c); len(again) != 2 || again["larkcli:chat:oc_lag_dm"].Last != "om_lag_recent" {
		t.Fatalf("second round items = %#v", again)
	}
}

func TestInboxCoexistsWithGateway(t *testing.T) {
	c := inboxTestConnector(t, "inbox")
	c.SetInboxSource("", func(context.Context) bool { return true })
	moved, err := c.Poll(context.Background())
	if err != nil || moved {
		t.Fatalf("gateway-primary poll = moved=%v err=%v", moved, err)
	}
	items, _ := c.Collect(context.Background())
	if len(items) != 0 {
		t.Fatalf("CLI collected while gateway was primary: %+v", items)
	}
	c.SetInboxSource("cli", func(context.Context) bool { return true })
	moved, err = c.Poll(context.Background())
	if err != nil || !moved {
		t.Fatalf("CLI-primary poll = moved=%v err=%v", moved, err)
	}
}

func TestInboxAllChatsOptionIsOptIn(t *testing.T) {
	c := inboxTestConnector(t, "inbox")
	var defaults InboxOptions
	if err := json.Unmarshal(c.Options(), &defaults); err != nil {
		t.Fatal(err)
	}
	if len(defaults.InboxAllChats) != 0 || len(defaults.Documents) != 0 || len(defaults.WikiSpaces) != 0 {
		t.Fatalf("default options = %+v", defaults)
	}
	if err := c.SetOptions(json.RawMessage(`{"inbox_all_chats":["oc_example_group"]}`)); err != nil {
		t.Fatal(err)
	}
	var options InboxOptions
	if err := json.Unmarshal(c.Options(), &options); err != nil {
		t.Fatal(err)
	}
	if len(options.InboxAllChats) != 1 || options.InboxAllChats[0] != "oc_example_group" || len(options.Documents) != 0 || len(options.WikiSpaces) != 0 {
		t.Fatalf("options = %+v", options)
	}
	if _, err := c.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	items := inboxThings(t, c)
	if _, ok := items["larkcli:chat:oc_example_group:thread:omt_topic_three"]; !ok {
		t.Fatalf("selected chat did not admit its ordinary message: %#v", items)
	}
	if err := c.SetOptions(json.RawMessage(`{"inbox_all_chats":[""]}`)); err == nil {
		t.Fatal("empty chat id accepted")
	}
}

func TestInboxWatchSignalsChanged(t *testing.T) {
	c := inboxTestConnector(t, "inbox")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	changed := false
	err := c.Watch(ctx, func() {
		changed = true
		cancel()
	})
	if err != nil || !changed {
		t.Fatalf("watch = changed=%v err=%v", changed, err)
	}
}

func TestInboxCursorAndTopicsPersistInStore(t *testing.T) {
	store := &inboxStateStore{}
	c1 := inboxTestConnector(t, "inbox")
	c1.SetStateStore(store)
	if _, err := c1.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	state := c1.inboxStateForTests()
	if state.Cursor == "" || len(state.Topics) == 0 {
		t.Fatalf("state was not saved: %+v", state)
	}
	c2 := inboxTestConnector(t, "inbox")
	c2.SetStateStore(store)
	if _, err := c2.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	loaded := c2.inboxStateForTests()
	if loaded.Cursor == "" || len(loaded.Topics) == 0 || !loaded.TopicsSeeded {
		t.Fatalf("state was not restored: %+v", loaded)
	}
}

func TestMessageTimeReadsLarkCLIWallClockMinutes(t *testing.T) {
	// lark-cli prints "2006-01-02 15:04" in the local time zone; RFC 3339 and Unix times still work.
	want := time.Date(2030, 1, 1, 15, 14, 0, 0, time.Local).UTC()
	if got := messageTime(cli.Message{CreateTime: "2030-01-01 15:14"}); !got.Equal(want) {
		t.Fatalf("wall-clock minute = %v, want %v", got, want)
	}
	if got := messageTime(cli.Message{CreateTime: "2030-01-01 15:14:30"}); !got.Equal(want.Add(30 * time.Second)) {
		t.Fatalf("wall-clock second = %v", got)
	}
	if got := messageTime(cli.Message{CreateTime: "2030-01-01T12:00:00Z"}); !got.Equal(time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("RFC 3339 = %v", got)
	}
	if got := messageTime(cli.Message{CreateTime: "not a time"}); !got.IsZero() {
		t.Fatalf("garbage = %v", got)
	}
}

func TestCardTextReadsAsPlainText(t *testing.T) {
	in := "<card title=\"Merge Request Merged\">\n  Example change was merged\n</card>"
	if got := formats.CardText(in); got != "Merge Request Merged\nExample change was merged" {
		t.Fatalf("card = %q", got)
	}
	if got := formats.CardText("<card>\n:OK:\n</card>"); got != ":OK:" {
		t.Fatalf("untitled card = %q", got)
	}
	if got := formats.CardText("plain <b>text</b>"); got != "plain <b>text</b>" {
		t.Fatalf("plain text changed: %q", got)
	}
}
