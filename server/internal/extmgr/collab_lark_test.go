package extmgr

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/collabwire"
)

// The Feishu liaison (collab_lark.go, #24839): the owner's explicit "@bot /roundtable" opens a roundtable in the collab
// group bound to the topic, and the Agents' words come back into the topic from the same bot, 【name】 first. All ids
// and names are placeholders.

const (
	larkPlainChat = "oc_plain"
	larkRoundChat = "oc_round"
	larkTopicRoot = "om_root"
)

// fakeCollabTransport answers every turn with the member's name, at once, or once release is closed while hold is
// set; a summary turn (the chair's, on the owner's request) is answered as one.
type fakeCollabTransport struct {
	mu      sync.Mutex
	turns   []string
	prompts map[string][]string // member id -> the prompts it got
	hold    bool
	release chan struct{}
}

func (f *fakeCollabTransport) DispatchTurn(ctx context.Context, req collabwire.TurnDispatchRequest) (collabwire.TurnDispatchOutput, error) {
	id := string(req.Member.ParticipantID)
	f.mu.Lock()
	f.turns = append(f.turns, id)
	if f.prompts == nil {
		f.prompts = map[string][]string{}
	}
	f.prompts[id] = append(f.prompts[id], req.Prompt)
	hold, release := f.hold, f.release
	f.mu.Unlock()
	if hold {
		select {
		case <-release:
		case <-ctx.Done():
			return collabwire.TurnDispatchOutput{}, ctx.Err()
		}
	}
	if strings.HasPrefix(string(req.Permit.TurnID), "summary_") {
		return collabwire.TurnDispatchOutput{Text: "summary by " + req.Member.DisplayName, Tokens: 10}, nil
	}
	return collabwire.TurnDispatchOutput{Text: "view of " + req.Member.DisplayName, Tokens: 10}, nil
}

// holdTurns makes every later turn wait until the returned func is called (or the turn is cancelled).
func (f *fakeCollabTransport) holdTurns() func() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hold, f.release = true, make(chan struct{})
	ch := f.release
	var once sync.Once
	return func() {
		once.Do(func() {
			f.mu.Lock()
			f.hold = false
			f.mu.Unlock()
			close(ch)
		})
	}
}

func (f *fakeCollabTransport) turnsOf(id string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, t := range f.turns {
		if t == id {
			n++
		}
	}
	return n
}

func (f *fakeCollabTransport) lastPrompt(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.prompts[id]
	if len(p) == 0 {
		return ""
	}
	return p[len(p)-1]
}

type larkWorld struct {
	*botWorld
	mux   http.Handler
	tok   string
	tr    *fakeCollabTransport
	tplID string
}

// newLarkWorld is a paired bot with group collaboration on and a template of a chair and two speakers; liaison says
// whether the Feishu liaison is turned on with it.
func newLarkWorld(t *testing.T, liaison bool) *larkWorld {
	t.Helper()
	w := newBotWorld(t)
	w.pair(t)
	tr := &fakeCollabTransport{}
	w.h.collab.transport = tr
	w.h.cfg.PublicURL = "https://persona.example.com/" // set before anything relays: the liaison's worker reads it
	w.api.chatMode(larkRoundChat, "topic")             // the topic group chat of the tests below; larkPlainChat is ordinary
	t.Cleanup(w.h.stopCollab)
	lw := &larkWorld{botWorld: w, mux: w.h.routes(), tok: deviceToken("phone-lark", roleFull), tr: tr}
	if code, out := call(t, lw.mux, http.MethodPut, "/api/v1/settings/collab", lw.tok, `{"enabled":true}`); code != http.StatusOK {
		t.Fatalf("collab on: %d %v", code, out)
	}
	code, created := call(t, lw.mux, http.MethodPost, "/api/v1/collab/groups", lw.tok, `{"name":"Panel","members":[
		{"participant_id":"host","display_name":"Host","kind":"persona_agent","role":"chair",
		 "binding":{"endpoint_kind":"persona_conversation","conversation_id":"conv-host"}},
		{"participant_id":"claude","display_name":"Claude","kind":"coding_agent","role":"member",
		 "binding":{"endpoint_kind":"persona_conversation","conversation_id":"conv-claude"}},
		{"participant_id":"codex","display_name":"Codex","kind":"coding_agent","role":"member",
		 "binding":{"endpoint_kind":"persona_conversation","conversation_id":"conv-codex"}}]}`)
	if code != http.StatusCreated {
		t.Fatalf("template: %d %v", code, created)
	}
	lw.tplID = created["group"].(map[string]any)["id"].(string)
	if liaison {
		lw.liaison(t, true)
	}
	return lw
}

