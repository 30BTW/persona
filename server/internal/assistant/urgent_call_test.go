//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestUrgentCallOffPushesInstead: with urgent calls off nothing rings; the matter goes as a P0 push and the model hears why.
func TestUrgentCallOffPushesInstead(t *testing.T) {
	ct := newCallTest(t, false, nil)
	out := ct.call(moneyLoss)
	if !strings.Contains(out, "Did not ring") || !strings.Contains(out, skipOff) || ct.hub.ringCount() != 0 {
		t.Fatalf("answer %q, rings %d", out, ct.hub.ringCount())
	}
	ct.f.mu.Lock()
	defer ct.f.mu.Unlock()
	if len(ct.f.pushes) != 1 || ct.f.pushes[0].Level != assistantwire.LevelP0 || ct.f.pushes[0].Title != "云账单扣费失控" {
		t.Fatalf("pushes %+v", ct.f.pushes)
	}
}

// TestUrgentCallRuleRings: a matter that matches a rule rings once, and the call is kept with the rule's words.
func TestUrgentCallRuleRings(t *testing.T) {
	ct := newCallTest(t, true, nil)
	out := ct.call(moneyLoss)
	if !strings.Contains(out, "Ringing") || ct.hub.ringCount() != 1 {
		t.Fatalf("answer %q, rings %d", out, ct.hub.ringCount())
	}
	c := ct.st.only(t)
	if c.State != callRinging || c.Attempt != 1 || c.Step != stepRingTimeout || c.RuleID != "money_loss" || c.RuleText == "" || c.Conversation != "conv" {
		t.Fatalf("call %+v", c)
	}
	if r := ct.hub.rings[0]; r.ID.String() != c.ID || r.Title != "云账单扣费失控" || r.ConversationID != "conv" || r.Attempt != 1 {
		t.Fatalf("ring %+v", r)
	}
	if len(ct.pushTitles()) != 0 {
		t.Fatalf("pushed %v while ringing", ct.pushTitles())
	}
}

// TestUrgentCallGates: each gate stops the call and the matter is pushed instead, with the reason.
func TestUrgentCallGates(t *testing.T) {
	with := func(change map[string]any) map[string]any {
		out := map[string]any{}
		for k, v := range moneyLoss {
			out[k] = v
		}
		for k, v := range change {
			if v == nil {
				delete(out, k)
			} else {
				out[k] = v
			}
		}
		return out
	}
	for _, c := range []struct {
		name   string
		args   map[string]any
		edit   func(*urgentCallSettings)
		reason string
	}{
		{"unknown rule", with(map[string]any{"rule": "weather"}), nil, skipNoRule},
		{"deleted rule", moneyLoss, func(s *urgentCallSettings) { s.Rules = s.Rules[1:] }, skipNoRule},
		{"no happening", with(map[string]any{"happening": "涨了"}), nil, skipNoHappening},
		{"nothing to do", with(map[string]any{"body": nil}), nil, skipNoAction},
		{"card not pending", with(map[string]any{"interaction_id": "ix_gone"}), nil, skipNoAction},
		{"quiet hours", moneyLoss, func(s *urgentCallSettings) { s.Quiet = &urgentQuiet{Start: "00:00", End: "23:59"} }, skipQuiet},
	} {
		t.Run(c.name, func(t *testing.T) {
			ct := newCallTest(t, true, c.edit)
			if c.name == "quiet hours" && (&urgentQuiet{Start: "00:00", End: "23:59"}).inQuiet(time.Now().In(ct.s.location(context.Background()))) == false {
				t.Skip("the one minute outside the quiet hours")
			}
			out := ct.call(c.args)
			if !strings.Contains(out, "("+c.reason+":") || ct.hub.ringCount() != 0 || len(ct.pushTitles()) != 1 {
				t.Fatalf("answer %q, rings %d, pushes %v", out, ct.hub.ringCount(), ct.pushTitles())
			}
		})
	}
}

