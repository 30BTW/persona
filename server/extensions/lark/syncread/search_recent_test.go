package syncread

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/internal/wire"
	"github.com/nwverse/persona/server/extensions/lark/syncread/syncreadtest"
)

const (
	chatsPath   = "/open-apis/im/v1/chats"
	listPath    = "/open-apis/im/v1/messages"
	sharedFile  = "boxShared100000000"
	sharedLink  = "https://my.feishu.cn/file/" + sharedFile
	sharedFetch = "/open-apis/drive/v1/files/" + sharedFile + "/download"
)

// chatRuns are the chat runs of an account that is in some groups. A message may link sharedFile.
type chatRuns struct {
	*syncRuns
	fs  *fakeSearch
	f   *syncreadtest.Open
	clk *syncreadtest.Clock
}

func newChatRuns(t *testing.T, groups ...string) *chatRuns {
	clk := syncreadtest.NewClock()
	return chatRunsOn(t, syncreadtest.NewOpen(t, clk), clk, groups...)
}

func chatRunsOn(t *testing.T, f *syncreadtest.Open, clk *syncreadtest.Clock, groups ...string) *chatRuns {
	fs := newFakeSearch(f)
	var items []any
	for _, id := range groups {
		items = append(items, map[string]any{"chat_id": id, "name": "Name of " + id, "chat_mode": "group"})
	}
	f.Data(chatsPath, map[string]any{"items": items})
	f.Data("/open-apis/drive/v1/metas/batch_query", map[string]any{"metas": []any{map[string]any{"doc_token": sharedFile, "doc_type": "file",
		"title": "shared.md", "latest_modify_time": syncreadtest.Secs(clk.Now()), "url": sharedLink}}})
	f.Handle(sharedFetch, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("shared body")) })
	sr := newSyncRuns(t, f, newTestSyncer(t, clk))
	sr.b.Mode, sr.b.Budget = wire.ModeIM, 5*time.Minute
	return &chatRuns{syncRuns: sr, fs: fs, f: f, clk: clk}
}

// after is a chat run after a while. msgs were written a minute before it, unless they say when.
func (cr *chatRuns) after(d time.Duration, msgs ...searchedMsg) wire.Result {
	cr.t.Helper()
	cr.clk.Advance(d)
	for i := range msgs {
		if msgs[i].at.IsZero() {
			msgs[i].at = cr.clk.Now().Add(-time.Minute)
		}
	}
	cr.fs.post(msgs...)
	return cr.run()
}

// lastRead sets when the searches and chats were last read.
func (cr *chatRuns) lastRead(ago time.Duration, chats ...string) {
	at := cr.clk.Now().Add(-ago)
	cr.cursors[p2pSearchResource], cr.cursors[recentSearchResource] = syncreadtest.Secs(at), syncreadtest.Secs(at)
	for _, id := range chats {
		cr.cursors[chatResourceStem+id] = syncreadtest.MsgTime(at)
	}
}

// slow makes the platform take d for each answer of path, of these chats only when any are named.
func (cr *chatRuns) slow(d time.Duration, path string, chats ...string) {
	next := cr.f.Handler(path)
	cr.f.Handle(path, func(w http.ResponseWriter, r *http.Request) {
		if len(chats) == 0 || slices.Contains(chats, r.URL.Query().Get("container_id")) {
			cr.clk.Advance(d)
		}
		next(w, r)
	})
}

func wantMessages(t *testing.T, res wire.Result, ids ...string) {
	t.Helper()
	got := []string{}
	for _, m := range res.Messages {
		got = append(got, string(m.ID))
	}
	slices.Sort(got)
	slices.Sort(ids)
	if !slices.Equal(got, ids) {
		t.Fatalf("the run handed over %v, want %v", got, ids)
	}
}

// lateReply is a reply in a topic of oc_team from before that chat was last read.
func lateReply(id string) searchedMsg {
	return searchedMsg{id: id, chat: "oc_team", topic: "omt_old", reply: true}
}