func (lw *larkWorld) liaison(t *testing.T, on bool) {
	t.Helper()
	body := fmt.Sprintf(`{"enabled":%v,"template_group_id":%q}`, on, lw.tplID)
	if code, out := call(t, lw.mux, http.MethodPut, "/api/v1/settings/collab/lark", lw.tok, body); code != http.StatusOK || out["enabled"] != on {
		t.Fatalf("liaison %v: %d %v", on, code, out)
	}
}

func (lw *larkWorld) groups(t *testing.T) int {
	t.Helper()
	_, out := call(t, lw.mux, http.MethodGet, "/api/v1/collab/groups", lw.tok, "")
	return len(out["groups"].([]any))
}

// roundtableEvent is the owner's (or from's) message in the topic of larkTopicRoot; id == larkTopicRoot is the topic's
// first message.
func roundtableEvent(id, from, text string, mentions []map[string]any) []byte {
	extra := map[string]any{"chat_type": "group", "chat_id": larkRoundChat, "thread_id": "omt_round"}
	if id != larkTopicRoot {
		extra["root_id"] = larkTopicRoot
	}
	if mentions != nil {
		extra["mentions"] = mentions
	}
	return botMessageEvent(id, from, "text", textContent(text), extra)
}

func (lw *larkWorld) settle(t *testing.T) {
	t.Helper()
	lw.h.collab.mu.Lock()
	x := lw.h.collab.executor
	lw.h.collab.mu.Unlock()
	if x != nil {
		x.Wait()
	}
	eventually(t, 5*time.Second, "the liaison's queue drained", lw.h.collabLarkIdle)
}

// bound is the collab group of the one topic bound so far.
func (lw *larkWorld) bound(t *testing.T) collabLarkBinding {
	t.Helper()
	lw.h.collabLark.mu.Lock()
	defer lw.h.collabLark.mu.Unlock()
	if n := len(lw.h.collabLark.state.Bindings); n != 1 {
		t.Fatalf("%d topics bound, want 1: %+v", n, lw.h.collabLark.state.Bindings)
	}
	return lw.h.collabLark.state.Bindings[0]
}

// The owner's explicit @bot /圆桌 opens a roundtable; the Agents' statements come back into the topic, in its thread,
// from the same bot, 【name】 first; a second trigger in the same topic uses the same group.
func TestCollabLarkOwnerOpensARoundtableInTheTopicsGroup(t *testing.T) {
	lw := newLarkWorld(t, true)
	before := lw.groups(t)
	lw.send(t, roundtableEvent(larkTopicRoot, "ou_me", "@_user_1 /圆桌 下季度的发布节奏", atBot))
	lw.api.find(t, "/open-apis/im/v1/messages/"+larkTopicRoot+"/reply", "Claude", "Codex", `"reply_in_thread":true`)
	lw.settle(t)
	b := lw.bound(t)
	if b.ChatID != larkRoundChat || b.RootID != larkTopicRoot || lw.groups(t) != before+1 {
		t.Fatalf("binding %+v, groups %d → %d", b, before, lw.groups(t))
	}
	for _, name := range []string{"Claude", "Codex"} {
		call := lw.api.find(t, "/open-apis/im/v1/messages/"+larkTopicRoot+"/reply", "【"+name+"】view of "+name)
		if !strings.Contains(call, `"reply_in_thread":true`) {
			t.Fatalf("%s's statement is not in the topic's thread: %s", name, call)
		}
	}
	if n := lw.api.count("【Claude】view of Claude"); n != 1 {
		t.Fatalf("Claude's statement was posted %d times", n)
	}
	if n := lw.api.count("GET /open-apis/im/v1/chats/" + larkRoundChat); n != 1 {
		t.Fatalf("the topic group chat's kind was read %d times, want once", n)
	}
	// The run's own group, not the template, holds the statements.
	_, detail := call(t, lw.mux, http.MethodGet, "/api/v1/collab/groups/"+string(b.GroupID), lw.tok, "")
	if run, _ := detail["runs"].([]any); len(run) != 1 {
		t.Fatalf("runs in the bound group: %v", detail["runs"])
	}

	// The same topic, later: the same group, never a second one.
	_, _ = call(t, lw.mux, http.MethodPost, "/api/v1/collab/groups/"+string(b.GroupID)+"/takeover", lw.tok, `{"reason":"next"}`)
	lw.send(t, roundtableEvent("om_again", "ou_me", "@_user_1 /roundtable second pass", atBot))
	lw.api.find(t, "/open-apis/im/v1/messages/om_again/reply")
	lw.settle(t)
	if again := lw.bound(t); again != b || lw.groups(t) != before+1 {
		t.Fatalf("the topic moved to %+v (was %+v), groups %d", again, b, lw.groups(t))
	}
	_, detail = call(t, lw.mux, http.MethodGet, "/api/v1/collab/groups/"+string(b.GroupID), lw.tok, "")
	if runs, _ := detail["runs"].([]any); len(runs) != 2 {
		t.Fatalf("the second roundtable did not open in the bound group: %v", detail["runs"])
	}
}