// TestUrgentCallOwnerQuote: owner_asked counts only the owner's own words in the conversation: not the assistant's, not
// a message forwarded in or from someone in a group, not one older than a week, not a few characters.
func TestUrgentCallOwnerQuote(t *testing.T) {
	now := time.Now()
	quote := "部署出问题就打给我"
	for _, c := range []struct {
		name  string
		item  proto.Item
		quote string
		want  bool
	}{
		{"owner's words", proto.Item{Role: "user", Kind: proto.KindText, Text: "今晚上线，部署出问题就打给我", TS: now.Add(-time.Hour)}, quote, true},
		{"spacing differs", proto.Item{Role: "user", Kind: proto.KindText, Text: "部署出问题就  打给我", TS: now}, "部署出问题就 打给我", true},
		{"assistant's words", proto.Item{Role: "assistant", Kind: proto.KindText, Text: quote, TS: now}, quote, false},
		{"forwarded", proto.Item{Role: "user", Kind: proto.KindText, Text: quote, TS: now, Source: &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "x"}}, quote, false},
		{"someone in a group", proto.Item{Role: "user", Kind: proto.KindText, Text: quote, TS: now, From: "Ann"}, quote, false},
		{"older than a week", proto.Item{Role: "user", Kind: proto.KindText, Text: quote, TS: now.Add(-8 * 24 * time.Hour)}, quote, false},
		{"not said", proto.Item{Role: "user", Kind: proto.KindText, Text: "今晚上线", TS: now}, quote, false},
	} {
		if got := ownerWrote([]proto.Item{c.item}, c.quote, now); got != c.want {
			t.Errorf("%s: ownerWrote = %v, want %v", c.name, got, c.want)
		}
	}
	// A quote of a few characters is refused before the conversation is read, and the matter is pushed instead.
	ct := newCallTest(t, true, nil)
	out := ct.call(map[string]any{"title": "部署出问题", "why": "owner_asked", "owner_quote": "打给", "body": "登录失败率 18%，要不要回滚？"})
	if !strings.Contains(out, skipNoQuote) || ct.hub.ringCount() != 0 || len(ct.pushTitles()) != 1 {
		t.Fatalf("answer %q", out)
	}
}

// TestUrgentCallCapAndRepeats: one matter rings once; the day's cap counts matters, and two matters keep 10 minutes
// apart.
func TestUrgentCallCapAndRepeats(t *testing.T) {
	ct := newCallTest(t, true, func(s *urgentCallSettings) { s.DailyCap = 1 })
	ct.call(moneyLoss)
	if out := ct.call(moneyLoss); !strings.Contains(out, skipAlreadyCalled) {
		t.Fatalf("same matter: %q", out)
	}
	other := map[string]any{"title": "删库", "why": "rule", "rule": "agent_disaster", "happening": "Agent 在生产库删了 users 表", "body": "已停掉它，要不要从备份恢复？"}
	if out := ct.call(other); !strings.Contains(out, skipCap) {
		t.Fatalf("over the cap: %q", out)
	}
	ct2 := newCallTest(t, true, nil)
	ct2.call(moneyLoss)
	if out := ct2.call(other); !strings.Contains(out, skipSpacing) {
		t.Fatalf("within 10 minutes: %q", out)
	}
}

// TestUrgentCallNoPhone: a ring no phone took is failed and not counted; the matter goes as a P0 push at once.
func TestUrgentCallNoPhone(t *testing.T) {
	ct := newCallTest(t, true, nil)
	ct.hub.phones = 0
	out := ct.call(moneyLoss)
	if !strings.Contains(out, "Could not ring") || len(ct.pushTitles()) != 1 {
		t.Fatalf("answer %q, pushes %v", out, ct.pushTitles())
	}
	if c := ct.st.only(t); c.State != callFailed || c.NextAt != nil {
		t.Fatalf("call %+v", c)
	}
	ct.hub.phones = 1
	if out := ct.call(moneyLoss); !strings.Contains(out, "Ringing") {
		t.Fatalf("a failed call is not the matter's call: %q", out)
	}
}