// Reading a chat does not see a reply in a topic from before its cursor. The search brings it, and what it links.
func TestRecentSearchBringsLateReplies(t *testing.T) {
	cr := newChatRuns(t, "oc_team")
	cr.after(0, searchedMsg{id: "om_root", chat: "oc_team", topic: "omt_old"})
	wantMessages(t, cr.after(15*time.Minute, searchedMsg{id: "om_newer", chat: "oc_team"}), "om_newer")
	read := cr.cursors["im:oc_team"]

	m := lateReply("om_late")
	m.text = "see " + sharedLink
	res := cr.after(15*time.Minute, m)
	wantMessages(t, res, "om_late")
	if m := res.Messages[0]; m.ChatName != "Name of oc_team" || m.ChatType != wire.ChatGroup || m.SenderName != "Name ou_peer" ||
		!slices.Equal(entries(m.Sources), []string{cr.b.Key + "/search"}) {
		t.Errorf("the reply was handed over as %+v", m)
	}
	if d, ok := docByKey(res.Docs, wire.KeyDoc+sharedFile); !ok || d.Body != "" || d.Note != fileDisabled {
		t.Errorf("the file it links was not read: %+v", res.Docs)
	}
	if cr.cursors["im:oc_team"] != read {
		t.Errorf("the reply moved its chat's cursor to %q", cr.cursors["im:oc_team"])
	}
	wantMessages(t, cr.after(15*time.Minute)) // once
}

// A new message does not wait for its chat's turn, and the turn does not bring it, or what it links, again.
func TestRecentSearchBringsMessagesOfChatsNotReached(t *testing.T) {
	cr := newChatRuns(t, "oc_slow", "oc_next")
	cr.lastRead(time.Hour, "oc_slow")
	cr.lastRead(15*time.Minute, "oc_next")
	cr.slow(3*time.Minute, listPath, "oc_slow") // all the time the chats have
	last := cr.cursors["im:oc_next"]

	res := cr.after(0, searchedMsg{id: "om_new", chat: "oc_next", text: "see " + sharedLink})
	wantMessages(t, res, "om_new")
	if cr.f.Count(listPath) != 1 || cr.cursors["im:oc_next"] != last || !res.Partial {
		t.Errorf("the run read %d chats (partial: %v), and oc_next to %q", cr.f.Count(listPath), res.Partial, cr.cursors["im:oc_next"])
	}

	res = cr.after(15 * time.Minute)
	wantMessages(t, res)
	if cr.cursors["im:oc_next"] == last || len(res.Docs) != 0 || cr.f.Count(sharedFetch) != 0 {
		t.Errorf("oc_next read to %q, %d documents, the file downloaded %d times", cr.cursors["im:oc_next"], len(res.Docs), cr.f.Count(sharedFetch))
	}
}