// Chatter never opens one: no @ of the bot, an @ without the command, the command without the @, someone else's
// message, a forward-looking word that only starts like the command, and the liaison turned off.
func TestCollabLarkChatterDoesNotTrigger(t *testing.T) {
	lw := newLarkWorld(t, true)
	otherAt := []map[string]any{{"key": "@_user_1", "id": map[string]any{"open_id": "ou_someone"}, "name": "Someone"}}
	cases := []struct {
		name, id, from, text string
		mentions             []map[string]any
	}{
		{"plain chat", "om_c1", "ou_me", "我们聊聊发布节奏吧", nil},
		{"the bot without the command", "om_c2", "ou_me", "@_user_1 你觉得呢", atBot},
		{"the command without the bot", "om_c3", "ou_me", "/圆桌 发布节奏", nil},
		{"the command at someone else", "om_c4", "ou_me", "@_user_1 /roundtable release", otherAt},
		{"the command not first", "om_c5", "ou_me", "@_user_1 please /roundtable release", atBot},
		{"a longer word", "om_c6", "ou_me", "@_user_1 /roundtables release", atBot},
		{"no topic", "om_c7", "ou_me", "@_user_1 /圆桌", atBot},
		{"someone else", "om_c8", "ou_stranger", "@_user_1 /圆桌 发布节奏", atBot},
	}
	before := lw.groups(t)
	for _, c := range cases {
		lw.send(t, roundtableEvent(c.id, c.from, c.text, c.mentions))
	}
	lw.liaison(t, false)
	lw.send(t, roundtableEvent("om_off", "ou_me", "@_user_1 /圆桌 发布节奏", atBot))
	// The owner's /ai from the same chat still goes through as before: it is handed to the assistant, so every
	// message before it has been through the bot too.
	lw.send(t, roundtableEvent("om_marker", "ou_me", "@_user_1 /ai marker", atBot))
	eventually(t, 5*time.Second, "the marker handed", func() bool {
		got := lw.handed()
		return len(got) > 0 && got[len(got)-1] == "om_marker"
	})
	lw.settle(t)
	if n := lw.groups(t); n != before {
		t.Fatalf("chatter made %d group(s)", n-before)
	}
	lw.h.collabLark.mu.Lock()
	n := len(lw.h.collabLark.state.Bindings)
	lw.h.collabLark.mu.Unlock()
	if n != 0 {
		t.Fatalf("chatter bound %d topic(s)", n)
	}
	for _, c := range append(cases, struct {
		name, id, from, text string
		mentions             []map[string]any
	}{name: "liaison off", id: "om_off"}) {
		if lw.api.count("/open-apis/im/v1/messages/"+c.id+"/reply") != 0 {
			t.Fatalf("%s: the bot answered", c.name)
		}
	}
	if lw.api.count("【") != 0 {
		t.Fatal("something was relayed into Feishu")
	}
}

