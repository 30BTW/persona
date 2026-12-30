package syncread

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/extensions/lark/internal/wire"
	"github.com/nwverse/persona/server/extensions/lark/syncread/syncreadtest"
)

// requestKinds are the requests of a chat run that may be slow or fail (requestKind), and no request.
var requestKinds = []string{"none", "chat list", "chat", "message", "single-chat search", "search"}

func requestKind(r *http.Request) string {
	switch path := r.URL.Path; {
	case path == chatsPath:
		return "chat list"
	case path == listPath:
		return "chat"
	case strings.HasPrefix(path, listPath+"/"):
		return "message"
	case strings.Contains(path, "/search/"):
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if bytes.Contains(body, []byte(searchChatTypeP2P)) {
			return "single-chat search"
		}
		return "search"
	}
	return "other"
}

// Whatever is written where, however late search gives it within half an hour, and whatever fails or is slow on the
// way, every message is handed over once, with the names its chat's reading gives. One that search never gives comes
// with its chat.
func TestRecentSearchLosesAndRepeatsNothingProperty(t *testing.T) {
	chats := map[string]chatInfo{
		"oc_team":     {kind: wire.ChatGroup, name: "Name of oc_team"},
		"oc_friend":   {kind: wire.ChatP2P, name: "Friend"},
		"oc_bot":      {kind: wire.ChatP2P, name: "Helper"},
		"oc_stranger": {kind: wire.ChatP2P, name: "Name ou_peer"}, // not known before it writes, then goes by the sender
	}
	clk := syncreadtest.NewClock()
	f := syncreadtest.NewOpen(t, clk)
	rapid.Check(t, func(rt *rapid.T) {
		clk.Set(syncreadtest.Now)
		cr := chatRunsOn(t, f, clk, "oc_team")
		cr.lastRead(0, "oc_team", "oc_friend", "oc_bot")
		cr.cursors[p2pChatsResource] = `{"oc_friend":"Friend","oc_bot":"Helper"}`
		// Each of these chats has a topic from before its cursor.
		topics := map[string][]string{"oc_team": {"omt_old"}, "oc_friend": {"omt_older"}, "oc_bot": {"omt_oldest"}}

		slow, failing := "none", "none"
		var takes time.Duration
		var answer func(http.ResponseWriter)
		var well int // how many go well before one fails
		cr.via(func(r *http.Request) (*http.Response, error) {
			kind := requestKind(r)
			if kind == slow {
				clk.Advance(takes)
			}
			if kind == failing {
				if well--; well < 0 {
					w := httptest.NewRecorder()
					answer(w)
					return w.Result(), nil
				}
			}
			return http.DefaultTransport.RoundTrip(r)
		})
		given := map[string]time.Time{} // when search begins to give a message
		run := func() {
			for i, m := range cr.fs.msgs {
				cr.fs.msgs[i].unfound = clk.Now().Before(given[m.id])
			}
			for _, m := range cr.run().Messages {
				chat, sender := chats[string(m.ChatID)], "Name ou_peer"
				if m.ChatID == "oc_bot" {
					sender = "Helper" // no lookup names a bot
				}
				if m.ChatType != chat.kind || m.ChatName != chat.name || m.SenderName != sender {
					rt.Fatalf("%s of %s was handed over as %q's in a %s called %q", m.ID, m.ChatID, m.SenderName, m.ChatType, m.ChatName)
				}
			}
		}
		write := func(since time.Time) {
			chat := rapid.SampledFrom([]string{"oc_team", "oc_friend", "oc_bot", "oc_stranger"}).Draw(rt, "chat")
			m := searchedMsg{id: fmt.Sprintf("om_%d", len(cr.fs.msgs)), chat: chat, p2p: chats[chat].kind == wire.ChatP2P}
			if chat == "oc_bot" {
				m.from = "cli_helper"
			}
			m.at = since.Add(time.Duration(rapid.Int64Range(1, int64(clk.Now().Sub(since)/time.Second)).Draw(rt, "at")) * time.Second)
			late := time.Duration(rapid.IntRange(0, 30).Draw(rt, "late")) * time.Minute
			switch form := rapid.SampledFrom([]string{"message", "topic", "reply"}).Draw(rt, "form"); {
			case form == "topic":
				m.topic = "omt_" + m.id
				topics[chat] = append(topics[chat], m.topic)
			case form == "reply" && len(topics[chat]) > 0:
				m.topic, m.reply = rapid.SampledFrom(topics[chat]).Draw(rt, "topic"), true
			case rapid.Bool().Draw(rt, "never given"):
				late = 1000 * time.Hour
			}
			if chat == "oc_stranger" {
				late = 0 // only the single-chat search finds the chat, and that looks back five minutes
			}
			given[m.id] = m.at.Add(late)
			cr.fs.post(m)
		}

		for range rapid.IntRange(1, 6).Draw(rt, "runs") {
			since := clk.Now()
			clk.Advance(time.Duration(rapid.IntRange(60, 100*60).Draw(rt, "pause")) * time.Second)
			for range rapid.IntRange(0, 6).Draw(rt, "messages") {
				write(since)
			}
			slow = rapid.SampledFrom(requestKinds).Draw(rt, "slow")
			takes = time.Duration(rapid.IntRange(1, 90).Draw(rt, "takes")) * time.Second
			failing = rapid.SampledFrom(requestKinds).Draw(rt, "failing")
			well = rapid.SampledFrom([]int{0, 0, 1, 3}).Draw(rt, "well")
			answer = answerRateLimited
			if failing != "message" && rapid.Bool().Draw(rt, "refused") { // a message refused is one that was deleted
				answer = answerRefused
			}
			run()
		}
		slow, failing = "none", "none"
		clk.Advance(31 * time.Minute)
		run()
		for _, m := range cr.fs.msgs {
			if n := cr.stored[m.id]; n != 1 {
				rt.Fatalf("%+v, given by search after %v, was handed over %d times", m, given[m.id].Sub(m.at), n)
			}
		}
	})
}