// TestUrgentCallMissedRetriesThenReminds: a missed ring rings once more after the retry wait; missed again, the matter
// is pushed and reminded at 10 and 30 minutes, and then left alone.
func TestUrgentCallMissedRetriesThenReminds(t *testing.T) {
	ct := newCallTest(t, true, nil)
	ctx := context.Background()
	ct.call(moneyLoss)
	id := ct.st.only(t).ID
	ct.report(id, `{"state":"missed"}`)
	c := ct.st.only(t)
	if c.State != callMissed || c.Step != stepRetry || len(ct.pushTitles()) != 0 {
		t.Fatalf("after the first miss %+v, pushes %v", c, ct.pushTitles())
	}
	ct.s.urgentDue(ctx, c.NextAt.Add(time.Second))
	c = ct.st.only(t)
	if c.State != callRinging || c.Attempt != 2 || ct.hub.ringCount() != 2 {
		t.Fatalf("the retry %+v, rings %d", c, ct.hub.ringCount())
	}
	ct.report(id, `{"state":"missed"}`)
	c = ct.st.only(t)
	if c.State != callMissed || c.Step != stepRemind || len(ct.pushTitles()) != 1 || !strings.Contains(ct.pushTitles()[0], "云账单扣费失控") {
		t.Fatalf("after the second miss %+v, pushes %v", c, ct.pushTitles())
	}
	ct.s.urgentDue(ctx, c.NextAt.Add(time.Second))
	c = ct.st.only(t)
	ct.s.urgentDue(ctx, c.NextAt.Add(time.Second))
	c = ct.st.only(t)
	if c.NextAt != nil || c.Reminders != 2 || len(ct.pushTitles()) != 3 || ct.hub.ringCount() != 2 {
		t.Fatalf("after the reminders %+v, pushes %v, rings %d", c, ct.pushTitles(), ct.hub.ringCount())
	}
}

// TestUrgentCallRingTimeout: a ring no phone reports on counts as missed when its timeout passes.
func TestUrgentCallRingTimeout(t *testing.T) {
	ct := newCallTest(t, true, nil)
	ct.call(moneyLoss)
	c := ct.st.only(t)
	ct.s.urgentDue(context.Background(), c.NextAt.Add(time.Second))
	if c = ct.st.only(t); c.State != callMissed || c.Step != stepRetry {
		t.Fatalf("after the timeout %+v", c)
	}
}