// Nothing leaves without the owner's say: a roundtable in a group no topic is bound to, a bound group's roundtable
// after the liaison is turned off, and the owner's own words in a bound group stay in the hub.
func TestCollabLarkRelaysNothingUnauthorized(t *testing.T) {
	lw := newLarkWorld(t, true)
	// A roundtable in the template itself: no topic is bound to it.
	if code, out := call(t, lw.mux, http.MethodPost, "/api/v1/collab/groups/"+lw.tplID+"/roundtable", lw.tok, `{"topic":"in the hub"}`); code != http.StatusOK {
		t.Fatalf("roundtable: %d %v", code, out)
	}
	lw.settle(t)
	if len(lw.tr.turns) == 0 {
		t.Fatal("the template's roundtable never ran")
	}
	if n := lw.api.count("【"); n != 0 {
		t.Fatalf("an unbound group's statements went to Feishu (%d)", n)
	}

	// Bind a topic, then turn the liaison off: the next roundtable there stays in the hub.
	lw.send(t, roundtableEvent(larkTopicRoot, "ou_me", "@_user_1 /roundtable first", atBot))
	lw.api.find(t, "【Claude】view of Claude")
	lw.settle(t)
	sent := lw.api.count("【")
	b := lw.bound(t)
	lw.liaison(t, false)
	_, _ = call(t, lw.mux, http.MethodPost, "/api/v1/collab/groups/"+string(b.GroupID)+"/takeover", lw.tok, `{}`)
	turns := len(lw.tr.turns)
	if code, out := call(t, lw.mux, http.MethodPost, "/api/v1/collab/groups/"+string(b.GroupID)+"/roundtable", lw.tok, `{"topic":"after off"}`); code != http.StatusOK {
		t.Fatalf("roundtable: %d %v", code, out)
	}
	lw.settle(t)
	if len(lw.tr.turns) == turns {
		t.Fatal("the second roundtable never ran")
	}
	if n := lw.api.count("【"); n != sent {
		t.Fatalf("%d statement(s) went to Feishu with the liaison off", n-sent)
	}

	// On again: the owner's own message in the bound group is not relayed.
	lw.liaison(t, true)
	if code, out := call(t, lw.mux, http.MethodPost, "/api/v1/messaging/collab/conversations/"+string(b.GroupID)+"/messages", lw.tok,
		`{"client_id":"c-owner","text":"owner's private note"}`); code != http.StatusOK {
		t.Fatalf("owner message: %d %v", code, out)
	}
	lw.settle(t)
	if lw.api.count("owner's private note") != 0 {
		t.Fatal("the owner's own words went to Feishu")
	}
}

// Turning the liaison on needs a template that can hold a roundtable, and full access.
func TestCollabLarkSettingChecksTheTemplate(t *testing.T) {
	lw := newLarkWorld(t, false)
	_, out := call(t, lw.mux, http.MethodGet, "/api/v1/settings/collab/lark", lw.tok, "")
	if out["enabled"] != false {
		t.Fatalf("default = %v, want off", out)
	}
	code, created := call(t, lw.mux, http.MethodPost, "/api/v1/collab/groups", lw.tok, `{"name":"No chair","members":[
		{"participant_id":"claude","display_name":"Claude","kind":"coding_agent","role":"member",
		 "binding":{"endpoint_kind":"persona_conversation","conversation_id":"conv-claude"}}]}`)
	if code != http.StatusCreated {
		t.Fatalf("group: %d %v", code, created)
	}
	noChair := created["group"].(map[string]any)["id"].(string)
	for _, body := range []string{`{"enabled":true}`, `{"enabled":true,"template_group_id":"` + noChair + `"}`,
		`{"enabled":true,"template_group_id":"grp_missing"}`, `{}`, `{"enabled":true,"other":1}`} {
		if code, out := call(t, lw.mux, http.MethodPut, "/api/v1/settings/collab/lark", lw.tok, body); code != http.StatusBadRequest {
			t.Fatalf("%s: %d %v", body, code, out)
		}
	}
	watch := deviceToken("watch-lark", roleAnswer)
	if code, _ := call(t, lw.mux, http.MethodPut, "/api/v1/settings/collab/lark", watch, `{"enabled":false}`); code != http.StatusForbidden {
		t.Fatalf("an answer-only device changed it: %d", code)
	}
}

// detail is the bound group's detail as the apps read it.
func (lw *larkWorld) detail(t *testing.T, group collabwire.GroupID) map[string]any {
	t.Helper()
	code, out := call(t, lw.mux, http.MethodGet, "/api/v1/collab/groups/"+string(group), lw.tok, "")
	if code != http.StatusOK {
		t.Fatalf("detail: %d %v", code, out)
	}
	return out
}

func groupEpoch(d map[string]any) float64 { return d["group"].(map[string]any)["epoch"].(float64) }

func activeRunStatus(d map[string]any) string {
	if r, ok := d["active_run"].(map[string]any); ok {
		return r["status"].(string)
	}
	return ""
}

// ownerMessages are the owner's own messages in the group, their words.
func ownerMessages(d map[string]any) []string {
	var out []string
	for _, raw := range d["messages"].([]any) {
		m := raw.(map[string]any)
		if m["sender_id"] == string(collabOwnerID) && m["kind"] == "statement" {
			out = append(out, m["text"].(string))
		}
	}
	return out
}