// record notes every request from here on.
func (cr *chatRuns) record() *[]string {
	calls := &[]string{}
	cr.via(func(r *http.Request) (*http.Response, error) {
		var body []byte
		if r.Body != nil {
			body, _ = io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		*calls = append(*calls, fmt.Sprintf("%s %s %s", r.Method, r.URL.RequestURI(), body))
		return http.DefaultTransport.RoundTrip(r)
	})
	return calls
}

type transport func(*http.Request) (*http.Response, error)

func (send transport) RoundTrip(r *http.Request) (*http.Response, error) { return send(r) }

func (cr *chatRuns) via(send transport) { cr.s.http = &http.Client{Transport: send} }

// All the search over all chats adds to a run is its own requests, one for each message nothing else read, and those
// messages. The chats' order, cursors and turn, the known single chats and what the run says of itself stay.
func TestRecentSearchOnlyAddsMessages(t *testing.T) {
	chatRun := func(searches bool) ([]string, wire.Result, map[string]string) {
		cr := newChatRuns(t, "oc_slow", "oc_team", "oc_next")
		cr.lastRead(time.Hour, "oc_slow", "oc_team")
		cr.lastRead(15*time.Minute, "oc_next", "oc_friend")
		cr.cursors[p2pChatsResource] = `{"oc_friend":"Friend"}`
		cr.slow(90*time.Second, listPath, "oc_slow", "oc_team")
		if !searches {
			delete(cr.cursors, recentSearchResource)
		}
		calls := cr.record()
		start := cr.clk.Now()
		res := cr.after(0, searchedMsg{id: "om_root", chat: "oc_team", topic: "omt_old", at: start.Add(-3 * time.Hour)}, lateReply("om_late"),
			searchedMsg{id: "om_team", chat: "oc_team"}, searchedMsg{id: "om_next1", chat: "oc_next"}, searchedMsg{id: "om_next2", chat: "oc_next"},
			searchedMsg{id: "om_friend", chat: "oc_friend", p2p: true}, searchedMsg{id: "om_friend2", chat: "oc_friend2", p2p: true})
		moved := MovedCursors(res)
		if got := moved[recentSearchResource]; got != syncreadtest.Secs(start) {
			t.Errorf("searched to %q, want the start of the run", got)
		}
		delete(moved, recentSearchResource)
		return *calls, res, moved
	}
	plainCalls, plain, plainMoved := chatRun(false)
	calls, res, moved := chatRun(true)

	var added []string
	rest := slices.DeleteFunc(slices.Clone(calls), func(c string) bool {
		own := strings.Contains(c, "/search/v2/message") && !strings.Contains(c, searchChatTypeP2P)
		for _, id := range []string{"om_late", "om_next1", "om_next2"} {
			own = own || strings.HasPrefix(c, "GET "+listPath+"/"+id+"?")
		}
		if own {
			added = append(added, c)
		}
		return own
	})
	if len(added) != 4 {
		t.Errorf("the search and its three messages took %d requests:\n%s", len(added), strings.Join(added, "\n"))
	}
	if !slices.Equal(rest, plainCalls) {
		t.Errorf("the other requests were\n%s\nwant\n%s", strings.Join(rest, "\n"), strings.Join(plainCalls, "\n"))
	}
	if !maps.Equal(moved, plainMoved) || moved[imRoundRobinCursor] != "oc_team" {
		t.Errorf("moved %v, want %v", moved, plainMoved)
	}
	if res.Partial != plain.Partial || !slices.Equal(res.Completed, plain.Completed) || len(res.Errors) != 0 {
		t.Errorf("partial %v, completed %v, errors %v; want %v, %v and none", res.Partial, res.Completed, res.Errors, plain.Partial, plain.Completed)
	}
	wantMessages(t, plain, "om_team", "om_friend", "om_friend2")
	wantMessages(t, res, "om_team", "om_friend", "om_friend2", "om_late", "om_next1", "om_next2")
}

// The first run notes the time and searches nothing. The next ones go back half an hour more, so a message that search
// takes 20 minutes to find is not lost.
func TestRecentSearchStartsWithTheFirstRunAndLooksBack(t *testing.T) {
	cr := newChatRuns(t, "oc_team")
	cr.lastRead(0, "oc_team")
	delete(cr.cursors, recentSearchResource)
	first := cr.clk.Now()
	cr.run()
	if asked := cr.fs.asked(false); len(asked) != 0 || cr.cursors[recentSearchResource] != syncreadtest.Secs(first) {
		t.Errorf("the first run searched %v and noted %q", asked, cr.cursors[recentSearchResource])
	}

	m := lateReply("om_late")
	m.at, m.unfound = first.Add(2*time.Minute), true
	wantMessages(t, cr.after(12*time.Minute, m))
	cr.fs.msgs[0].unfound = false
	wantMessages(t, cr.after(10*time.Minute), "om_late")

	span := func(from, to time.Duration) [2]int64 { return [2]int64{first.Add(from).Unix(), first.Add(to).Unix()} }
	if asked, want := cr.fs.asked(false), [][2]int64{span(-30*time.Minute, 12*time.Minute), span(-18*time.Minute, 22*time.Minute)}; !slices.Equal(asked, want) {
		t.Errorf("searched %v, want %v", asked, want)
	}
	if asked, want := cr.fs.asked(true)[1:], [][2]int64{span(-5*time.Minute, 12*time.Minute), span(7*time.Minute, 22*time.Minute)}; !slices.Equal(asked, want) {
		t.Errorf("searched single chats for %v, want %v", asked, want)
	}
}

// Documents keep the last fifth of the run, however much there is to store. The rest comes with the next run, and
// nothing is asked for twice.
func TestRecentSearchLeavesDocumentsTheirTime(t *testing.T) {
	cr := newChatRuns(t, "oc_team")
	cr.lastRead(15*time.Minute, "oc_team")
	var msgs []searchedMsg
	for i := range 20 {
		m := lateReply(fmt.Sprintf("om_late%d", i))
		m.at, m.text = cr.clk.Now().Add(-time.Minute), "see "+sharedLink
		msgs = append(msgs, m)
	}
	cr.fs.post(msgs...)
	for _, m := range msgs {
		cr.slow(20*time.Second, listPath+"/"+m.id)
	}
	start, reached := cr.clk.Now(), time.Duration(0)
	const metadata = "/open-apis/drive/v1/metas/batch_query"
	fetch := cr.f.Handler(metadata)
	cr.f.Handle(metadata, func(w http.ResponseWriter, r *http.Request) {
		reached = cr.clk.Now().Sub(start)
		fetch(w, r)
	})

	res := cr.run()
	if len(res.Messages) != 12 || len(res.Docs) != 1 || reached != 4*time.Minute || res.Partial {
		t.Errorf("%d messages, then %d documents after %v (partial: %v), want 12, then 1 after 4m0s", len(res.Messages), len(res.Docs), reached, res.Partial)
	}
	wantMessages(t, cr.after(11*time.Minute), "om_late12", "om_late13", "om_late14", "om_late15", "om_late16", "om_late17", "om_late18", "om_late19")
	for _, m := range msgs {
		if n := cr.f.Count(listPath + "/" + m.id); n != 1 {
			t.Errorf("%s was asked for %d times", m.id, n)
		}
	}
}

func answerRefused(w http.ResponseWriter) {
	syncreadtest.WriteCode(w, http.StatusBadRequest, 99992402, "field validation failed")
}

func answerRateLimited(w http.ResponseWriter) {
	syncreadtest.WriteCode(w, http.StatusTooManyRequests, codeRateLimited, "request trigger frequency limit")
}

// What was found before a failure is kept, and the next run goes on from there. The failure itself is a line in the log.
func TestRecentSearchFailureKeepsWhatWasFound(t *testing.T) {
	const middle = listPath + "/om_late99"
	for name, c := range map[string]struct {
		answer  func(http.ResponseWriter)
		message bool   // reading the message of 100 minutes ago fails, else searching what is over an hour old
		log     string // what the log says
	}{
		"a window is refused":       {answerRefused, false, "search recent messages: other field validation failed"},
		"a window is rate limited":  {answerRateLimited, false, "search recent messages: rate_limited request trigger frequency limit"},
		"a message is rate limited": {answerRateLimited, true, "get message: rate_limited request trigger frequency limit"},
	} {
		t.Run(name, func(t *testing.T) {
			cr := newChatRuns(t, "oc_team")
			cr.lastRead(0, "oc_team")
			cr.lastRead(4 * time.Hour)
			now := cr.clk.Now()
			var msgs []searchedMsg
			for i := range 150 { // one window gives 100
				m := lateReply(fmt.Sprintf("om_late%d", i))
				m.at = now.Add(-time.Duration(i+1) * time.Minute)
				msgs = append(msgs, m)
			}
			cr.fs.post(msgs...)
			failing := true
			cr.fs.fail = func(w http.ResponseWriter, p2p bool, _, to int64) bool {
				if !failing || c.message || p2p || to > now.Add(-time.Hour).Unix() {
					return false
				}
				c.answer(w)
				return true
			}
			read := cr.f.Handler(middle)
			cr.f.Handle(middle, func(w http.ResponseWriter, r *http.Request) {
				if failing && c.message {
					c.answer(w)
					return
				}
				read(w, r)
			})

			res := cr.run()
			for _, m := range msgs[:60] {
				if cr.stored[m.id] != 1 {
					t.Errorf("%s was found before the failure and handed over %d times", m.id, cr.stored[m.id])
				}
			}
			if want := []wire.ResourceError{{Resource: recentSearchErrors, Kind: wire.ErrKindUnreadable, Detail: "lark " + c.log}}; !slices.Equal(res.Errors, want) || res.Partial {
				t.Errorf("errors = %+v (partial: %v), want %+v", res.Errors, res.Partial, want)
			}
			if gaps := parseSearchProgress(cr.cursors[recentSearchResource]).Gaps; len(gaps) != 1 || gaps[0][1] > now.Add(-time.Hour).Unix() {
				t.Errorf("left to search: %v", gaps)
			}
			failing = false
			cr.after(15 * time.Minute)
			cr.wantEachOnce(msgs)
		})
	}
}

func TestRecentSearchPassesOnWhatEndsTheRun(t *testing.T) {
	cr := newChatRuns(t, "oc_team")
	cr.lastRead(15*time.Minute, "oc_team")
	answer := func(w http.ResponseWriter) {
		syncreadtest.WriteCode(w, http.StatusUnauthorized, 99991668, "invalid access token")
	}
	cr.fs.fail = func(w http.ResponseWriter, p2p bool, _, _ int64) bool {
		if !p2p {
			answer(w)
		}
		return !p2p
	}
	_, err := cr.s.Run(t.Context(), cr.b, staticToken("tok"), cr.cursors, cr.idx)
	if e := asSyncError(err); e == nil || e.Kind != wire.ErrKindAuth {
		t.Errorf("with a refused token: %v", err)
	}

	answer = answerRefused
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cr.via(func(r *http.Request) (*http.Response, error) {
		resp, err := http.DefaultTransport.RoundTrip(r)
		if err == nil && resp.StatusCode == http.StatusBadRequest { // the caller gives up as the whole answer is there
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			resp.Body = io.NopCloser(bytes.NewReader(body))
			cancel()
		}
		return resp, err
	})
	if _, err := cr.s.Run(ctx, cr.b, staticToken("tok"), cr.cursors, cr.idx); !errors.Is(err, context.Canceled) {
		t.Errorf("after the caller gave up: %v", err)
	}
}

// Only the chat list has a chat's name and kind. A run without it does not search, and the next one covers its time.
func TestRecentSearchNeedsTheChatList(t *testing.T) {
	cr := newChatRuns(t, "oc_team")
	cr.lastRead(15*time.Minute, "oc_team")
	last := cr.cursors[recentSearchResource]
	chats := cr.f.Handler(chatsPath)
	cr.f.Handle(chatsPath, func(w http.ResponseWriter, _ *http.Request) { answerRefused(w) })
	wantMessages(t, cr.after(0, lateReply("om_late")))
	if asked := cr.fs.asked(false); len(asked) != 0 || cr.cursors[recentSearchResource] != last {
		t.Errorf("without the chat list it searched %v, to %q", asked, cr.cursors[recentSearchResource])
	}

	cr.f.Handle(chatsPath, chats)
	res := cr.after(15 * time.Minute)
	wantMessages(t, res, "om_late")
	if res.Messages[0].ChatName != "Name of oc_team" {
		t.Errorf("handed over as %+v", res.Messages[0])
	}
}

// A single chat that its own search could not bring is not taken for a group: its message waits for that search.
func TestRecentSearchLeavesUnknownChatsAlone(t *testing.T) {
	cr := newChatRuns(t, "oc_team")
	cr.lastRead(15*time.Minute, "oc_team")
	cr.fs.fail = func(w http.ResponseWriter, p2p bool, _, _ int64) bool {
		if p2p {
			answerRefused(w)
		}
		return p2p
	}
	wantMessages(t, cr.after(0, searchedMsg{id: "om_hi", chat: "oc_new", p2p: true}, lateReply("om_late")), "om_late")

	cr.fs.fail = nil
	res := cr.after(15 * time.Minute)
	wantMessages(t, res, "om_hi")
	if res.Messages[0].ChatType != wire.ChatP2P {
		t.Errorf("handed over as %+v", res.Messages[0])
	}
}

// A message is named the same whichever way it comes: in a single chat a bot, which no lookup names, goes by the chat's
// name, but not the owner. One in a single chat without a name is left to the chat's own reading, which asks for it.
func TestRecentSearchNamesMessagesAsTheirChatDoes(t *testing.T) {
	cr := newChatRuns(t, "oc_slow")
	cr.lastRead(time.Hour, "oc_slow")
	cr.lastRead(30*time.Minute, "oc_bot", "oc_unnamed")
	cr.lastRead(15 * time.Minute)
	cr.cursors[p2pChatsResource] = `{"oc_bot":"Helper","oc_unnamed":""}`
	cr.f.Data(chatsPath+"/oc_unnamed", map[string]any{"name": "Other helper"})
	cr.f.Data(chatsPath+"/oc_bot/members", map[string]any{"items": []any{}})
	cr.f.Handle("/open-apis/contact/v3/users/"+testOwner, func(w http.ResponseWriter, _ *http.Request) { answerRefused(w) })
	cr.slow(3*time.Minute, listPath, "oc_slow")    // all the time the chats have
	written := cr.clk.Now().Add(-23 * time.Minute) // too long ago for the search for single chats

	res := cr.after(0, searchedMsg{id: "om_bot", chat: "oc_bot", p2p: true, from: "cli_helper", at: written},
		searchedMsg{id: "om_own", chat: "oc_bot", p2p: true, from: testOwner, at: written},
		searchedMsg{id: "om_unnamed", chat: "oc_unnamed", p2p: true, from: "cli_other", at: written})
	wantMessages(t, res, "om_bot", "om_own")
	for _, m := range res.Messages {
		sender := "Helper"
		if m.ID == "om_own" {
			sender = "" // nothing names the owner here
		}
		if m.ChatName != "Helper" || m.SenderName != sender {
			t.Errorf("the search handed over %+v", m)
		}
	}

	res = cr.after(15 * time.Minute)
	wantMessages(t, res, "om_unnamed")
	if m := res.Messages[0]; m.ChatName != "Other helper" || m.SenderName != "Other helper" {
		t.Errorf("its chat handed over %+v", m)
	}
}

// The full run asks for the same with the chat runs' cursor there as without, and leaves it alone.
func TestFullRunLeavesRecentSearchAlone(t *testing.T) {
	fullRun := func(cursor bool) []string {
		cr := newChatRuns(t, "oc_team")
		cr.b.Mode, cr.b.Budget = wire.ModeFull, 20*time.Minute
		cr.lastRead(24*time.Hour, "oc_team")
		cr.cursors[searchResource] = cr.cursors[p2pSearchResource]
		if !cursor {
			delete(cr.cursors, recentSearchResource)
		}
		calls := cr.record()
		res := cr.after(0, lateReply("om_late"), searchedMsg{id: "om_team", chat: "oc_team"})
		wantMessages(t, res, "om_late", "om_team")
		if at, moved := MovedCursors(res)[recentSearchResource]; moved {
			t.Errorf("the full run moved search:recent to %q", at)
		}
		return *calls
	}
	if with, without := fullRun(true), fullRun(false); !slices.Equal(with, without) || len(with) == 0 {
		t.Errorf("requests with the cursor\n%s\nwithout\n%s", strings.Join(with, "\n"), strings.Join(without, "\n"))
	}
}