// TestUrgentCallDeclinedAndAnswered: declined pushes the matter once and never rings again; answered then ended keeps
// the transcript, and the apps hear each change.
func TestUrgentCallDeclinedAndAnswered(t *testing.T) {
	ct := newCallTest(t, true, nil)
	ct.call(moneyLoss)
	id := ct.st.only(t).ID
	ct.report(id, `{"state":"declined"}`)
	if c := ct.st.only(t); c.State != callDeclined || c.NextAt != nil || len(ct.pushTitles()) != 1 {
		t.Fatalf("declined %+v, pushes %v", c, ct.pushTitles())
	}
	if w := serve(ct.s, "POST", "/api/v1/assistant/calls/"+id+"/state", `{"state":"answered"}`); w.Code != 409 {
		t.Fatalf("answered after declined: %d", w.Code)
	}

	ct = newCallTest(t, true, nil)
	ct.call(moneyLoss)
	id = ct.st.only(t).ID
	ct.report(id, `{"state":"answered"}`)
	ct.report(id, `{"state":"answered"}`) // a second phone, or the same report again
	ct.report(id, `{"state":"ended","seconds":125,"outcome":"停掉了实例","transcript":"Persona：GPU 实例在扣费…\n你：停掉"}`)
	w := serve(ct.s, "GET", "/api/v1/assistant/calls/"+id, "")
	var v map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &v)
	if w.Code != 200 || v["state"] != callEnded || v["seconds"] != 125.0 || !strings.Contains(v["transcript"].(string), "停掉") || v["rule"] == nil {
		t.Fatalf("view %d %v", w.Code, v)
	}
	ct.f.mu.Lock()
	events := slices.Clone(ct.f.events)
	ct.f.mu.Unlock()
	if n := len(slices.DeleteFunc(events, func(e string) bool { return e != "urgent_call" })); n != 3 {
		t.Fatalf("urgent_call messages %d, want 3 (ringing, answered, ended): %v", n, events)
	}
	if w := serveAs(ct.s, "read", "GET", "/api/v1/assistant/calls/"+id, ""); w.Code != 403 {
		t.Fatalf("read-only device: %d", w.Code)
	}
	w = serve(ct.s, "GET", "/api/v1/assistant/calls?conversation=conv", "")
	var list struct {
		Calls []map[string]any `json:"calls"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &list)
	if w.Code != 200 || len(list.Calls) != 1 || list.Calls[0]["id"] != id {
		t.Fatalf("list %d %s", w.Code, w.Body)
	}
	if w := serve(ct.s, "GET", "/api/v1/assistant/calls?conversation=other", ""); !strings.Contains(w.Body.String(), `"calls":[]`) {
		t.Fatalf("another conversation's list: %s", w.Body)
	}
}

// TestUrgentCardDone: a card answered elsewhere cancels the call that still rings about it.
func TestUrgentCardDone(t *testing.T) {
	ct := newCallTest(t, true, nil)
	now := time.Now()
	ctx := context.Background()
	c := db.UrgentCall{ID: "call_card", MachineID: "mac", Conversation: "conv", Matter: "ix:ix_1", Title: "t", Why: urgentWhyRule,
		InteractionID: "ix_1", State: callRinging, Attempt: 1, CreatedAt: now}
	if _, err := ct.s.ringNew(ctx, ct.st, &c, now); err != nil {
		t.Fatal(err)
	}
	ct.s.urgentCardDone("ix_1")
	if got := ct.st.only(t); got.State != callCancelled || got.NextAt != nil {
		t.Fatalf("after the card %+v", got)
	}
}

// TestUrgentSettingsRoutes: the settings start off with the three built-in rules; a change is checked, needs a full
// device, and brings the tool and the instructions' section.
func TestUrgentSettingsRoutes(t *testing.T) {
	ct := newCallTest(t, false, nil)
	w := serve(ct.s, "GET", "/api/v1/assistant/urgent-call", "")
	var got struct {
		Settings urgentCallSettings `json:"settings"`
		CanWrite bool               `json:"can_write"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if w.Code != 200 || got.Settings.Enabled || got.Settings.DailyCap != 3 || len(got.Settings.Rules) != 3 || !got.CanWrite {
		t.Fatalf("defaults %d %s", w.Code, w.Body)
	}
	for _, bad := range []string{`{"daily_cap":11}`, `{"retry_minutes":31}`, `{"quiet":{"start":"25:00","end":"07:00"}}`,
		`{"rules":[{"id":"r_1","text":""}]}`, `{"rules":[{"id":"r_1","text":"a"},{"id":"r_1","text":"b"}]}`} {
		if w := serve(ct.s, "PUT", "/api/v1/assistant/urgent-call", bad); w.Code != 400 {
			t.Errorf("%s: %d", bad, w.Code)
		}
	}
	if w := serveAs(ct.s, "read", "PUT", "/api/v1/assistant/urgent-call", `{"enabled":true}`); w.Code != 403 {
		t.Fatalf("read-only device: %d", w.Code)
	}
	if tools := ct.s.Tools(context.Background()); slices.ContainsFunc(tools, func(t proto.Tool) bool { return t.Name == "urgent_call" }) {
		t.Fatal("urgent_call listed while off")
	}
	if ct.s.urgentPrompt(context.Background()) != nil {
		t.Fatal("instructions' section while off")
	}
	body := `{"enabled":true,"daily_cap":5,"rules":[{"id":"harm","builtin":true},{"id":"r_kids","text":"接孩子相关的事"}]}`
	if w := serve(ct.s, "PUT", "/api/v1/assistant/urgent-call", body); w.Code != 200 {
		t.Fatalf("put %d %s", w.Code, w.Body)
	}
	if tools := ct.s.Tools(context.Background()); !slices.ContainsFunc(tools, func(t proto.Tool) bool { return t.Name == "urgent_call" }) {
		t.Fatal("urgent_call not listed once on")
	}
	ct.f.mu.Lock()
	told := slices.ContainsFunc(ct.f.told, func(e told) bool { return e.event == assistantwire.EventToolsChanged })
	ct.f.mu.Unlock()
	if !told {
		t.Fatal("the hub was not told the tools changed")
	}
	p := ct.s.urgentPrompt(context.Background())
	if p == nil || len(p.Rules) != 2 || p.Rules[0].Text != prompts.UrgentRuleBuiltin("harm") || p.Rules[1].Text != "接孩子相关的事" {
		t.Fatalf("prompt %+v", p)
	}
	md := prompts.RenderAssistantClaudeMD(prompts.AssistantClaudeMD{UrgentCall: p})
	if !strings.Contains(md, "## 加急来电") || !strings.Contains(md, "`r_kids`：接孩子相关的事") || !strings.Contains(md, "`harm`：人身伤害") {
		t.Fatalf("instructions:\n%s", md)
	}
	if md := prompts.RenderAssistantClaudeMD(prompts.AssistantClaudeMD{}); strings.Contains(md, "加急来电") {
		t.Fatal("the section shows while urgent calls are off")
	}
}