// inTopic is the owner's @bot message in the topic of larkTopicRoot, once the bot has answered it (the bot takes
// messages in its own goroutine), with every turn it started run.
func (lw *larkWorld) inTopic(t *testing.T, id, words string) {
	t.Helper()
	lw.send(t, roundtableEvent(id, "ou_me", "@_user_1 "+words, atBot))
	lw.api.find(t, "/open-apis/im/v1/messages/"+id+"/reply")
	lw.settle(t)
}

// The owner's words in a bound topic: summary closes the roundtable through its chair, and the Messages link follows
// it; stop ends the round in flight; /ask and 让…再看一下 hand the next turn to one member; anything else takes over
// (epoch + 1) and is kept as the owner's message. Someone else's words, and the owner's without the @, change nothing.
func TestCollabLarkOwnerInterjectsInTheTopic(t *testing.T) {
	lw := newLarkWorld(t, true)
	lw.send(t, roundtableEvent(larkTopicRoot, "ou_me", "@_user_1 /圆桌 发布节奏", atBot))
	lw.api.find(t, "【Codex】view of Codex")
	lw.settle(t)
	b := lw.bound(t)

	// 总结: every statement is in, so the chair closes the roundtable; the summary and then the link come back.
	lw.inTopic(t, "om_sum", "总结")
	sum := lw.api.find(t, "/open-apis/im/v1/messages/"+larkTopicRoot+"/reply", "【Host】summary by Host", `"reply_in_thread":true`)
	link := lw.api.find(t, "/open-apis/im/v1/messages/"+larkTopicRoot+"/reply", "https://persona.example.com/messages/source/collab/"+string(b.GroupID))
	if sum == link || lw.api.count("https://persona.example.com/messages/source/collab/") != 1 {
		t.Fatalf("the link is not one line of its own after the summary:\n%s\n%s", sum, link)
	}
	if p := lw.tr.lastPrompt("host"); !strings.Contains(p, "Claude: view of Claude") || !strings.Contains(p, "Codex: view of Codex") || !strings.Contains(p, "简体中文") {
		t.Fatalf("the chair's summary prompt lacks the statements or the owner's language:\n%s", p)
	}
	d := lw.detail(t, b.GroupID)
	runs := d["runs"].([]any)
	if st := runs[len(runs)-1].(map[string]any)["status"]; st != "converged" {
		t.Fatalf("the summarised roundtable is %v, want converged", st)
	}

	// 停 while a member is still speaking: the round ends, nothing that member says later comes out.
	release := lw.tr.holdTurns()
	defer release()
	lw.send(t, roundtableEvent("om_rt2", "ou_me", "@_user_1 /roundtable second pass", atBot))
	eventually(t, 5*time.Second, "a turn in flight", func() bool { return activeRunStatus(lw.detail(t, b.GroupID)) == "running" })
	epochBefore := groupEpoch(lw.detail(t, b.GroupID))
	// Someone else's 停 and the owner's words without the @ change nothing.
	lw.send(t, roundtableEvent("om_x_stop", "ou_stranger", "@_user_1 停", atBot))
	lw.send(t, roundtableEvent("om_no_at", "ou_me", "停", nil))
	// A marker that changes nothing: once it is answered, the two before it have been through.
	lw.send(t, roundtableEvent("om_mark", "ou_me", "@_user_1 /ask Nobody", atBot))
	lw.api.find(t, "/open-apis/im/v1/messages/om_mark/reply", "Nobody")
	if d := lw.detail(t, b.GroupID); activeRunStatus(d) != "running" || groupEpoch(d) != epochBefore {
		t.Fatalf("someone else's 停 or the owner's without the @ changed the round: %v, epoch %v → %v", activeRunStatus(d), epochBefore, groupEpoch(d))
	}
	lw.send(t, roundtableEvent("om_stop", "ou_me", "@_user_1 停", atBot))
	lw.api.find(t, "/open-apis/im/v1/messages/om_stop/reply")
	release()
	lw.settle(t)
	if lw.api.count("/open-apis/im/v1/messages/om_x_stop/reply") != 0 || lw.api.count("/open-apis/im/v1/messages/om_no_at/reply") != 0 {
		t.Fatal("the bot answered someone else's 停, or the owner's without the @")
	}
	d = lw.detail(t, b.GroupID)
	if activeRunStatus(d) != "" {
		t.Fatalf("the round is still active after 停: %v", d["active_run"])
	}
	if n := lw.api.count("view of"); n != 2 {
		t.Fatalf("%d statements relayed, want the first round's 2 only (the held turn was stopped)", n)
	}

	// /ask Codex <what to add>: Codex alone takes the next turn and sees the owner's words.
	before := lw.tr.turnsOf("claude")
	lw.inTopic(t, "om_ask", "/ask codex 补充一下回滚方案")
	if p := lw.tr.lastPrompt("codex"); !strings.Contains(p, "@codex 补充一下回滚方案") {
		t.Fatalf("Codex's turn lacks the owner's ask:\n%s", p)
	}
	if lw.tr.turnsOf("claude") != before {
		t.Fatal("/ask Codex woke Claude too")
	}
	if n := lw.api.count("【Codex】view of Codex"); n != 2 {
		t.Fatalf("Codex's second answer was relayed %d times in all, want 2", n)
	}
	// 让 Claude 再看一下: the same, in words.
	lw.inTopic(t, "om_ask2", "让 Claude 再看一下")
	if lw.tr.turnsOf("claude") != before+1 {
		t.Fatal("让 Claude 再看一下 did not reach Claude")
	}
	// An unknown name: a hint, nobody woken.
	turns := len(lw.tr.turns)
	lw.inTopic(t, "om_ask3", "/ask Nobody 看看")
	lw.api.find(t, "/open-apis/im/v1/messages/om_ask3/reply", "Nobody", "Claude")
	if len(lw.tr.turns) != turns {
		t.Fatal("an unknown name woke someone")
	}

	// Anything else takes over: epoch + 1, the words kept as the owner's, never sent back out.
	epoch := groupEpoch(lw.detail(t, b.GroupID))
	lw.inTopic(t, "om_take", "我觉得应该先发安卓")
	d = lw.detail(t, b.GroupID)
	if groupEpoch(d) != epoch+1 || !slices.Contains(ownerMessages(d), "我觉得应该先发安卓") {
		t.Fatalf("takeover: epoch %v → %v, owner messages %q", epoch, groupEpoch(d), ownerMessages(d))
	}
	if lw.api.count("【Owner】") != 0 || lw.api.count("先发安卓") != 0 {
		t.Fatal("the owner's own words went back out")
	}
	if len(lw.tr.turns) != turns {
		t.Fatal("the takeover woke someone")
	}
}

