package larkcli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"

	adapter "github.com/nwverse/persona/server/internal/modules/lark/larkcli"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestConversationPageUsesSourceIdentityAndCursor(t *testing.T) {
	c := testConnector(t, "success")
	log := filepath.Join(t.TempDir(), "calls")
	t.Setenv("LARKCLI_FAKE_LOG", log)
	p, err := c.Thread(context.Background(), "larkcli:chat:oc_example_group", "older-cursor", 900)
	if err != nil {
		t.Fatal(err)
	}
	if p.Chat.ID != "larkcli:chat:oc_example_group" || p.Chat.Reply != "" || len(p.Messages) != 2 || p.Before == "" {
		t.Fatalf("page = %+v", p)
	}
	if p.Messages[0].ID != "om_example_older" || p.Messages[0].Text != "Earlier example message" || p.Messages[0].Mine || p.Messages[1].ID != "om_example_newer" || !p.Messages[1].Mine {
		t.Fatalf("messages = %+v", p.Messages)
	}
	if p.Messages[0].At != time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC) {
		t.Fatal(p.Messages[0].At)
	}
	if p.Messages[1].URL != "https://applink.feishu.cn/client/thread/open?open_chat_id=oc_example_group&open_thread_id=omt_example_thread&thread_position=4" {
		t.Fatalf("source AppLink lost from the read page: %q", p.Messages[1].URL)
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "+chat-messages-list --chat-id oc_example_group --order desc --page-size 50 --no-reactions --page-token older-cursor") {
		t.Fatalf("calls = %s", data)
	}
	if _, ok := any(c).(connectorwire.Threads); !ok {
		t.Fatal("threads capability missing")
	}
}