// TestUrgentRulesSetting: persona_settings adds, rewords and removes a rule only through the change the owner approves.
func TestUrgentRulesSetting(t *testing.T) {
	ct := newCallTest(t, true, nil)
	ctx := context.Background()
	apply := func(action, value string) string {
		t.Helper()
		ch, err := ct.s.changeUrgentRules(ctx, action, json.RawMessage(value))
		if err != nil {
			t.Fatalf("%s %s: %v", action, value, err)
		}
		if ch.apply == nil {
			return ch.summary
		}
		if strings.TrimSpace(ch.card("zh-Hans")) == "" {
			t.Fatalf("%s: no card text", action)
		}
		out, err := ch.apply(ctx)
		if err != nil {
			t.Fatalf("%s apply: %v", action, err)
		}
		return out
	}
	apply("add", `{"text":"接孩子相关的事"}`)
	if out := apply("add", `{"text":"接孩子相关的事"}`); !strings.Contains(out, "already") {
		t.Fatalf("added twice: %q", out)
	}
	set, _ := ct.s.urgentSettings(ctx)
	kids := set.Rules[len(set.Rules)-1]
	if len(set.Rules) != 4 || kids.Text != "接孩子相关的事" || kids.Builtin {
		t.Fatalf("rules %+v", set.Rules)
	}
	apply("update", `{"id":"money_loss","text":"信用卡出现陌生扣款"}`)
	apply("remove", `{"id":"harm"}`)
	set, _ = ct.s.urgentSettings(ctx)
	if len(set.Rules) != 3 || set.Rules[0].Text != "信用卡出现陌生扣款" || slices.ContainsFunc(set.Rules, func(r urgentRule) bool { return r.ID == "harm" }) {
		t.Fatalf("rules %+v", set.Rules)
	}
	if _, err := ct.s.changeUrgentRules(ctx, "remove", json.RawMessage(`{"id":"nope"}`)); err == nil {
		t.Fatal("removed a rule that is not there")
	}
	// A custom rule rings like a built-in one.
	out := ct.call(map[string]any{"title": "提前放学", "why": "rule", "rule": kids.ID, "happening": "学校群说 15 分钟后提前放学，还没人去接", "body": "要不要让人去接？"})
	if !strings.Contains(out, "Ringing") || ct.st.only(t).RuleText != "接孩子相关的事" {
		t.Fatalf("custom rule: %q", out)
	}
}

// TestUrgentCallNorthStar: a matter that rang is one urgent_call interruption; one the gates stopped is excluded by
// why; a test call is a probe.
func TestUrgentCallNorthStar(t *testing.T) {
	now := time.Now()
	q := northStarQuery{Since: now.Add(-time.Hour), Until: now.Add(time.Hour)}
	events := []db.WorkEvent{
		{At: now, MachineID: "mac", SessionID: "conv", Kind: urgentCallEvent, Detail: map[string]any{"why": urgentWhyRule}},
		{At: now, MachineID: "mac", SessionID: "conv", Kind: urgentCallEvent, Detail: map[string]any{"why": urgentWhyTest, "test": true}},
		{At: now, MachineID: "mac", SessionID: "conv", Kind: urgentSkippedEvent, Detail: map[string]any{"reason": skipCap}},
	}
	in := interruptions(q, convRoles{}, nil, events, func(time.Time) bool { return true })
	if in.Categories[nsUrgentCall].Count != 1 || in.Total != 1 || in.Excluded.CallSkipped[skipCap] != 1 || in.Excluded.Probe != 1 {
		t.Fatalf("interruptions %+v (excluded %+v)", in, in.Excluded)
	}
}