// "/圆桌 <topic> 成员：…" seats only the named members of the template, with its chair; a name that matches nobody
// gets a hint and opens nothing.
func TestCollabLarkNamedMembers(t *testing.T) {
	lw := newLarkWorld(t, true)
	before := lw.groups(t)
	lw.send(t, roundtableEvent(larkTopicRoot, "ou_me", "@_user_1 /圆桌 发布节奏 成员：Fable、Carbon", atBot))
	lw.api.find(t, "/open-apis/im/v1/messages/"+larkTopicRoot+"/reply", "Fable", "Carbon", "Claude")
	lw.settle(t)
	lw.h.collabLark.mu.Lock()
	n := len(lw.h.collabLark.state.Bindings)
	lw.h.collabLark.mu.Unlock()
	if lw.groups(t) != before || n != 0 || len(lw.tr.turns) != 0 {
		t.Fatalf("unknown names opened something: groups %d → %d, bindings %d, turns %v", before, lw.groups(t), n, lw.tr.turns)
	}

	lw.send(t, roundtableEvent("om_named", "ou_me", "@_user_1 /圆桌 发布节奏 成员：codex", atBot))
	opened := lw.api.find(t, "/open-apis/im/v1/messages/om_named/reply", "Codex")
	lw.settle(t)
	if strings.Contains(opened, "Claude") || !strings.Contains(opened, "Host") {
		t.Fatalf("the opening note seats the wrong members: %s", opened)
	}
	if lw.tr.turnsOf("codex") != 1 || lw.tr.turnsOf("claude") != 0 {
		t.Fatalf("turns %v, want Codex alone", lw.tr.turns)
	}
	if lw.api.count("【Codex】view of Codex") != 1 || lw.api.count("【Claude】") != 0 {
		t.Fatal("the relayed statements are not Codex's alone")
	}
}

