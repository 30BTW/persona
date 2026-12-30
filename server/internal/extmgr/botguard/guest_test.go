package botguard_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extmgr/botguard"
)

func asked(id, chat, topic, root, sender string) wire.ChannelMessage {
	return wire.ChannelMessage{ID: id, ChatID: chat, TopicID: topic, TopicRoot: root, Guest: &wire.ChannelGuestIdentity{SenderID: sender}}
}

func TestGuestSourceKeepsIdsAndTheConversation(t *testing.T) {
	at := time.Unix(100, 0)
	for _, c := range []struct {
		topic, root, conv string
		thread            bool
	}{{"omt_1", "om_root", "omt_1", true}, {"", "om_root", "om_root", false}, {"", "", "om_1", false}} {
		m := asked("om_1", "oc_1", c.topic, c.root, "ou_1")
		m.Text = "words"
		want := assistantwire.FeishuGuestSource{ID: "bg_1", ChatID: "oc_1", MessageID: "om_1", Conv: c.conv, InThread: c.thread, Sender: "ou_1", At: at}
		if got := botguard.GuestSource("bg_1", m, at); got != want {
			t.Errorf("%+v, want %+v", got, want)
		}
	}
}

func TestGuestQuestionLeavesCommandsToTheOwner(t *testing.T) {
	long := strings.Repeat("字", botguard.GuestQuestionMax)                                                                                              // i18n-ignore: counted in runes
	for text, want := range map[string][2]bool{"": {}, "/ai x": {}, "／ai x": {}, "why": {true, false}, long: {true, false}, long + "x": {true, true}} { // i18n-ignore: the full-width slash
		if question, tooLong := botguard.GuestQuestion(text); question != want[0] || tooLong != want[1] {
			t.Errorf("%.20q: %v %v", text, question, tooLong)
		}
	}
}

// Whoever asks whatever whenever: no message is taken twice, a conversation has one question under way, and nobody gets
// past the caps. Only a refusal says why, and what is kept stays bounded without losing the question just taken.
func TestGuestsNeverPassTheCaps(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		perChat := rapid.IntRange(1, 25).Draw(t, "per chat")
		now := time.Unix(1_800_000_000, 0)
		var kept, all []assistantwire.FeishuGuestSource
		for n := range rapid.IntRange(1, 120).Draw(t, "asks") {
			now = now.Add(time.Duration(rapid.IntRange(0, 1200).Draw(t, "seconds")) * time.Second)
			for i := range kept { // some have been answered
				if kept[i].Ended == "" && rapid.Bool().Draw(t, "answered") {
					kept[i].Ended = "posted"
				}
			}
			id := fmt.Sprint("om_", n)
			again := len(all) > 0 && rapid.IntRange(0, 9).Draw(t, "again") == 0
			if again {
				id = string(rapid.SampledFrom(kept).Draw(t, "earlier").MessageID)
			}
			src := botguard.GuestSource(fmt.Sprint("bg_", n), asked(id, rapid.SampledFrom([]string{"a", "b"}).Draw(t, "chat"),
				rapid.SampledFrom([]string{"", "t1", "t2"}).Draw(t, "topic"), "", rapid.SampledFrom([]string{"x", "y", "z"}).Draw(t, "sender")), now)
			count := func(d time.Duration, ok func(assistantwire.FeishuGuestSource) bool) (n int) {
				for _, s := range kept {
					if now.Sub(s.At) < d && ok(s) {
						n++
					}
				}
				return n
			}
			under := func(s assistantwire.FeishuGuestSource) bool { return s.Ended == "" }
			want := ""
			switch {
			case again:
				want = botguard.GuestTaken
			case count(10*time.Minute, func(s assistantwire.FeishuGuestSource) bool {
				return under(s) && s.ChatID == src.ChatID && s.Conv == src.Conv
			}) > 0:
				want = botguard.GuestBusy
			case count(time.Hour, func(s assistantwire.FeishuGuestSource) bool { return s.ChatID == src.ChatID }) >= perChat:
				want = "chat"
			case count(time.Hour, func(s assistantwire.FeishuGuestSource) bool { return s.Sender == src.Sender }) >= 10:
				want = "sender"
			case count(24*time.Hour, func(assistantwire.FeishuGuestSource) bool { return true }) >= 200:
				want = "day"
			case count(10*time.Minute, under) >= 3:
				want = "running"
			}
			if got := botguard.GuestRefused(kept, src, perChat); got != want {
				t.Fatalf("ask %d: %q, want %q", n, got, want)
			}
			if want != "" {
				continue
			}
			before := len(kept)
			kept, all = botguard.GuestKept(kept, src), append(all, src)
			if len(kept) > 300 || len(kept) > before+1 || kept[len(kept)-1] != src {
				t.Fatalf("kept %d of %d", len(kept), before+1)
			}
			for _, s := range kept {
				if now.Sub(s.At) > 24*time.Hour {
					t.Fatal("kept for over a day")
				}
			}
		}
	})
}

func TestGuestAskedKeepsTheLatestOfEach(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var asks []assistantwire.FeishuGroupRequest
		for n := range rapid.IntRange(1, 60).Draw(t, "asks") {
			who, chat := fmt.Sprint(rapid.IntRange(0, 30).Draw(t, "who")), rapid.SampledFrom([]string{"a", "b"}).Draw(t, "chat")
			asks = botguard.GuestAsked(asks, who, chat, time.Unix(int64(n), 0))
			if last := asks[len(asks)-1]; string(last.OpenID) != who || string(last.ChatID) != chat || last.At != int64(n) || len(asks) > botguard.GuestAsksKeep {
				t.Fatalf("%+v", asks)
			}
			seen := map[[2]string]bool{}
			for i, a := range asks {
				key := [2]string{string(a.OpenID), string(a.ChatID)}
				if seen[key] || i > 0 && asks[i-1].At >= a.At {
					t.Fatalf("twice or out of order: %+v", asks)
				}
				seen[key] = true
			}
		}
		if got := botguard.GuestAsked(asks, "", "a", time.Unix(99, 0)); len(got) != len(asks) {
			t.Fatal("nobody was recorded")
		}
	})
}