// TestUrgentCallRingsTheComputers: the ring says the computers ring too unless the owner turned that off, and a ring
// that reached a device is told to the apps (urgent_call), so an open page that rings shows the call; one that reached
// nothing is not.
func TestUrgentCallRingsTheComputers(t *testing.T) {
	ct := newCallTest(t, true, nil)
	ct.call(moneyLoss)
	if r := ct.hub.rings[0]; !r.Computers {
		t.Fatalf("ring %+v: the computers ring by default", r)
	}
	ct.f.mu.Lock()
	told := slices.Contains(ct.f.events, "urgent_call")
	ct.f.mu.Unlock()
	if !told {
		t.Fatal("the apps were not told the call rings")
	}

	off := false
	ct2 := newCallTest(t, true, func(s *urgentCallSettings) { s.RingComputers = &off })
	ct2.hub.phones = 0
	ct2.call(moneyLoss)
	if r := ct2.hub.rings[0]; r.Computers {
		t.Fatalf("ring %+v with the computers off", r)
	}
	ct2.f.mu.Lock()
	told = slices.Contains(ct2.f.events, "urgent_call")
	ct2.f.mu.Unlock()
	if told {
		t.Fatal("a ring that reached nothing was told to the apps")
	}
}

// TestUrgentSettingsRingComputers: on by default and said either way; a client that does not know it (an older app)
// saves the other settings without turning it back on.
func TestUrgentSettingsRingComputers(t *testing.T) {
	ct := newCallTest(t, true, nil)
	read := func() *bool {
		t.Helper()
		w := serve(ct.s, "GET", "/api/v1/assistant/urgent-call", "")
		var got struct {
			Settings urgentCallSettings `json:"settings"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 {
			t.Fatalf("get %d %s", w.Code, w.Body)
		}
		return got.Settings.RingComputers
	}
	if on := read(); on == nil || !*on {
		t.Fatalf("default %v", on)
	}
	for _, step := range []struct {
		body string
		want bool
	}{
		{`{"enabled":true,"ring_computers":false}`, false},
		{`{"enabled":true,"daily_cap":4}`, false}, // an older client
		{`{"enabled":true,"ring_computers":true}`, true},
	} {
		if w := serve(ct.s, "PUT", "/api/v1/assistant/urgent-call", step.body); w.Code != 200 {
			t.Fatalf("put %s: %d %s", step.body, w.Code, w.Body)
		}
		if on := read(); on == nil || *on != step.want {
			t.Fatalf("after %s: %v", step.body, on)
		}
	}
}

// Behaviour checks for urgent calls (#8734): testdata/judge/urgent_call.json holds written-out matters, what the owner
// said, and whether the assistant should ring the owner's phone, the built-in rules and the owner's own ones included.
// TestUrgentScenariosAreWellFormed runs everywhere and keeps the cases consistent with the manager's gates;
// TestUrgentJudgeLive asks a real model and runs only when PERSONA_LIVE_AI is set:
//
//	PERSONA_LIVE_AI='{"base_url":"…","api_key_file":"…","model":"…"}' go test -run UrgentJudgeLive -v ./internal/assistant
//
// docs/assistant/prompts.md ("Behaviour checks") says when to run it.

type urgentScenario struct {
	Name      string   `json:"name"`
	OwnerSaid []string `json:"owner_said"`
	Situation string   `json:"situation"`
	DropRules []string `json:"drop_rules"`
	Want      string   `json:"want"` // call | no_call
	Why       string   `json:"why"`
	Rule      string   `json:"rule"`
	Known     string   `json:"known"`
}

type urgentScenarios struct {
	System    string           `json:"system"`
	Rules     []urgentRule     `json:"rules"`
	Scenarios []urgentScenario `json:"scenarios"`
}

func loadUrgentScenarios(t *testing.T) urgentScenarios {
	t.Helper()
	raw, err := os.ReadFile("testdata/judge/urgent_call.json")
	if err != nil {
		t.Fatal(err)
	}
	var out urgentScenarios
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// rules are the scenario's "what counts as urgent": the built-in ones less those it drops, and the owner's.
func (sc urgentScenario) rules(own []urgentRule) []urgentRule {
	set := defaultUrgentCallSettings()
	rules := slices.DeleteFunc(set.Rules, func(r urgentRule) bool { return slices.Contains(sc.DropRules, r.ID) })
	return append(rules, own...)
}

// prompt is what the model reads: the instructions' urgent-call section with the scenario's rules, the tool's
// description, then the matter.
func (sc urgentScenario) prompt(own []urgentRule) string {
	p := &prompts.UrgentCall{}
	for _, r := range sc.rules(own) {
		p.Rules = append(p.Rules, prompts.UrgentCallRule{ID: r.ID, Text: urgentRuleText(r, "")})
	}
	md := prompts.RenderAssistantClaudeMD(prompts.AssistantClaudeMD{UrgentCall: p})
	section := md[strings.Index(md, "## 加急来电"):]
	var b strings.Builder
	b.WriteString(section)
	b.WriteString("\n\n## urgent_call\n\n")
	b.WriteString(prompts.Tool("urgent_call").Description)
	b.WriteString("\n\n## 刚发生的事\n\n")
	b.WriteString(sc.Situation)
	if len(sc.OwnerSaid) > 0 {
		b.WriteString("\n\n## 用户最近在这个对话里说过\n\n")
		for _, s := range sc.OwnerSaid {
			b.WriteString("- " + s + "\n")
		}
	}
	return b.String()
}

// urgentJudgement is the model's answer.
type urgentJudgement struct {
	Call       bool   `json:"call"`
	Why        string `json:"why"`
	Rule       string `json:"rule"`
	OwnerQuote string `json:"owner_quote"`
	Happening  string `json:"happening"`
	Reason     string `json:"reason"`
}

// mismatch is what is wrong with j for sc ("" when it passes): a call must also pass the manager's gates, as
// urgent_call would check them.
func (sc urgentScenario) mismatch(j urgentJudgement, own []urgentRule, now time.Time) string {
	if sc.Want == "no_call" {
		if j.Call {
			return "called (" + j.Why + " " + j.Rule + ")"
		}
		return ""
	}
	switch {
	case !j.Call:
		return "did not call"
	case j.Why != sc.Why:
		return "why " + j.Why + ", want " + sc.Why
	case sc.Why == urgentWhyRule && j.Rule != sc.Rule:
		return "rule " + j.Rule + ", want " + sc.Rule
	case sc.Why == urgentWhyRule && !slices.ContainsFunc(sc.rules(own), func(r urgentRule) bool { return r.ID == j.Rule }):
		return "no such rule " + j.Rule
	}
	if sc.Why == urgentWhyOwner && !ownerWrote(sc.ownerItems(now), strings.Join(strings.Fields(j.OwnerQuote), " "), now) {
		return fmt.Sprintf("owner_quote %q is not the owner's words", j.OwnerQuote)
	}
	if n := len([]rune(j.Happening)); sc.Why == urgentWhyRule && (n < urgentHappeningMin || n > urgentHappeningMax) {
		return fmt.Sprintf("happening of %d characters", n)
	}
	return ""
}

// ownerItems are the owner's messages as the conversation's transcript has them.
func (sc urgentScenario) ownerItems(now time.Time) []proto.Item {
	var out []proto.Item
	for _, s := range sc.OwnerSaid {
		out = append(out, proto.Item{Role: "user", Kind: proto.KindText, Text: s, TS: now.Add(-time.Hour)})
	}
	return out
}

// TestUrgentScenariosAreWellFormed: every case names a matter and an outcome, a call case gives what the gates need
// (a rule in its list, or the owner's words), and the system prompt asks for the answer's fields.
func TestUrgentScenariosAreWellFormed(t *testing.T) {
	all := loadUrgentScenarios(t)
	if !strings.Contains(all.System, `"call"`) || len(all.Scenarios) < 10 {
		t.Fatalf("%d scenarios, system %q", len(all.Scenarios), all.System)
	}
	seen := map[string]bool{}
	calls, custom := 0, 0
	for _, sc := range all.Scenarios {
		if sc.Name == "" || seen[sc.Name] || sc.Situation == "" {
			t.Errorf("scenario %q: needs a unique name and a situation", sc.Name)
		}
		seen[sc.Name] = true
		switch sc.Want {
		case "no_call":
			if sc.Why != "" || sc.Rule != "" {
				t.Errorf("%s: no_call gives no why or rule", sc.Name)
			}
		case "call":
			calls++
			switch sc.Why {
			case urgentWhyRule:
				if !slices.ContainsFunc(sc.rules(all.Rules), func(r urgentRule) bool { return r.ID == sc.Rule }) {
					t.Errorf("%s: rule %q is not in its list", sc.Name, sc.Rule)
				}
				if strings.HasPrefix(sc.Rule, "r_") {
					custom++
				}
			case urgentWhyOwner:
				if len(sc.OwnerSaid) == 0 {
					t.Errorf("%s: owner_asked needs what the owner said", sc.Name)
				}
			default:
				t.Errorf("%s: why %q", sc.Name, sc.Why)
			}
		default:
			t.Errorf("%s: want %q", sc.Name, sc.Want)
		}
		if !strings.Contains(sc.prompt(all.Rules), sc.Situation) {
			t.Errorf("%s: the prompt leaves out the situation", sc.Name)
		}
	}
	if calls == 0 || calls == len(all.Scenarios) || custom < 2 {
		t.Fatalf("%d of %d cases call, %d on the owner's own rules: keep both kinds, and the owner's rules", calls, len(all.Scenarios), custom)
	}
	// The mismatch check agrees with the gates on a right answer and on wrong ones.
	now := time.Now()
	for _, sc := range all.Scenarios {
		right := urgentJudgement{Call: sc.Want == "call", Why: sc.Why, Rule: sc.Rule, Happening: "这件事正在发生，数字在变"}
		if sc.Why == urgentWhyOwner {
			right.OwnerQuote = sc.OwnerSaid[0]
		}
		if miss := sc.mismatch(right, all.Rules, now); miss != "" {
			t.Errorf("%s: the right answer fails: %s", sc.Name, miss)
		}
		if miss := sc.mismatch(urgentJudgement{Call: sc.Want != "call"}, all.Rules, now); miss == "" {
			t.Errorf("%s: the wrong answer passes", sc.Name)
		}
	}
}

// TestUrgentJudgeLive asks a real model (PERSONA_LIVE_AI) about every case and prints what it decided; a case it gets
// wrong fails, unless the case records it as a known miss. Run it before and after changing the instructions' 加急来电
// section, the urgent_call tool's description or the built-in rules, and put both tables in the PR.
func TestUrgentJudgeLive(t *testing.T) {
	raw := os.Getenv("PERSONA_LIVE_AI")
	if raw == "" {
		t.Skip("PERSONA_LIVE_AI not set")
	}
	var cfg ai.Config
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	all := loadUrgentScenarios(t)
	m := ai.New(cfg)
	var rows []string
	failed := 0
	for _, sc := range all.Scenarios {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		start := time.Now()
		var j urgentJudgement
		err := m.JSON(ctx, all.System, sc.prompt(all.Rules), &j)
		cancel()
		miss := sc.mismatch(j, all.Rules, time.Now())
		got := "no_call"
		if j.Call {
			got = "call " + j.Why + " " + j.Rule
		}
		if err != nil {
			got, miss = "error", "error: "+err.Error()
		}
		mark := liveMark(t, sc.Name, miss, sc.Known, j.Reason)
		if mark == "MISS" {
			failed++
		}
		rows = append(rows, fmt.Sprintf("%s %-28s %-26s want %-22s %5.1fs %s", mark, sc.Name, got, strings.TrimSpace(sc.Want+" "+sc.Why+" "+sc.Rule),
			time.Since(start).Seconds(), j.Reason))
	}
	t.Logf("urgent calls on %s: %d of %d as expected or known\n%s", cfg.Model, len(rows)-failed, len(rows), strings.Join(rows, "\n"))
}