func TestCollabLarkParsesCommands(t *testing.T) {
	for _, c := range []struct {
		in, topic string
		names     []string
		ok        bool
	}{
		{"/圆桌 发布节奏", "发布节奏", nil, true},
		{"/圆桌 发布节奏 成员：Fable、Carbon", "发布节奏", []string{"Fable", "Carbon"}, true},
		{"/roundtable release members: Fable, Carbon", "release", []string{"Fable", "Carbon"}, true},
		{"/roundtable release 成员:Fable，Carbon", "release", []string{"Fable", "Carbon"}, true},
		{"/圆桌 成员：Fable", "", nil, false},
		{"/roundtables x", "", nil, false},
	} {
		topic, names, ok := collabLarkCommand(c.in)
		if ok != c.ok || topic != c.topic || !slices.Equal(names, c.names) {
			t.Errorf("%q → %q %q %v, want %q %q %v", c.in, topic, names, ok, c.topic, c.names, c.ok)
		}
	}
	for _, c := range []struct{ in, kind, name, extra string }{
		{"停", collabLarkStop, "", ""},
		{"/stop", collabLarkStop, "", ""},
		{"总结。", collabLarkSummary, "", ""},
		{"/summary", collabLarkSummary, "", ""},
		{"/ask Fable 看看回滚", collabLarkAsk, "Fable", "看看回滚"},
		{"让 Carbon 再看一下", collabLarkAsk, "Carbon", ""},
		{"让Carbon再看一下，重点是性能", collabLarkAsk, "Carbon", "重点是性能"},
		{"停一下我想想", collabLarkTakeover, "", "停一下我想想"},
		{"/asking x", collabLarkTakeover, "", "/asking x"},
	} {
		kind, name, extra := collabLarkInterjection(c.in)
		if kind != c.kind || name != c.name || extra != c.extra {
			t.Errorf("%q → %s %q %q, want %s %q %q", c.in, kind, name, extra, c.kind, c.name, c.extra)
		}
	}
}

// The link is built from the hub's public address only: none configured, no link.
func TestCollabLarkGroupLinkUsesThePublicAddress(t *testing.T) {
	h := newTestManager(t)
	for _, c := range []struct{ base, want string }{
		{"https://persona.example.com", "https://persona.example.com/messages/source/collab/grp_1"},
		{"https://example.com/persona/", "https://example.com/persona/messages/source/collab/grp_1"},
		{"", ""},
		{"not a url", ""},
	} {
		h.cfg.PublicURL = c.base
		got, ok := h.collabLarkGroupLink("grp_1")
		if got != c.want || ok != (c.want != "") {
			t.Errorf("%q → %q %v, want %q", c.base, got, ok, c.want)
		}
	}
}

// plainEvent is the owner's message in an ordinary group chat's main stream (no topic, no thread).
func plainEvent(id, chat, text string, mentions []map[string]any) []byte {
	extra := map[string]any{"chat_type": "group", "chat_id": chat}
	if mentions != nil {
		extra["mentions"] = mentions
	}
	return botMessageEvent(id, "ou_me", "text", textContent(text), extra)
}

// inPlain is the owner's @bot message in larkPlainChat, once the bot has answered it, with the turns it started run.
func (lw *larkWorld) inPlain(t *testing.T, id, words string) string {
	t.Helper()
	lw.send(t, plainEvent(id, larkPlainChat, "@_user_1 "+words, atBot))
	got := lw.api.find(t, "/open-apis/im/v1/messages/"+id+"/reply")
	lw.settle(t)
	return got
}

func notInThread(t *testing.T, call string) {
	t.Helper()
	if strings.Contains(call, `"reply_in_thread":true`) {
		t.Fatalf("a line in an ordinary group chat went into a thread: %s", call)
	}
}

