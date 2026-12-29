package record

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A chat the user writes in is waited for while that has time left; another chat is waited for only as its kind is set to.
func TestAChatIsWaitedForWhileTheUserWritesInIt(t *testing.T) {
	minute, off := 60, 0
	it := &InboxItem{Source: "chat", Kind: "dm", Connector: &assistantwire.InboxConnector{Thread: "dm:one"}}
	mail := &InboxItem{Source: "chat", Kind: "dm", Mail: &InboxMail{}}
	cfg := assistantwire.InboxAgentConfig{ActiveChatCooldownSeconds: &minute}
	if !it.ChatQuiet(40*time.Second, cfg) {
		t.Fatal("the chat is not waited for")
	}
	for name, quiet := range map[string]bool{
		"no time left":         it.ChatQuiet(0, cfg),
		"the cooldown off":     it.ChatQuiet(0, assistantwire.InboxAgentConfig{ActiveChatCooldownSeconds: &off}),
		"no chat but a mail's": mail.ChatQuiet(40*time.Second, cfg),
	} {
		if quiet {
			t.Errorf("%s: still waited for", name)
		}
	}
	if !it.ChatQuiet(0, assistantwire.InboxAgentConfig{DMDebounceSeconds: 5}) {
		t.Error("a direct chat is not waited for as the settings say")
	}
}

// An item names its account only when it is not the one the hub asks with, and follows a change of that one.
func TestAnItemNamesOnlyAnotherAccount(t *testing.T) {
	for _, tc := range []struct{ own, asked, want int }{{1, 1, 0}, {2, 1, 2}, {2, 2, 0}, {0, 1, 0}, {0, 2, 1}} {
		it := &InboxItem{Lark: &assistantwire.InboxLark{AccountID: tc.own, OLAccount: 7}}
		if it.AskedWith(tc.asked); it.Lark.OLAccount != tc.want {
			t.Errorf("of account %d, asked with %d: names %d, want %d", tc.own, tc.asked, it.Lark.OLAccount, tc.want)
		}
	}
	it := &InboxItem{}
	if it.AskedWith(2); it.Lark != nil || it.LarkAccount() != 0 {
		t.Error("an item of another source has an account")
	}
}