// A deleted message is explicitly recalled while keeping the old event line for clients that do not know the new
// field. Its retained body must not survive in the page; an ordinary message is unchanged.
func TestConversationMapsDeletedToRecalled(t *testing.T) {
	c := testConnector(t, "success")
	raw := `{"ok":true,"data":{"messages":[` +
		`{"message_id":"om_recalled","msg_type":"text","create_time":"2030-01-01T12:00:00Z",` +
		`"sender":{"id":"ou_example_peer","name":"Example Peer"},"content":"{\"text\":\"withdrawn body\"}",` +
		`"chat_id":"oc_example_group","deleted":true},` +
		`{"message_id":"om_live","msg_type":"text","create_time":"2030-01-01T12:01:00Z",` +
		`"sender":{"id":"ou_example_peer","name":"Example Peer"},"content":"{\"text\":\"still here\"}",` +
		`"chat_id":"oc_example_group","deleted":false}` +
		`],"has_more":false}}`
	file := filepath.Join(t.TempDir(), "messages.json")
	if err := os.WriteFile(file, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LARKCLI_FAKE_MESSAGES", file)
	p, err := c.Thread(context.Background(), "larkcli:chat:oc_example_group", "", 30)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Messages) != 2 {
		t.Fatalf("messages = %+v", p.Messages)
	}
	byID := map[string]connectorwire.ThreadMessage{}
	for _, m := range p.Messages {
		byID[m.ID] = m
	}
	recalled, live := byID["om_recalled"], byID["om_live"]
	if !recalled.Recalled || !recalled.Event || recalled.Text != "" || recalled.Format != "" {
		t.Fatalf("recalled = %+v", recalled)
	}
	if live.Recalled || !strings.Contains(live.Text, "still here") {
		t.Fatalf("live = %+v", live)
	}
	encoded, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"recalled":true`) {
		t.Fatalf("thread JSON has no explicit recall state: %s", encoded)
	}
}

// The assistant-readable Inbox context names a recalled message instead of presenting its retained body as an
// ordinary message, in every shipped hub language.
func TestDeletedMessageReadsAsRecalledInContext(t *testing.T) {
	msg := adapter.Message{Sender: adapter.Sender{Name: "Sam"}, MsgType: "text",
		Content: json.RawMessage(`{"text":"withdrawn body"}`), Deleted: true}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		want := "[" + i18n.T(lang, "hub-connectors.larkcli_recalled") + "]"
		if got := inboxMessageText(msg, lang); got != want {
			t.Fatalf("inboxMessageText(%s) = %q, want %q", lang, got, want)
		}
	}
	if got := contextLines([]adapter.Message{msg}, "", 0); got != "Sam: [message recalled]" {
		t.Fatalf("context line = %q", got)
	}
}

// lark-cli's message list says nothing of the chat, so a page had no kind and the apps showed the item's plain text
// instead of its conversation. The chat's own record says it: a group with its name, a direct chat named for the
// other person (its record has none). A record is read once an hour; one that is refused (a chat the user has left)
// leaves the page as it was and is asked for again a minute later.
func TestConversationChatFromItsRecord(t *testing.T) {
	c := testConnector(t, "success")
	log := filepath.Join(t.TempDir(), "calls")
	t.Setenv("LARKCLI_FAKE_LOG", log)
	reads := func(chat string) int {
		t.Helper()
		data, _ := os.ReadFile(log)
		return strings.Count(string(data), "im chats get --chat-id "+chat+" ")
	}
	for range 2 {
		p, err := c.Thread(context.Background(), "larkcli:chat:oc_example_group", "", 30)
		if err != nil || p.Chat.Kind != "group" || p.Chat.Name != "Example group" {
			t.Fatalf("group = %+v, %v", p.Chat, err)
		}
	}
	dm, err := c.Thread(context.Background(), "larkcli:chat:oc_example_dm", "", 30)
	if err != nil || dm.Chat.Kind != "dm" || dm.Chat.Name != "Example Peer" || len(dm.Messages) != 2 {
		t.Fatalf("direct chat = %+v (%d messages), %v", dm.Chat, len(dm.Messages), err)
	}
	for range 2 {
		left, err := c.Thread(context.Background(), "larkcli:chat:oc_example_left", "", 30)
		if err != nil || left.Chat.Kind != "" || left.Chat.Name != "" {
			t.Fatalf("refused record = %+v, %v", left.Chat, err)
		}
	}
	if reads("oc_example_group") != 1 || reads("oc_example_dm") != 1 || reads("oc_example_left") != 1 {
		t.Fatalf("records read: group %d, dm %d, left %d", reads("oc_example_group"), reads("oc_example_dm"), reads("oc_example_left"))
	}
	later := c.currentTime().Add(chatRecordRetry)
	c.now = func() time.Time { return later }
	if _, err := c.Thread(context.Background(), "larkcli:chat:oc_example_left", "", 30); err != nil || reads("oc_example_left") != 2 {
		t.Fatalf("a refused record a minute later: read %d times, %v", reads("oc_example_left"), err)
	}
	if _, err := c.Thread(context.Background(), "larkcli:chat:oc_example_group", "", 30); err != nil || reads("oc_example_group") != 1 {
		t.Fatalf("a group's record within the hour: read %d times, %v", reads("oc_example_group"), err)
	}
	later = later.Add(chatRecordKeep)
	if _, err := c.Thread(context.Background(), "larkcli:chat:oc_example_group", "", 30); err != nil || reads("oc_example_group") != 2 {
		t.Fatalf("a group's record an hour later: read %d times, %v", reads("oc_example_group"), err)
	}
}

func TestConversationTopicAndReadFailures(t *testing.T) {
	c := testConnector(t, "success")
	log := filepath.Join(t.TempDir(), "calls")
	t.Setenv("LARKCLI_FAKE_LOG", log)
	if _, err := c.Thread(context.Background(), "larkcli:chat:oc_example_group:thread:omt_example_thread", "", 30); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(log)
	if !strings.Contains(string(data), "+threads-messages-list --thread omt_example_thread") {
		t.Fatalf("topic call = %s", data)
	}
	for _, tc := range []struct{ scenario, code string }{{"rate_limited", "rate_limited"}, {"missing_scope", "no_permission"}, {"not_logged_in", "not_signed_in"}} {
		c = testConnector(t, tc.scenario)
		_, err := c.Thread(context.Background(), "larkcli:chat:oc_example_group", "", 30)
		typed, ok := err.(*rpc.Error)
		if !ok || typed.Code != tc.code {
			t.Fatalf("%s error = %#v", tc.scenario, err)
		}
	}
}

func TestConversationRejectsMalformedKeysWithoutReading(t *testing.T) {
	c := &Connector{}
	for _, key := range []string{"", "oc_example", "larkcli:chat:", "larkcli:chat:oc_example:thread:", "larkcli:chat:oc_example:thread:x:y", "larkcli:chat:other\nchat"} {
		if _, err := c.Thread(context.Background(), key, "", 30); err == nil {
			t.Fatalf("accepted %q", key)
		}
	}
}

func TestConversationContentPreservesCardAndUnknownJSON(t *testing.T) {
	card := "<card title=\"Merged\">\n**Title**\nExample\n</card>"
	encoded, _ := json.Marshal(map[string]string{"text": card})
	nested, _ := json.Marshal(string(encoded))
	for _, raw := range []json.RawMessage{encoded, nested} {
		if got := conversationText(raw); got != card {
			t.Fatalf("card = %q", got)
		}
	}
	quoted, _ := json.Marshal(`"Quoted user text"`)
	if got := conversationText(quoted); got != `"Quoted user text"` {
		t.Fatalf("quoted text changed: %q", got)
	}
	unknown := json.RawMessage(`{"elements":[{"tag":"unknown","value":"Keep this"}]}`)
	if got := conversationText(unknown); got != string(unknown) {
		t.Fatalf("unknown changed: %q", got)
	}
	for _, value := range []string{"invalid", ""} {
		if !conversationTime(value).IsZero() {
			t.Fatal("invented timestamp")
		}
	}
	if conversationTime("1893456000000").Year() != 2030 || conversationTime("1893456000").Year() != 2030 {
		t.Fatal("incorrect epoch units")
	}
	if conversationError(&adapter.Error{Kind: adapter.KindTimeout}) == nil {
		t.Fatal("lost read error")
	}
}

func TestConversationTimeAcceptsCLIWallTimeInItsProcessZone(t *testing.T) {
	previous := time.Local
	time.Local = time.FixedZone("Example offset", 8*60*60)
	t.Cleanup(func() { time.Local = previous })
	for _, value := range []string{"2030-01-01 12:34", "2030-01-01 12:34:56"} {
		got := conversationTime(value)
		_, offset := got.Zone()
		if got.Year() != 2030 || got.Hour() != 12 || got.Minute() != 34 || offset != 8*60*60 {
			t.Fatalf("wall time = %s", got)
		}
	}
	if got := conversationTime("2030-01-01T12:34:56-05:00"); got.Hour() != 12 {
		t.Fatalf("explicit offset changed: %s", got)
	}
}

func TestChatTitleUsesCacheAndHonorsVisibilityBoundary(t *testing.T) {
	c := testConnector(t, "success")
	if _, ok := connectorwire.ChatTitleReaderOf(c); !ok {
		t.Fatal("larkcli connector must implement connectorwire.ChatTitleReader")
	}
	log := filepath.Join(t.TempDir(), "calls")
	t.Setenv("LARKCLI_FAKE_LOG", log)
	reads := func(chat string) int {
		t.Helper()
		data, _ := os.ReadFile(log)
		return strings.Count(string(data), "im chats get --chat-id "+chat+" ")
	}

	// First read queries im chats get; second read hits chatRecords cache.
	for range 2 {
		title, err := c.ChatTitle(context.Background(), "oc_example_group")
		if err != nil || title != "Example group" {
			t.Fatalf("ChatTitle(group) = %q, %v; want %q", title, err, "Example group")
		}
	}
	if reads("oc_example_group") != 1 {
		t.Fatalf("expected 1 GetChat call with cache reuse, got %d", reads("oc_example_group"))
	}

	// Direct chat with empty record name falls back to in-memory Inbox thing title.
	c.inboxMu.Lock()
	c.inboxThings = map[string]connectorwire.InboxThing{
		"larkcli:chat:oc_example_dm": {
			Thread: "larkcli:chat:oc_example_dm",
			Kind:   "dm",
			Title:  "Example Peer",
			Tags:   []connectorwire.Tag{{Key: connectorwire.TagChat, Value: "oc_example_dm"}},
		},
	}
	c.inboxMu.Unlock()
	if title, err := c.ChatTitle(context.Background(), "oc_example_dm"); err != nil || title != "Example Peer" {
		t.Fatalf("ChatTitle(dm) = %q, %v; want %q", title, err, "Example Peer")
	}

	// Refused / unknown chat degrades cleanly to empty title without error.
	if title, err := c.ChatTitle(context.Background(), "oc_example_left"); err != nil || title != "" {
		t.Fatalf("ChatTitle(left) = %q, %v; want empty", title, err)
	}

	// Invalid chat IDs never invoke lark-cli.
	for _, bad := range []string{"", "not_a_chat", "oc_", "oc_bad/id", "oc_bad\nid"} {
		if title, err := c.ChatTitle(context.Background(), bad); err != nil || title != "" {
			t.Fatalf("ChatTitle(%q) = %q, %v; want empty", bad, title, err)
		}
	}

	// Excluded chat under visibility controls never returns its title.
	if err := c.SetManagedInboxVisibility([]string{"oc_example_group"}, true); err != nil {
		t.Fatal(err)
	}
	if title, err := c.ChatTitle(context.Background(), "oc_example_group"); err != nil || title != "" {
		t.Fatalf("excluded group ChatTitle = %q, %v; want empty", title, err)
	}
	if title, err := c.ChatTitle(context.Background(), "oc_example_dm"); err != nil || title != "" {
		t.Fatalf("excluded direct ChatTitle = %q, %v; want empty", title, err)
	}

	// Cancelled context returns empty without poisoning chatRecords cache.
	fresh := testConnector(t, "success")
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if title, err := fresh.ChatTitle(cancelledCtx, "oc_example_group"); err != nil || title != "" {
		t.Fatalf("cancelled ChatTitle = %q, %v; want empty", title, err)
	}
	if title, err := fresh.ChatTitle(context.Background(), "oc_example_group"); err != nil || title != "Example group" {
		t.Fatalf("ChatTitle after cancelled lookup = %q, %v; want %q", title, err, "Example group")
	}
}

func TestChatTitleClassifiesChatTypeAndBlocksConcurrentExclusionTOCTOU(t *testing.T) {
	requirePOSIXThreadTest(t)
	dir := t.TempDir()

	// 1. ChatType="p2p" with empty ChatMode must classify as dm via directChatType
	//    and be excluded when direct-chat exclusion is enabled.
	dmBin := filepath.Join(dir, "fake-dm.sh")
	dmScript := "#!/bin/sh\n" +
		"printf '{\"ok\":true,\"data\":{\"chat_id\":\"oc_example_dm_typed\",\"chat_type\":\"p2p\",\"name\":\"Named Direct\"}}\\n'\n"
	if err := os.WriteFile(dmBin, []byte(dmScript), 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	dmConn := &Connector{
		runner:  adapter.New(adapter.Config{Bin: dmBin, Profile: "example", Timeout: 2 * time.Second, Now: func() time.Time { return now }}),
		now:     func() time.Time { return now },
		profile: "example",
	}
	if rec := dmConn.conversationChat(context.Background(), "oc_example_dm_typed"); rec.kind != "dm" || rec.name != "Named Direct" {
		t.Fatalf("conversationChat(ChatType=p2p) = %+v, want kind=dm name=Named Direct", rec)
	}
	if err := dmConn.SetManagedInboxVisibility(nil, true); err != nil {
		t.Fatal(err)
	}
	if title, err := dmConn.ChatTitle(context.Background(), "oc_example_dm_typed"); err != nil || title != "" {
		t.Fatalf("excluded direct ChatType=p2p title = %q, %v; want empty", title, err)
	}

	// 2. Concurrent visibility exclusion while GetChat is in flight must be
	//    re-verified after GetChat returns (no TOCTOU metadata leak).
	readyFIFO := filepath.Join(dir, "ready.fifo")
	goFIFO := filepath.Join(dir, "go.fifo")
	if err := makeThreadTestFIFO(readyFIFO); err != nil {
		t.Fatal(err)
	}
	if err := makeThreadTestFIFO(goFIFO); err != nil {
		t.Fatal(err)
	}
	raceBin := filepath.Join(dir, "fake-toctou.sh")
	raceScript := "#!/bin/sh\n" +
		"printf ready > \"" + readyFIFO + "\"\n" +
		"IFS= read -r _ < \"" + goFIFO + "\"\n" +
		"printf '{\"ok\":true,\"data\":{\"chat_id\":\"oc_example_race\",\"chat_mode\":\"group\",\"name\":\"Leaked If TOCTOU\"}}\\n'\n"
	if err := os.WriteFile(raceBin, []byte(raceScript), 0700); err != nil {
		t.Fatal(err)
	}
	raceConn := &Connector{
		runner:  adapter.New(adapter.Config{Bin: raceBin, Profile: "example", Timeout: 5 * time.Second, Now: func() time.Time { return now }}),
		now:     func() time.Time { return now },
		profile: "example",
		// Also test untagged inboxThings fallback under explicit exclusion.
		inboxThings: map[string]connectorwire.InboxThing{
			"larkcli:chat:oc_example_race": {
				Thread: "larkcli:chat:oc_example_race",
				Kind:   "group",
				Title:  "Fallback Should Stay Hidden",
			},
		},
	}

	type titleRes struct {
		title string
		err   error
	}
	done := make(chan titleRes, 1)
	go func() {
		title, err := raceConn.ChatTitle(context.Background(), "oc_example_race")
		done <- titleRes{title: title, err: err}
	}()

	// Wait deterministically until GetChat subprocess is executing.
	readyF, err := os.Open(readyFIFO)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 16)
	_, _ = readyF.Read(buf)
	_ = readyF.Close()

	// Exclude the chat concurrently before GetChat returns.
	if err := raceConn.SetManagedInboxVisibility([]string{"oc_example_race"}, false); err != nil {
		t.Fatal(err)
	}

	// Unblock GetChat so it returns the group name.
	goF, err := os.OpenFile(goFIFO, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = goF.WriteString("go\n")
	_ = goF.Close()

	select {
	case got := <-done:
		if got.err != nil || got.title != "" {
			t.Fatalf("concurrently excluded ChatTitle = %q, %v; want empty", got.title, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ChatTitle TOCTOU test did not finish")
	}
}