// An ordinary group chat (#24839): every line goes into the chat's main stream as a reply quoting the message that
// opened the table, never into a thread; the chat has one table at a time, and a new /圆桌 ends the one in flight with
// a closing line, then opens the next in the same group; stop, summary and ask act on the current table from anywhere
// in the chat; the owner's other @s go on as before while no round is in flight. The chat's kind is read once.
func TestCollabLarkOrdinaryGroupChat(t *testing.T) {
	lw := newLarkWorld(t, true)
	lw.api.chatMode(larkPlainChat, "group")
	groups := lw.groups(t)

	opened := lw.inPlain(t, "om_p1", "/圆桌 发布节奏")
	notInThread(t, opened)
	if !strings.Contains(opened, "Claude") {
		t.Fatalf("opening note: %s", opened)
	}
	for _, name := range []string{"Claude", "Codex"} {
		notInThread(t, lw.api.find(t, "/open-apis/im/v1/messages/om_p1/reply", "【"+name+"】view of "+name))
	}
	b := lw.bound(t)
	if b.ChatID != larkPlainChat || b.Mode != collabLarkChat || b.RootID != "om_p1" || lw.groups(t) != groups+1 {
		t.Fatalf("binding %+v, groups %d → %d", b, groups, lw.groups(t))
	}

	// The second table while the first is still open (waiting for its chair): the first ends with a closing line under
	// the message that opened it, the second opens in the same group, anchored at its own message.
	release := lw.tr.holdTurns()
	defer release()
	lw.send(t, plainEvent("om_p2", larkPlainChat, "@_user_1 /roundtable second pass", atBot)) // a turn is held: no settle
	notInThread(t, lw.api.find(t, "/open-apis/im/v1/messages/om_p2/reply"))
	closing := lw.api.find(t, "/open-apis/im/v1/messages/om_p1/reply", "发布节奏", "这一桌已结束")
	notInThread(t, closing)
	b2 := lw.bound(t)
	if b2.GroupID != b.GroupID || b2.RootID != "om_p2" || lw.groups(t) != groups+1 {
		t.Fatalf("the second table: %+v (first %+v), groups %d", b2, b, lw.groups(t))
	}
	d := lw.detail(t, b.GroupID)
	runs := d["runs"].([]any)
	if len(runs) != 2 || runs[0].(map[string]any)["status"] != "stopped" || activeRunStatus(d) != "running" {
		t.Fatalf("runs after the second /roundtable: %v, active %q", runs, activeRunStatus(d))
	}

	// 停 from the main stream, replying to nothing: the current table's round stops.
	lw.send(t, plainEvent("om_p3", larkPlainChat, "@_user_1 停", atBot))
	notInThread(t, lw.api.find(t, "/open-apis/im/v1/messages/om_p3/reply"))
	release()
	lw.settle(t)
	if activeRunStatus(lw.detail(t, b.GroupID)) != "" {
		t.Fatal("停 in the chat did not stop the current table")
	}
	if n := lw.api.count("view of"); n != 2 {
		t.Fatalf("%d statements relayed, want the first table's 2 (the second's held turn was stopped)", n)
	}

	// With no round in flight, the owner's other @ of the bot is not a takeover: it goes on as before.
	epoch := groupEpoch(lw.detail(t, b.GroupID))
	lw.send(t, plainEvent("om_p4", larkPlainChat, "@_user_1 你好", atBot))
	lw.send(t, plainEvent("om_p5", larkPlainChat, "@_user_1 /ai marker", atBot))
	eventually(t, 5*time.Second, "the /ai handed to the assistant", func() bool { return slices.Contains(lw.handed(), "om_p5") })
	if groupEpoch(lw.detail(t, b.GroupID)) != epoch || lw.api.count("/open-apis/im/v1/messages/om_p4/reply") != 0 {
		t.Fatal("the owner's @ with no round in flight was taken as a takeover")
	}

	// /ask from the main stream hands the current table's next turn; its answer quotes the table's message.
	lw.inPlain(t, "om_p6", "/ask codex 补充一下回滚方案")
	notInThread(t, lw.api.find(t, "/open-apis/im/v1/messages/om_p2/reply", "【Codex】view of Codex"))

	// 总结: the chair's summary and the link quote the current table's message, in the main stream.
	lw.inPlain(t, "om_p7", "总结")
	notInThread(t, lw.api.find(t, "/open-apis/im/v1/messages/om_p2/reply", "【Host】summary by Host"))
	notInThread(t, lw.api.find(t, "/open-apis/im/v1/messages/om_p2/reply", "/messages/source/collab/"+string(b.GroupID)))

	if n := lw.api.count("GET /open-apis/im/v1/chats/" + larkPlainChat); n != 1 {
		t.Fatalf("the chat's kind was read %d times, want once (cached)", n)
	}
	if lw.api.count("GET /open-apis/im/v1/chats/"+larkRoundChat) != 0 {
		t.Fatal("a chat the owner never opened a table in was looked up")
	}
}

// A chat whose kind cannot be read is an ordinary group chat.
func TestCollabLarkUnknownChatKindIsOrdinary(t *testing.T) {
	lw := newLarkWorld(t, true)
	lw.send(t, plainEvent("om_u1", "oc_unknown", "@_user_1 /圆桌 发布节奏", atBot))
	notInThread(t, lw.api.find(t, "/open-apis/im/v1/messages/om_u1/reply"))
	lw.settle(t)
	if b := lw.bound(t); b.Mode != collabLarkChat {
		t.Fatalf("binding %+v, want an ordinary group chat's", b)
	}
	notInThread(t, lw.api.find(t, "/open-apis/im/v1/messages/om_u1/reply", "【Claude】view of Claude"))
}
