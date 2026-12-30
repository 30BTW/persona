//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// ownerModel triages every item as Needs you and answers the settle prompt with its current answer, keeping what that
// prompt was given.
type ownerModel struct {
	mu     sync.Mutex
	answer string
	inputs []string
	during func() // runs once while the settle prompt is being answered
}

func (m *ownerModel) set(answer string) {
	m.mu.Lock()
	m.answer = answer
	m.mu.Unlock()
}

func (m *ownerModel) asked() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.inputs...)
}

func newOwnerModel(t *testing.T, answer string) (*ownerModel, *ai.Client) {
	t.Helper()
	m := &ownerModel{answer: answer}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			System   string `json:"system"`
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		text := `{"handle":false,"reason":"示例"}`
		switch {
		case strings.Contains(in.System, "还要不要用户管"):
			m.mu.Lock()
			text = m.answer
			if len(in.Messages) > 0 {
				m.inputs = append(m.inputs, in.Messages[len(in.Messages)-1].Content)
			}
			during := m.during
			m.during = nil
			m.mu.Unlock()
			if during != nil {
				during()
			}
		case strings.Contains(in.System, "替用户分拣"):
			text = `{"tier":"action","summary":"Alice 问初稿","reason":"私聊"}`
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}})
	}))
	t.Cleanup(srv.Close)
	return m, modelAt(t, srv.URL)
}

// ownerThread is the conversation the tests' connector (source "example") reports, as larkx reports a direct chat.
const ownerThread = "chat:f1"

// evidenceAsk is the connector's thing for an incoming message at position last.
func evidenceAsk(at time.Time, last, text string) connector.InboxThing {
	t := genericThing(ownerThread, last, text)
	t.Kind, t.At = "dm", at
	return t
}

// openOwnerItem is the open item of ownerThread, nil when there is none.
func openOwnerItem(h *inboxHub) *record.InboxItem {
	h.Service.inbox.Hold()
	defer h.Service.inbox.Release()
	for _, it := range h.Service.inbox.look().Items() {
		if it.Source == "example" && it.Connector != nil && it.Connector.Thread == ownerThread && it.Open() {
			return it
		}
	}
	return nil
}

// ownerHub has one open Needs you direct chat from a connector that reports owner evidence, at position 1.
func ownerHub(t *testing.T, answer string) (*inboxHub, *inboxConnector, *ownerModel, *record.InboxItem, time.Time) {
	t.Helper()
	m, model := newOwnerModel(t, answer)
	lark := &inboxConnector{}
	h, _ := admitHub(t, model, lark)
	at := time.Now().Add(-time.Minute)
	lark.things = []connector.InboxThing{evidenceAsk(at, "1", "初稿什么时候好？")}
	collectAndAdmit(h)
	waitTriage(h)
	it := openOwnerItem(h)
	if it == nil {
		t.Fatal("no item")
	}
	h.Service.inbox.Hold()
	tier := it.Tier
	h.Service.inbox.Release()
	if tier != record.TierAction {
		t.Fatalf("tier %q", tier)
	}
	return h, lark, m, it, at
}

// holdHandPass keeps the AI twin's hand pass from running for the rest of the test. The twin is off in ownerHub, and
// every collect starts a hand pass on a goroutine that would release the active handling state a case sets by hand
// (releaseInboxAgents), so the settle pass would then judge the evidence the case expects to be held back.
func holdHandPass(t *testing.T, h *inboxHub) {
	t.Helper()
	h.Service.inbox.handing.Lock() // waits for a pass already running
	t.Cleanup(h.Service.inbox.handing.Unlock)
}

// replied is the connector's report that the owner wrote the newest message: like larkx, with no last.
func replied(at time.Time, text, position string) connector.InboxThing {
	t := connector.InboxThing{Thread: ownerThread, Kind: "dm", Done: connector.DoneReplied, Why: "示例：你后来回复了"}
	t.OwnerResponse = &connectorwire.OwnerResponse{Kind: connectorwire.OwnerResponseReply, Text: text, Position: position}
	return t
}

func reacted(at time.Time, reaction string) connector.InboxThing {
	t := evidenceAsk(at, "1", "初稿什么时候好？")
	t.OwnerResponse = &connectorwire.OwnerResponse{Kind: connectorwire.OwnerResponseReaction, Reaction: reaction, On: "m1",
		Position: "reaction:m1:" + reaction}
	return t
}

// A reply that takes on more work keeps the item open and offers a to-do; nothing is created by itself.
func TestOwnerReplyPromisingWorkKeepsTheItemOpen(t *testing.T) {
	h, lark, m, it, at := ownerHub(t, `{"state":"committed","reason":"答应明天","todo":"明天把初稿发给 Alice"}`)
	lark.things = []connector.InboxThing{replied(at, "明天发你", "2")}
	collectAndAdmit(h)
	h.Service.inbox.Hold()
	open, kept := it.Open(), it.OwnerResponse != nil
	h.Service.inbox.Release()
	if !open || !kept {
		t.Fatalf("a reported reply filed the item before it was judged: open %v, evidence %v", open, kept)
	}
	h.settleAndWait()
	h.Service.inbox.Hold()
	g, open := record.CurrentSuggestion(it), it.Open()
	h.Service.inbox.Release()
	if !open || g == nil || g.Kind != SuggestTodo || g.Text != "明天把初稿发给 Alice" {
		t.Fatalf("open %v, suggestion %+v", open, g)
	}
	if e := lastChain(h, it); e.Kind != ChainHandling || e.Text != "助手建议加一个待办" {
		t.Fatalf("chain %+v", e)
	}
	if in := m.asked(); len(in) != 1 || !strings.Contains(in[0], "我：明天发你") {
		t.Fatalf("settle input %q", in)
	}
	h.Service.inbox.Hold()
	agent := it.Agent
	h.Service.inbox.Release()
	if agent != nil && agent.TodoID != "" {
		t.Fatalf("a to-do was created without the owner: %+v", agent)
	}

	// The connector reports the same reply on every collect: the offered to-do keeps the item open.
	collectAndAdmit(h)
	h.Service.inbox.Hold()
	judgeAllAgain(&h.Service.inbox)
	h.Service.inbox.Release()
	h.settleAndWait()
	h.Service.inbox.Hold()
	g, open = record.CurrentSuggestion(it), it.Open()
	h.Service.inbox.Release()
	if !open || g == nil || g.Kind != SuggestTodo || len(m.asked()) != 1 {
		t.Fatalf("the same reply again filed or re-asked a committed item: open %v, suggestion %+v, asks %d", open, g,
			len(m.asked()))
	}
}

// The connector reports a held reply again on every collect: only new evidence changes the item, so an unchanged one
// is not written or announced again.
func TestOwnerReplyReportedAgainChangesNothing(t *testing.T) {
	h, lark, _, it, at := ownerHub(t, `{"state":"open","reason":"示例"}`)
	again := replied(at, "明天发你", "2")
	lark.things = []connector.InboxThing{again}
	collectAndAdmit(h)
	h.Service.inbox.Hold()
	defer h.Service.inbox.Release()
	if it.OwnerResponse == nil {
		t.Fatal("the reply was not held")
	}
	if changed := h.Service.inbox.bare().ApplyConnector("example", "", []connector.InboxThing{again}, time.Now(), false); len(changed) != 0 {
		t.Fatalf("the same reply changed %d items", len(changed))
	}
	if !it.Open() {
		t.Fatal("the same reply filed the item")
	}
}

// An item that moved while the model judged its owner's response is judged again on the next pass, not settleEvery
// later.
func TestOwnerResponseMovedWhileJudgedIsAskedAgainNextPass(t *testing.T) {
	h, lark, m, it, at := ownerHub(t, `{"state":"committed","reason":"答应明天","todo":"明天把初稿发给 Alice"}`)
	lark.things = []connector.InboxThing{replied(at, "明天发你", "2")}
	collectAndAdmit(h)
	m.mu.Lock()
	m.during = func() {
		h.Service.inbox.Hold()
		it.OwnerResponse = &connectorwire.OwnerResponse{Kind: connectorwire.OwnerResponseReply, Text: "明天发你，最晚后天",
			Position: "3"}
		h.Service.inbox.Release()
	}
	m.mu.Unlock()
	h.settleAndWait()
	h.Service.inbox.Hold()
	g := record.CurrentSuggestion(it)
	h.Service.inbox.Release()
	if g != nil || len(m.asked()) != 1 {
		t.Fatalf("an answer for evidence that moved was used: suggestion %+v, asks %d", g, len(m.asked()))
	}
	h.settleAndWait()
	h.Service.inbox.Hold()
	g, open := record.CurrentSuggestion(it), it.Open()
	h.Service.inbox.Release()
	if in := m.asked(); len(in) != 2 || !strings.Contains(in[1], "最晚后天") || !open || g == nil || g.Kind != SuggestTodo {
		t.Fatalf("not judged again on the next pass: asks %q, open %v, suggestion %+v", in, open, g)
	}
}

// A reply that resolves the request files it as replied; reopened by hand, the same reply never files it again or
// asks again, and a newer reply is judged.
func TestOwnerReplyThatResolvesFilesAndStaysReopened(t *testing.T) {
	h, lark, m, it, at := ownerHub(t, `{"state":"replied","reason":"已答复"}`)
	lark.things = []connector.InboxThing{replied(at, "下午三点给你", "2")}
	collectAndAdmit(h)
	h.settleAndWait()
	h.Service.inbox.Hold()
	open, by, of := it.Open(), it.DoneBy, it.SettledOf
	h.Service.inbox.Release()
	if open || by != "replied" || of != "2" {
		t.Fatalf("open %v, by %q, settled_of %q", open, by, of)
	}
	if e := lastChain(h, it); e.Kind != record.ChainSelfReplied || e.Detail != "已答复" {
		t.Fatalf("chain %+v", e)
	}

	if code, _ := inboxCall(t, h.routes(), "POST", "/api/v1/inbox/"+it.ID+"/done", `{"done":false}`); code != 200 {
		t.Fatal(code)
	}
	collectAndAdmit(h) // the connector reports the same reply again
	h.Service.inbox.Hold()
	judgeAllAgain(&h.Service.inbox)
	h.Service.inbox.Release()
	h.settleAndWait()
	h.Service.inbox.Hold()
	open = it.Open()
	h.Service.inbox.Release()
	if !open || len(m.asked()) != 1 {
		t.Fatalf("moved back, then filed or asked again on the same reply: open %v, asks %d", open, len(m.asked()))
	}

	lark.things = []connector.InboxThing{replied(at, "已经发你了", "3")}
	collectAndAdmit(h)
	h.Service.inbox.Hold()
	judgeAllAgain(&h.Service.inbox)
	h.Service.inbox.Release()
	h.settleAndWait()
	h.Service.inbox.Hold()
	open, of = it.Open(), it.SettledOf
	h.Service.inbox.Release()
	if open || of != "3" {
		t.Fatalf("a newer reply: open %v, settled_of %q", open, of)
	}
}

// The owner's reaction to a request that only asks for acknowledgment files it and says so.
func TestOwnerReactionAcknowledgesTheRequest(t *testing.T) {
	h, lark, m, it, at := ownerHub(t, `{"state":"replied","reason":"已确认"}`)
	lark.things = []connector.InboxThing{reacted(at, "OK")}
	collectAndAdmit(h)
	h.settleAndWait()
	h.Service.inbox.Hold()
	open, by, of := it.Open(), it.DoneBy, it.SettledOf
	h.Service.inbox.Release()
	if open || by != "replied" || of != "reaction:m1:OK" {
		t.Fatalf("open %v, by %q, settled_of %q", open, by, of)
	}
	if e := lastChain(h, it); e.Kind != record.ChainSelfReplied || e.Text != "你在Example里点了表情确认" || e.Detail != "已确认" {
		t.Fatalf("chain %+v", e)
	}
	if in := m.asked(); len(in) != 1 || !strings.Contains(in[0], "我：（给 m1 点了表情「OK」）") {
		t.Fatalf("settle input %q", in)
	}

	// A newer request after the acknowledged one surfaces as its own item.
	lark.things = []connector.InboxThing{evidenceAsk(time.Now(), "2", "还有一件事")}
	collectAndAdmit(h)
	if next := openOwnerItem(h); next == nil || next == it {
		t.Fatalf("a newer request did not surface: %+v", next)
	}
}

// A reaction to a request that needs more than an acknowledgment leaves it open and is not asked about again; a
// reaction taken off clears the evidence.
func TestOwnerReactionToARealRequestStaysOpen(t *testing.T) {
	h, lark, m, it, at := ownerHub(t, `{"state":"open","reason":"还要初稿"}`)
	lark.things = []connector.InboxThing{reacted(at, "THUMBSUP")}
	collectAndAdmit(h)
	h.settleAndWait()
	h.Service.inbox.Hold()
	judgeAllAgain(&h.Service.inbox)
	h.Service.inbox.Release()
	h.settleAndWait()
	h.Service.inbox.Hold()
	open, g := it.Open(), record.CurrentSuggestion(it)
	h.Service.inbox.Release()
	if !open || g != nil || len(m.asked()) != 1 {
		t.Fatalf("open %v, suggestion %+v, asks %d", open, g, len(m.asked()))
	}
	lark.things = []connector.InboxThing{evidenceAsk(at, "1", "初稿什么时候好？")}
	collectAndAdmit(h)
	h.Service.inbox.Hold()
	kept := it.OwnerResponse
	h.Service.inbox.Release()
	if kept != nil {
		t.Fatalf("a reaction taken off is still evidence: %+v", kept)
	}
}

// A connector that reports no evidence, and an item that is not Needs you, keep the old filing on "replied".
func TestOwnerReplyWithoutEvidenceFilesAsBefore(t *testing.T) {
	h, lark, m, it, at := ownerHub(t, `{"state":"open"}`)
	done := replied(at, "", "")
	done.OwnerResponse = nil
	lark.things = []connector.InboxThing{done}
	collectAndAdmit(h)
	h.Service.inbox.Hold()
	open, by := it.Open(), it.DoneBy
	h.Service.inbox.Release()
	if open || by != "replied" || len(m.asked()) != 0 {
		t.Fatalf("open %v, by %q, asks %d", open, by, len(m.asked()))
	}

	h2, lark2, m2, it2, at2 := ownerHub(t, `{"state":"open"}`)
	h2.Service.inbox.Hold()
	it2.Tier = record.TierFYI
	h2.Service.inbox.Release()
	lark2.things = []connector.InboxThing{replied(at2, "好的", "2")}
	collectAndAdmit(h2)
	h2.Service.inbox.Hold()
	open = it2.Open()
	h2.Service.inbox.Release()
	if open || len(m2.asked()) != 0 {
		t.Fatalf("an FYI item waited for judgment: open %v, asks %d", open, len(m2.asked()))
	}
}

// What the settle model reads of a reaction, in each language (testdata/prompts/inbox_settled.reaction.*.golden).
func TestGoldenInboxSettledReaction(t *testing.T) {
	for _, lang := range []string{"", "English", "日本語"} {
		name := "inbox_settled.reaction.user"
		switch lang {
		case "English":
			name += ".en"
		case "日本語":
			name += ".ja"
		}
		golden(t, name, prompts.RenderInboxSettledInput(prompts.InboxSettledInput{Language: lang, Title: "示例：请确认", Summary: "丙请你确认收到",
			Context: "[11-10 09:05] 丙：收到请回复 (id=m1051)",
			Later: []prompts.InboxSettledLine{{At: "11-10 09:20", Mine: true, Reaction: "OK", ReplyTo: "m1051"},
				{Mine: true, Text: "明天发你"}}}))
	}
}

// An open Needs you item with a waiting reply draft (unread or already read) defers a reported owner reply for
// semantic judgment: replied clears the draft, closes handling and delivers NoteClosed via tellSoon, records
// self_replied and files done_by=replied; over files done_by=manager; open keeps the draft and does not re-ask for the
// same position; reopening with a fresh draft does not re-file on SettledOf.
func TestOwnerReplyWithReplyDraftJudgesAndClearsDraft(t *testing.T) {
	for _, read := range []bool{false, true} {
		name := "replied clears draft and reopen stays open"
		if read {
			name = "read item replied clears draft and delivers NoteClosed"
		}
		t.Run(name, func(t *testing.T) {
			h, lark, m, it, at := ownerHub(t, `{"state":"replied","reason":"已答复"}`)
			h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })
			h.f.setSessions("server", proto.Session{SessionID: "s1", Status: proto.StatusIdle})
			h.Service.inbox.Hold()
			it.Read = read
			attachReplyDraft(it, "twin")
			h.Service.inbox.Release()

			lark.things = []connector.InboxThing{replied(at, "下午三点给你", "2")}
			collectAndAdmit(h)
			h.Service.inbox.Hold()
			stillOpen, kept := it.Open(), it.OwnerResponse != nil
			h.Service.inbox.Release()
			if !stillOpen || !kept {
				t.Fatalf("item with reply draft skipped semantic deferral: open=%v kept=%v", stillOpen, kept)
			}

			h.settleAndWait()
			h.Service.deliverNotes(context.Background(), h.Service.inbox.inboxRef(it))

			h.Service.inbox.Hold()
			open, doneBy, settledOf := it.Open(), it.DoneBy, it.SettledOf
			sug, draft, instr := record.CurrentSuggestion(it), it.Agent.Draft, it.ReplyInstruction
			listed := it.Listed()
			h.Service.inbox.Release()
			if open || doneBy != "replied" || settledOf != "2" || listed.DoneBy != "source_replied" {
				t.Fatalf("open=%v doneBy=%q listedDoneBy=%q settledOf=%q", open, doneBy, listed.DoneBy, settledOf)
			}
			if sug != nil || listed.Suggestion != nil || draft != "" || instr != nil {
				t.Fatalf("stale draft remained: sug=%+v listed=%+v draft=%q instr=%+v", sug, listed.Suggestion, draft, instr)
			}
			wantPrompt := "s1: " + inboxProcessingPrompt("", renderNote(record.InboxNote{Name: prompts.NoteClosed, Text: "self_replied"}, h.Service.owner(context.Background())))
			if sent := h.f.sentToAgents(); len(sent) != 1 || sent[0] != wantPrompt {
				t.Fatalf("tellSoon NoteClosed deliveries=%q, want [%q]", sent, wantPrompt)
			}
			if e := lastChain(h, it); e.Kind != record.ChainSelfReplied || e.Detail != "已答复" {
				t.Fatalf("chain %+v", e)
			}

			// Reopen by hand and attach a fresh reply draft: repeating position "2" must not re-file or re-judge it.
			if code, _ := inboxCall(t, h.routes(), "POST", "/api/v1/inbox/"+it.ID+"/done", `{"done":false}`); code != 200 {
				t.Fatal(code)
			}
			h.Service.inbox.Hold()
			it.SuggestSeq++
			it.Suggestion = &record.InboxSuggestion{Version: it.SuggestSeq, Kind: record.SuggestReply, Text: "示例：重开后的回复草稿"}
			h.Service.inbox.Release()

			collectAndAdmit(h)
			h.Service.inbox.Hold()
			judgeAllAgain(&h.Service.inbox)
			h.Service.inbox.Release()
			h.settleAndWait()
			h.Service.inbox.Hold()
			open, sug = it.Open(), record.CurrentSuggestion(it)
			h.Service.inbox.Release()
			if !open || sug == nil || sug.Text != "示例：重开后的回复草稿" || len(m.asked()) != 1 {
				t.Fatalf("reopened item re-filed/re-judged: open=%v sug=%+v asks=%d", open, sug, len(m.asked()))
			}
		})
	}

	t.Run("over clears draft and files as manager", func(t *testing.T) {
		h, lark, _, it, at := ownerHub(t, `{"state":"over","reason":"已取消"}`)
		h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })
		h.f.setSessions("server", proto.Session{SessionID: "s1", Status: proto.StatusIdle})
		h.Service.inbox.Hold()
		attachReplyDraft(it, "twin")
		h.Service.inbox.Release()

		lark.things = []connector.InboxThing{replied(at, "不用了", "2")}
		collectAndAdmit(h)
		h.settleAndWait()
		h.Service.deliverNotes(context.Background(), h.Service.inbox.inboxRef(it))
		h.Service.inbox.Hold()
		open, doneBy, sug, draft := it.Open(), it.DoneBy, record.CurrentSuggestion(it), it.Agent.Draft
		h.Service.inbox.Release()
		if open || doneBy != doneByManager || sug != nil || draft != "" {
			t.Fatalf("open=%v doneBy=%q sug=%+v draft=%q", open, doneBy, sug, draft)
		}
		wantPrompt := "s1: " + inboxProcessingPrompt("", renderNote(record.InboxNote{Name: prompts.NoteClosed, Text: "read"}, h.Service.owner(context.Background())))
		if sent := h.f.sentToAgents(); len(sent) != 1 || sent[0] != wantPrompt {
			t.Fatalf("tellSoon NoteClosed deliveries=%q, want [%q]", sent, wantPrompt)
		}
		if e := lastChain(h, it); e.Kind != record.ChainDone || e.By != doneByManager {
			t.Fatalf("chain %+v", e)
		}
	})

	t.Run("open verdict keeps reply draft without repeat calls", func(t *testing.T) {
		h, lark, m, it, at := ownerHub(t, `{"state":"open","reason":"还在确认"}`)
		h.Service.inbox.Hold()
		attachReplyDraft(it, "twin")
		h.Service.inbox.Release()

		lark.things = []connector.InboxThing{replied(at, "我看一下", "2")}
		collectAndAdmit(h)
		h.settleAndWait()
		collectAndAdmit(h)
		h.Service.inbox.Hold()
		judgeAllAgain(&h.Service.inbox)
		h.Service.inbox.Release()
		h.settleAndWait()

		h.Service.inbox.Hold()
		open, sug := it.Open(), record.CurrentSuggestion(it)
		h.Service.inbox.Release()
		if !open || sug == nil || sug.Kind != record.SuggestReply || sug.Version != 2 || len(m.asked()) != 1 {
			t.Fatalf("open=%v sug=%+v asks=%d", open, sug, len(m.asked()))
		}
	})
}

// A committed reply on an item with a waiting reply draft (twin, legacy, or failed-attempt) replaces that draft with a
// follow-up SuggestTodo and stays idempotent across repeat collects, settle passes, and manual dismissal.
func TestOwnerReplyWithReplyDraftCommittedReplacesWithTodoIdempotently(t *testing.T) {
	for _, draftMode := range []string{"twin", "legacy", "failed_attempt"} {
		t.Run(draftMode, func(t *testing.T) {
			h, lark, m, it, at := ownerHub(t, `{"state":"committed","reason":"答应明天","todo":"明天把初稿发给 Alice"}`)
			h.Service.inbox.Hold()
			attachReplyDraft(it, draftMode)
			prevVer := record.CurrentSuggestion(it).Version
			h.Service.inbox.Release()

			lark.things = []connector.InboxThing{replied(at, "明天发你", "2")}
			collectAndAdmit(h)
			h.settleAndWait()

			h.Service.inbox.Hold()
			open, g := it.Open(), record.CurrentSuggestion(it)
			draft := ""
			if it.Agent != nil {
				draft = it.Agent.Draft
			}
			instr := it.ReplyInstruction
			h.Service.inbox.Release()
			if !open || g == nil || g.Kind != SuggestTodo || g.Text != "明天把初稿发给 Alice" || g.Version <= prevVer {
				t.Fatalf("open=%v sug=%+v prevVer=%d", open, g, prevVer)
			}
			if draft != "" || instr != nil {
				t.Fatalf("stale draft remnants: draft=%q instr=%+v", draft, instr)
			}

			// Repeat collect + settle pass while SuggestTodo is waiting: no re-ask, SuggestTodo untouched.
			collectAndAdmit(h)
			h.Service.inbox.Hold()
			judgeAllAgain(&h.Service.inbox)
			h.Service.inbox.Release()
			h.settleAndWait()
			h.Service.inbox.Hold()
			g2, open2 := record.CurrentSuggestion(it), it.Open()
			h.Service.inbox.Release()
			if !open2 || g2 == nil || g2.Kind != SuggestTodo || g2.Version != g.Version || len(m.asked()) != 1 {
				t.Fatalf("repeat changed committed todo: open=%v sug=%+v asks=%d", open2, g2, len(m.asked()))
			}

			// Dismiss the SuggestTodo manually; repeating the same reply position must not re-ask or re-offer.
			h.Service.inbox.Hold()
			it.Suggestion = nil
			judgeAllAgain(&h.Service.inbox)
			h.Service.inbox.Release()
			collectAndAdmit(h)
			h.settleAndWait()
			h.Service.inbox.Hold()
			g3, open3 := record.CurrentSuggestion(it), it.Open()
			h.Service.inbox.Release()
			if !open3 || g3 != nil || len(m.asked()) != 1 {
				t.Fatalf("dismissed committed todo re-triggered: open=%v sug=%+v asks=%d", open3, g3, len(m.asked()))
			}

			// A newer reply at position "3" IS judged and can settle the item.
			m.set(`{"state":"replied","reason":"已发"}`)
			lark.things = []connector.InboxThing{replied(at, "已经发你了", "3")}
			collectAndAdmit(h)
			h.settleAndWait()
			h.Service.inbox.Hold()
			open4, of4 := it.Open(), it.SettledOf
			h.Service.inbox.Release()
			if open4 || of4 != "3" || len(m.asked()) != 2 {
				t.Fatalf("newer reply not judged: open=%v settled_of=%q asks=%d", open4, of4, len(m.asked()))
			}
		})
	}
}

// An owner reaction on an item with a waiting reply draft (unread or already read) is judged instead of silently dropped.
func TestOwnerReactionWithReplyDraftIsJudged(t *testing.T) {
	for _, read := range []bool{false, true} {
		name := "acknowledgment clears draft and files"
		if read {
			name = "read item acknowledgment clears draft and delivers NoteClosed"
		}
		t.Run(name, func(t *testing.T) {
			h, lark, m, it, at := ownerHub(t, `{"state":"replied","reason":"已确认"}`)
			h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })
			h.f.setSessions("server", proto.Session{SessionID: "s1", Status: proto.StatusIdle})
			h.Service.inbox.Hold()
			it.Read = read
			attachReplyDraft(it, "twin")
			h.Service.inbox.Release()

			lark.things = []connector.InboxThing{reacted(at, "OK")}
			collectAndAdmit(h)
			h.settleAndWait()
			h.Service.deliverNotes(context.Background(), h.Service.inbox.inboxRef(it))

			h.Service.inbox.Hold()
			open, by, of := it.Open(), it.DoneBy, it.SettledOf
			sug, draft := record.CurrentSuggestion(it), it.Agent.Draft
			h.Service.inbox.Release()
			if open || by != "replied" || of != "reaction:m1:OK" || sug != nil || draft != "" {
				t.Fatalf("open=%v by=%q of=%q sug=%+v draft=%q", open, by, of, sug, draft)
			}
			wantPrompt := "s1: " + inboxProcessingPrompt("", renderNote(record.InboxNote{Name: prompts.NoteClosed, Text: "self_replied"}, h.Service.owner(context.Background())))
			if sent := h.f.sentToAgents(); len(sent) != 1 || sent[0] != wantPrompt {
				t.Fatalf("tellSoon NoteClosed deliveries=%q, want [%q]", sent, wantPrompt)
			}
			if e := lastChain(h, it); e.Kind != record.ChainSelfReplied || e.Text != "你在Example里点了表情确认" {
				t.Fatalf("chain %+v", e)
			}
			if len(m.asked()) != 1 {
				t.Fatalf("asks=%d, want 1", len(m.asked()))
			}
		})
	}

	t.Run("open verdict keeps reply draft", func(t *testing.T) {
		h, lark, m, it, at := ownerHub(t, `{"state":"open","reason":"还需要发初稿"}`)
		h.Service.inbox.Hold()
		attachReplyDraft(it, "twin")
		h.Service.inbox.Release()

		lark.things = []connector.InboxThing{reacted(at, "THUMBSUP")}
		collectAndAdmit(h)
		h.settleAndWait()
		h.Service.inbox.Hold()
		judgeAllAgain(&h.Service.inbox)
		h.Service.inbox.Release()
		h.settleAndWait()

		h.Service.inbox.Hold()
		open, sug := it.Open(), record.CurrentSuggestion(it)
		h.Service.inbox.Release()
		if !open || sug == nil || sug.Kind != record.SuggestReply || sug.Version != 2 || len(m.asked()) != 1 {
			t.Fatalf("open=%v sug=%+v asks=%d", open, sug, len(m.asked()))
		}
	})
}

// Existing SuggestTodo and in-flight/uncertain reply attempts are never overwritten or cleared by owner responses;
// non-reply suggestions (SuggestAgent, SuggestHandoff, SuggestConclusion, Handback) are never judged as reply drafts.
func TestOwnerResponseProtectsSuggestTodoAndNonReplySuggestions(t *testing.T) {
	t.Run("existing SuggestTodo survives DoneReplied and reaction", func(t *testing.T) {
		h, lark, m, it, at := ownerHub(t, `{"state":"committed","reason":"答应","todo":"新待办"}`)
		h.Service.inbox.Hold()
		it.SuggestSeq = 1
		it.Suggestion = &record.InboxSuggestion{Version: 1, Kind: SuggestTodo, Text: "示例：已有跟进待办"}
		h.Service.inbox.Release()

		lark.things = []connector.InboxThing{replied(at, "明天发你", "2")}
		collectAndAdmit(h)
		h.settleAndWait()

		h.Service.inbox.Hold()
		open, sug := it.Open(), record.CurrentSuggestion(it)
		h.Service.inbox.Release()
		if !open || sug == nil || sug.Kind != SuggestTodo || sug.Text != "示例：已有跟进待办" || sug.Version != 1 {
			t.Fatalf("existing SuggestTodo mutated/cleared on reply: open=%v sug=%+v", open, sug)
		}
		if len(m.asked()) != 0 {
			t.Fatalf("asks=%d, want 0", len(m.asked()))
		}

		lark.things = []connector.InboxThing{reacted(at, "OK")}
		collectAndAdmit(h)
		h.settleAndWait()
		h.Service.inbox.Hold()
		open, sug = it.Open(), record.CurrentSuggestion(it)
		h.Service.inbox.Release()
		if !open || sug == nil || sug.Kind != SuggestTodo || sug.Text != "示例：已有跟进待办" || len(m.asked()) != 0 {
			t.Fatalf("existing SuggestTodo mutated/cleared on reaction: open=%v sug=%+v asks=%d", open, sug, len(m.asked()))
		}
	})

	for _, status := range []string{record.SuggestionSending, record.SuggestionUnknown} {
		t.Run("active reply attempt "+status+" not filed or judged", func(t *testing.T) {
			h, lark, m, it, at := ownerHub(t, `{"state":"replied","reason":"已回复"}`)
			h.Service.inbox.Hold()
			attachReplyDraft(it, "twin")
			it.SuggestionAttempts = []*record.InboxSuggestionAttempt{{Version: 2, Status: status, Text: "示例：发送中"}}
			if status == record.SuggestionSending {
				it.SuggestionAttempts[0].SenderStarted()
			}
			h.Service.inbox.Release()

			lark.things = []connector.InboxThing{replied(at, "示例：发送中", "2")}
			collectAndAdmit(h)
			h.settleAndWait()

			h.Service.inbox.Hold()
			open, sug := it.Open(), record.CurrentSuggestion(it)
			h.Service.inbox.Release()
			if !open || sug == nil || sug.Kind != record.SuggestReply || sug.Version != 2 || len(m.asked()) != 0 {
				t.Fatalf("attempt %s disturbed: open=%v sug=%+v asks=%d", status, open, sug, len(m.asked()))
			}
		})
	}

	for _, tc := range []struct {
		name string
		sug  *record.InboxSuggestion
	}{
		{"SuggestAgent", &record.InboxSuggestion{Version: 1, Kind: SuggestAgent, Text: "示例：启动助手"}},
		{"SuggestHandoff", &record.InboxSuggestion{Version: 1, Kind: SuggestHandoff, Text: "示例：转交", MachineID: "m1", SessionID: "s2"}},
		{"SuggestConclusion", &record.InboxSuggestion{Version: 1, Kind: SuggestConclusion, Text: "示例：无需处理"}},
		{"SuggestReply handback", &record.InboxSuggestion{Version: 1, Kind: record.SuggestReply, Handback: true, Text: "示例：请确认方向"}},
	} {
		t.Run("DoneReplied and reaction protect "+tc.name, func(t *testing.T) {
			h, lark, m, it, at := ownerHub(t, `{"state":"replied","reason":"已确认"}`)
			h.Service.inbox.Hold()
			it.SuggestSeq = tc.sug.Version
			it.Suggestion = tc.sug
			h.Service.inbox.Release()

			lark.things = []connector.InboxThing{replied(at, "示例：回复", "2")}
			collectAndAdmit(h)
			h.settleAndWait()
			h.Service.inbox.Hold()
			open, sug, ev := it.Open(), record.CurrentSuggestion(it), it.OwnerResponse
			h.Service.inbox.Release()
			if !open || sug == nil || sug.Kind != tc.sug.Kind || sug.Handback != tc.sug.Handback || ev != nil || len(m.asked()) != 0 {
				t.Fatalf("%s disturbed by DoneReplied: open=%v sug=%+v ev=%+v asks=%d", tc.name, open, sug, ev, len(m.asked()))
			}

			lark.things = []connector.InboxThing{reacted(at, "OK")}
			collectAndAdmit(h)
			h.settleAndWait()

			h.Service.inbox.Hold()
			open, sug = it.Open(), record.CurrentSuggestion(it)
			h.Service.inbox.Release()
			if !open || sug == nil || sug.Kind != tc.sug.Kind || sug.Handback != tc.sug.Handback || len(m.asked()) != 0 {
				t.Fatalf("%s disturbed by reaction: open=%v sug=%+v asks=%d", tc.name, open, sug, len(m.asked()))
			}
		})
	}
}

// Rejecting SuggestTodo or rejecting/instructing SuggestReply via the real HTTP /suggestion endpoint moves handling to
// HandlingLooking; subsequent polls repeating the same DoneReplied position must NOT fall through to settleThing and
// forcibly file the item or kill the active processing conversation.
func TestOwnerReplyRealSuggestionRejectAndInstructNotFiledByRepeat(t *testing.T) {
	t.Run("reject SuggestTodo via HTTP keeps item open in HandlingLooking", func(t *testing.T) {
		h, lark, m, it, at := ownerHub(t, `{"state":"committed","reason":"答应明天","todo":"明天把初稿发给 Alice"}`)
		h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })
		h.Service.inbox.Hold()
		attachReplyDraft(it, "twin")
		h.Service.inbox.Release()

		lark.things = []connector.InboxThing{replied(at, "明天发你", "2")}
		collectAndAdmit(h)
		h.settleAndWait()

		code, out := suggestionCall(t, h, it.ID, `{"version":3,"action":"reject"}`)
		if code != http.StatusOK {
			t.Fatalf("reject SuggestTodo failed: code=%d out=%+v", code, out)
		}
		h.Service.inbox.Hold()
		stateBefore := it.Handling.State
		h.Service.inbox.Release()
		if stateBefore != record.HandlingLooking {
			t.Fatalf("expected HandlingLooking after reject, got %q", stateBefore)
		}

		// Repeating the same DoneReplied report while the rejection turn is running must NOT file the item.
		collectAndAdmit(h)
		h.Service.inbox.Hold()
		judgeAllAgain(&h.Service.inbox)
		h.Service.inbox.Release()
		h.settleAndWait()

		h.Service.inbox.Hold()
		open, stateAfter := it.Open(), it.Handling.State
		h.Service.inbox.Release()
		if !open || stateAfter != record.HandlingLooking || len(m.asked()) != 1 {
			t.Fatalf("repeat DoneReplied filed rejected SuggestTodo: open=%v state=%q asks=%d", open, stateAfter, len(m.asked()))
		}

		// A brand-new reply position while HandlingLooking is still active must also NOT file via settleThing:
		// it queues the new evidence until handling converges, then settleInbox judges it immediately.
		m.set(`{"state":"replied","reason":"已发"}`)
		lark.things = []connector.InboxThing{replied(at, "已经发你了", "3")}
		collectAndAdmit(h)
		h.settleAndWait()
		h.Service.inbox.Hold()
		openNew, stateNew, evNew := it.Open(), it.Handling.State, it.OwnerResponse
		h.Service.inbox.Release()
		if !openNew || stateNew != record.HandlingLooking || evNew == nil || evNew.Position != "3" || len(m.asked()) != 1 {
			t.Fatalf("new DoneReplied during HandlingLooking broke turn: open=%v state=%q ev=%+v asks=%d", openNew, stateNew, evNew, len(m.asked()))
		}

		h.Service.inbox.Hold()
		it.Handling.State = record.HandlingDone
		it.Agent.State = record.AgentDrafted
		it.Agent.Wake, it.Agent.WakeSlot, it.Agent.DeferredAt = false, false, nil
		it.SuggestSeq++
		it.Suggestion = &record.InboxSuggestion{Version: it.SuggestSeq, Kind: record.SuggestReply, Text: "示例：重写后新草稿"}
		h.Service.inbox.Release()
		h.settleAndWait()
		h.Service.inbox.Hold()
		openDone, byDone, ofDone, sugDone := it.Open(), it.DoneBy, it.SettledOf, record.CurrentSuggestion(it)
		h.Service.inbox.Release()
		if openDone || byDone != "replied" || ofDone != "3" || sugDone != nil || len(m.asked()) != 2 {
			t.Fatalf("new DoneReplied not judged after convergence: open=%v by=%q of=%q sug=%+v asks=%d", openDone, byDone, ofDone, sugDone, len(m.asked()))
		}
	})

	for _, tc := range []struct {
		name           string
		body           string
		wantReplyInstr bool
	}{
		{"reject SuggestReply via HTTP", `{"version":2,"action":"reject"}`, false},
		{"instruct SuggestReply via HTTP", `{"version":2,"action":"instruct","text":"示例：简短一点"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, lark, m, it, at := ownerHub(t, `{"state":"open","reason":"先看下"}`)
			h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })
			h.Service.inbox.Hold()
			attachReplyDraft(it, "twin")
			h.Service.inbox.Release()

			lark.things = []connector.InboxThing{replied(at, "收到我先看下", "2")}
			collectAndAdmit(h)
			h.settleAndWait()

			code, out := suggestionCall(t, h, it.ID, tc.body)
			if code != http.StatusOK {
				t.Fatalf("suggestion %s failed: code=%d out=%+v", tc.name, code, out)
			}

			// Repeat collect while the rejection / rewrite turn runs: must NOT fall through to settleThing.
			collectAndAdmit(h)
			h.Service.inbox.Hold()
			judgeAllAgain(&h.Service.inbox)
			h.Service.inbox.Release()
			h.settleAndWait()

			h.Service.inbox.Hold()
			open, state, instr := it.Open(), it.Handling.State, it.ReplyInstruction
			h.Service.inbox.Release()
			if !open || state != record.HandlingLooking || (instr != nil) != tc.wantReplyInstr || len(m.asked()) != 1 {
				t.Fatalf("repeat DoneReplied broke %s: open=%v state=%q instr=%+v asks=%d", tc.name, open, state, instr, len(m.asked()))
			}

			// A brand-new reply position arriving during the active rejection/rewrite turn must keep HandlingLooking
			// alive, record position "3", and judge once handling converges back to HandlingDone.
			m.set(`{"state":"replied","reason":"已发"}`)
			lark.things = []connector.InboxThing{replied(at, "已经发你了", "3")}
			collectAndAdmit(h)
			h.settleAndWait()
			h.Service.inbox.Hold()
			openNew, stateNew, evNew := it.Open(), it.Handling.State, it.OwnerResponse
			h.Service.inbox.Release()
			if !openNew || stateNew != record.HandlingLooking || evNew == nil || evNew.Position != "3" || len(m.asked()) != 1 {
				t.Fatalf("new DoneReplied during %s broke turn: open=%v state=%q ev=%+v asks=%d", tc.name, openNew, stateNew, evNew, len(m.asked()))
			}

			h.Service.inbox.Hold()
			it.Handling.State = record.HandlingDone
			it.Agent.State = record.AgentDrafted
			it.Agent.Wake, it.Agent.WakeSlot, it.Agent.DeferredAt = false, false, nil
			it.SuggestSeq++
			it.Suggestion = &record.InboxSuggestion{Version: it.SuggestSeq, Kind: record.SuggestReply, Text: "示例：重写后新草稿"}
			h.Service.inbox.Release()
			h.settleAndWait()
			h.Service.inbox.Hold()
			openDone, byDone, ofDone, sugDone := it.Open(), it.DoneBy, it.SettledOf, record.CurrentSuggestion(it)
			h.Service.inbox.Release()
			if openDone || byDone != "replied" || ofDone != "3" || sugDone != nil || len(m.asked()) != 2 {
				t.Fatalf("new DoneReplied after %s not judged on convergence: open=%v by=%q of=%q sug=%+v asks=%d", tc.name, openDone, byDone, ofDone, sugDone, len(m.asked()))
			}
		})
	}
}

// Across every active conversationHandles state, an incoming DoneReplied with a new OwnerResponse position never falls
// through to settleThing or invokes the model while active; savingRetry avoids mutating open at all, while all other
// active states keep the evidence so settleInbox judges it as soon as handling converges.
func TestOwnerReplyConversationHandlesDefersAndJudgesAfterConvergence(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name        string
		savingRetry bool
		setup       func(*record.InboxItem)
		converge    func(*record.InboxItem)
	}{
		{
			name:     "HandlingLooking",
			setup:    func(it *record.InboxItem) { attachReplyDraft(it, "twin"); it.Handling.State = record.HandlingLooking },
			converge: func(it *record.InboxItem) { it.Handling.State = record.HandlingDone },
		},
		{
			name:     "HandlingAgent",
			setup:    func(it *record.InboxItem) { attachReplyDraft(it, "twin"); it.Handling.State = record.HandlingAgent },
			converge: func(it *record.InboxItem) { it.Handling.State = record.HandlingDone },
		},
		{
			name:     "HandlingWaiting",
			setup:    func(it *record.InboxItem) { attachReplyDraft(it, "twin"); it.Handling.State = record.HandlingWaiting },
			converge: func(it *record.InboxItem) { it.Handling.State = record.HandlingDone },
		},
		{
			name: "AgentQueued_no_Handling",
			setup: func(it *record.InboxItem) {
				it.Handling = nil
				it.Agent = &record.InboxAgent{State: record.AgentQueued}
			},
			converge: func(it *record.InboxItem) { it.Agent.State = record.AgentSkipped },
		},
		{
			name: "AgentRunning_no_Handling",
			setup: func(it *record.InboxItem) {
				it.Handling = nil
				it.Agent = &record.InboxAgent{State: record.AgentRunning}
			},
			converge: func(it *record.InboxItem) { it.Agent.State = record.AgentSkipped },
		},
		{
			name:     "Wake",
			setup:    func(it *record.InboxItem) { attachReplyDraft(it, "twin"); it.Agent.Wake = true },
			converge: func(it *record.InboxItem) { it.Agent.Wake = false },
		},
		{
			name:     "DeferredAt",
			setup:    func(it *record.InboxItem) { attachReplyDraft(it, "twin"); it.Agent.DeferredAt = &now },
			converge: func(it *record.InboxItem) { it.Agent.DeferredAt = nil },
		},
		{
			name:     "WakeSlot",
			setup:    func(it *record.InboxItem) { attachReplyDraft(it, "twin"); it.Agent.WakeSlot = true },
			converge: func(it *record.InboxItem) { it.Agent.WakeSlot = false },
		},
		{
			name:        "savingRetry",
			savingRetry: true,
			setup:       func(it *record.InboxItem) { attachReplyDraft(it, "twin"); it.Agent.HoldForRetry() },
			converge:    func(it *record.InboxItem) { it.Agent.RetrySettled() },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, lark, m, it, at := ownerHub(t, `{"state":"replied","reason":"已答复"}`)
			holdHandPass(t, h)
			h.Service.inbox.Hold()
			tc.setup(it)
			h.Service.inbox.Release()

			lark.things = []connector.InboxThing{replied(at, "下午三点给你", "2")}
			collectAndAdmit(h)
			h.settleAndWait()

			h.Service.inbox.Hold()
			openActive, evActive := it.Open(), it.OwnerResponse
			h.Service.inbox.Release()
			if !openActive || len(m.asked()) != 0 {
				t.Fatalf("active %s penetrated settleThing or called model: open=%v asks=%d", tc.name, openActive, len(m.asked()))
			}
			if tc.savingRetry {
				if evActive != nil {
					t.Fatalf("savingRetry mutated OwnerResponse: %+v", evActive)
				}
			} else if evActive == nil || evActive.Position != "2" {
				t.Fatalf("active %s did not keep OwnerResponse: %+v", tc.name, evActive)
			}

			// Once handling converges, settleInbox judges the reply (after next collect for savingRetry).
			h.Service.inbox.Hold()
			tc.converge(it)
			h.Service.inbox.Release()
			if tc.savingRetry {
				collectAndAdmit(h)
			}
			h.settleAndWait()

			h.Service.inbox.Hold()
			openDone, byDone, ofDone, sugDone := it.Open(), it.DoneBy, it.SettledOf, record.CurrentSuggestion(it)
			h.Service.inbox.Release()
			if openDone || byDone != "replied" || ofDone != "2" || sugDone != nil || len(m.asked()) != 1 {
				t.Fatalf("post-convergence %s failed to settle: open=%v by=%q of=%q sug=%+v asks=%d", tc.name, openDone, byDone, ofDone, sugDone, len(m.asked()))
			}
		})
	}
}

// Fail-closed on-demand publication tombstones (pending or failed) are never superseded or filed by owner responses;
// superseding a published on-demand draft records its text in RejectedReplyDrafts so reply policy never treats that
// text as an owner-authored direct send on /reply.
func TestOwnerResponseOnDemandDraftRejectedHistoryAndTombstones(t *testing.T) {
	for _, tc := range []struct {
		name    string
		pending bool
		failed  bool
	}{
		{"ReplyPublicationPending", true, false},
		{"ReplyPublicationFailed", false, true},
	} {
		t.Run(tc.name+" protected against reply and reaction", func(t *testing.T) {
			h, lark, m, it, at := ownerHub(t, `{"state":"replied","reason":"已回复"}`)
			h.Service.inbox.Hold()
			it.SuggestSeq = 1
			it.Suggestion = &record.InboxSuggestion{
				Version: 1, Kind: record.SuggestReply, Text: "示例：未完成发布草稿", OnDemand: true,
				ReplyPublicationPending: tc.pending, ReplyPublicationFailed: tc.failed,
			}
			h.Service.inbox.Release()

			lark.things = []connector.InboxThing{replied(at, "示例：回复", "2")}
			collectAndAdmit(h)
			h.settleAndWait()
			h.Service.inbox.Hold()
			open, sug, ev := it.Open(), record.CurrentSuggestion(it), it.OwnerResponse
			h.Service.inbox.Release()
			if !open || sug == nil || sug.ReplyPublicationPending != tc.pending || sug.ReplyPublicationFailed != tc.failed || ev != nil || len(m.asked()) != 0 {
				t.Fatalf("tombstone %s breached by DoneReplied: open=%v sug=%+v ev=%+v asks=%d", tc.name, open, sug, ev, len(m.asked()))
			}

			lark.things = []connector.InboxThing{reacted(at, "OK")}
			collectAndAdmit(h)
			h.settleAndWait()
			h.Service.inbox.Hold()
			open, sug = it.Open(), record.CurrentSuggestion(it)
			h.Service.inbox.Release()
			if !open || sug == nil || sug.ReplyPublicationPending != tc.pending || sug.ReplyPublicationFailed != tc.failed || len(m.asked()) != 0 {
				t.Fatalf("tombstone %s breached by reaction: open=%v sug=%+v asks=%d", tc.name, open, sug, len(m.asked()))
			}
		})
	}

	t.Run("superseded OnDemand draft is recorded and blocked on /reply policy", func(t *testing.T) {
		const generated = "Synthetic on-demand draft superseded by owner commitment"
		m, model := newOwnerModel(t, `{"state":"committed","reason":"答应明天","todo":"示例：明天发初稿"}`)
		lark := &extensionLark{}
		h, _ := admitHub(t, model, lark)
		at := time.Now().Add(-time.Minute)
		lark.things = []connector.InboxThing{larkDM("F1", "1", "1", 1, at, "初稿什么时候好？")}
		collectAndAdmit(h)
		waitTriage(h)
		it := larkItem(h, "F1")
		if it == nil {
			t.Fatal("missing migrated lark item")
		}
		h.setConfig(func(c *assistantwire.InboxConfig) { c.ReplyPolicy = legacyReplyPolicyTestConfig() })
		h.Service.inbox.Hold()
		it.SuggestSeq = 1
		it.Suggestion = &record.InboxSuggestion{Version: 1, Kind: record.SuggestReply, Text: generated, OnDemand: true, At: at}
		h.Service.inbox.Release()

		done := larkDM("F1", "1", "1", 1, at, "初稿什么时候好？")
		done.Done = connector.DoneReplied
		done.OwnerResponse = &connectorwire.OwnerResponse{Kind: connectorwire.OwnerResponseReply, Position: "2", Text: "明天发你", At: time.Now()}
		lark.things = []connector.InboxThing{done}
		collectAndAdmit(h)
		h.settleAndWait()

		h.Service.inbox.Hold()
		g := record.CurrentSuggestion(it)
		rejectedLast, rejectedAll := it.RejectedReplyDraft, slices.Clone(it.RejectedReplyDrafts)
		// Clear the SuggestTodo and mark owner_only policy to verify direct /reply cannot bypass with the superseded model text.
		it.Suggestion = nil
		it.ReplyCategory, it.ReplyMode = "approval_permission", "owner_only"
		it.ReplyClassifiedOf, it.ReplyPolicyRev = record.ReplyPolicyContentVersion(it), "test-v1"
		it.ReplyReviewed = false
		h.Service.inbox.Release()

		if g == nil || g.Kind != SuggestTodo || len(m.asked()) != 1 {
			t.Fatalf("expected committed SuggestTodo, got sug=%+v asks=%d", g, len(m.asked()))
		}
		if rejectedLast != generated || !slices.Contains(rejectedAll, generated) {
			t.Fatalf("superseded on-demand draft not remembered: last=%q all=%q", rejectedLast, rejectedAll)
		}

		code, out := inboxCall(t, h.routes(), http.MethodPost, "/api/v1/inbox/"+it.ID+"/reply", fmt.Sprintf(`{"text":%q}`, generated))
		if code == http.StatusOK || len(lark.got) != 0 {
			t.Fatalf("superseded on-demand text bypassed reply policy on /reply: code=%d out=%+v sends=%+v", code, out, lark.got)
		}
		const ownerText = "Distinct owner-authored reply after superseded draft"
		code, out = inboxCall(t, h.routes(), http.MethodPost, "/api/v1/inbox/"+it.ID+"/reply", fmt.Sprintf(`{"text":%q}`, ownerText))
		if code != http.StatusOK || len(lark.got) != 1 || lark.got[0].Text != ownerText {
			t.Fatalf("distinct owner text blocked: code=%d out=%+v sends=%+v", code, out, lark.got)
		}
	})
}

// If a fresh /draft replaces the suggestion version while judgeOwnerResponse waits on the model, the stale verdict is
// discarded, the newer draft stays intact, and the item is left for re-evaluation on the next pass.
func TestOwnerResponseConcurrentDraftDuringJudgeDiscardsStaleVerdict(t *testing.T) {
	h, lark, m, it, at := ownerHub(t, `{"state":"replied","reason":"已答复"}`)
	h.Service.inbox.Hold()
	attachReplyDraft(it, "twin")
	h.Service.inbox.Release()

	lark.things = []connector.InboxThing{replied(at, "下午三点给你", "2")}
	collectAndAdmit(h)

	m.mu.Lock()
	m.during = func() {
		h.Service.inbox.Hold()
		it.SuggestSeq = 3
		it.Suggestion = &record.InboxSuggestion{Version: 3, Kind: record.SuggestReply, Text: "示例：并发新草稿", At: time.Now().UTC()}
		h.Service.inbox.Release()
	}
	m.mu.Unlock()

	h.settleAndWait()
	h.Service.inbox.Hold()
	open1, sug1 := it.Open(), record.CurrentSuggestion(it)
	h.Service.inbox.Release()
	if !open1 || sug1 == nil || sug1.Version != 3 || sug1.Text != "示例：并发新草稿" {
		t.Fatalf("concurrent draft overwritten: open=%v sug=%+v", open1, sug1)
	}

	// Next pass runs immediately because the race left it to be judged again, and settles v3 cleanly.
	h.settleAndWait()
	h.Service.inbox.Hold()
	open2, sug2 := it.Open(), record.CurrentSuggestion(it)
	h.Service.inbox.Release()
	if open2 || sug2 != nil || len(m.asked()) != 2 {
		t.Fatalf("next pass did not settle after race: open=%v sug=%+v asks=%d", open2, sug2, len(m.asked()))
	}
}

// Migrated sources (Extra != nil / applyMigrated) defer DoneReplied+OwnerResponse to judgeOwnerResponse, protect
// existing SuggestTodo from forcible settleThing filing, accept OwnerResponseReaction via takeOwnerResponse, and clean
// up replaceable SuggestReply drafts even on plain DoneReplied without OwnerResponse.
func TestMigratedLarkOwnerResponseAndSettleThingDraftCleanup(t *testing.T) {
	t.Run("migrated DoneReplied with OwnerResponse judges reply draft and protects SuggestTodo", func(t *testing.T) {
		m, model := newOwnerModel(t, `{"state":"committed","reason":"答应明天","todo":"示例：明天把初稿发给 Alice"}`)
		lark := &extensionLark{}
		h, _ := admitHub(t, model, lark)
		at := time.Now().Add(-time.Minute)
		lark.things = []connector.InboxThing{larkDM("M1", "1", "1", 1, at, "初稿什么时候好？")}
		collectAndAdmit(h)
		waitTriage(h)
		it := larkItem(h, "M1")
		if it == nil {
			t.Fatal("missing migrated item")
		}
		h.Service.inbox.Hold()
		attachReplyDraft(it, "twin")
		h.Service.inbox.Release()

		done := larkDM("M1", "1", "1", 1, at, "初稿什么时候好？")
		done.Done = connector.DoneReplied
		done.OwnerResponse = &connectorwire.OwnerResponse{Kind: connectorwire.OwnerResponseReply, Position: "2", Text: "明天发你", At: time.Now()}
		lark.things = []connector.InboxThing{done}
		collectAndAdmit(h)

		h.Service.inbox.Hold()
		openAfterCollect, ev := it.Open(), it.OwnerResponse
		h.Service.inbox.Release()
		if !openAfterCollect || ev == nil || ev.Position != "2" {
			t.Fatalf("applyMigrated bypassed deferOwnerReply: open=%v ev=%+v", openAfterCollect, ev)
		}

		h.settleAndWait()
		h.Service.inbox.Hold()
		openAfterJudge, g := it.Open(), record.CurrentSuggestion(it)
		h.Service.inbox.Release()
		if !openAfterJudge || g == nil || g.Kind != SuggestTodo || g.Version != 3 || len(m.asked()) != 1 {
			t.Fatalf("expected committed SuggestTodo v3, got open=%v sug=%+v asks=%d", openAfterJudge, g, len(m.asked()))
		}

		// Repeat migrated DoneReplied report with the same or even a newer position while SuggestTodo waits: must NOT file.
		collectAndAdmit(h)
		done2 := larkDM("M1", "1", "1", 1, at, "初稿什么时候好？")
		done2.Done = connector.DoneReplied
		done2.OwnerResponse = &connectorwire.OwnerResponse{Kind: connectorwire.OwnerResponseReply, Position: "3", Text: "明天上午", At: time.Now()}
		lark.things = []connector.InboxThing{done2}
		collectAndAdmit(h)
		h.settleAndWait()

		h.Service.inbox.Hold()
		openStill, gStill := it.Open(), record.CurrentSuggestion(it)
		h.Service.inbox.Release()
		if !openStill || gStill == nil || gStill.Kind != SuggestTodo || gStill.Version != 3 || len(m.asked()) != 1 {
			t.Fatalf("applyMigrated filed past waiting SuggestTodo: open=%v sug=%+v asks=%d", openStill, gStill, len(m.asked()))
		}
	})

	t.Run("migrated item accepts OwnerResponseReaction via takeOwnerResponse", func(t *testing.T) {
		m, model := newOwnerModel(t, `{"state":"replied","reason":"已确认"}`)
		lark := &extensionLark{}
		h, _ := admitHub(t, model, lark)
		h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })
		h.f.setSessions("server", proto.Session{SessionID: "s1", Status: proto.StatusIdle})
		at := time.Now().Add(-time.Minute)
		lark.things = []connector.InboxThing{larkDM("M2", "1", "1", 1, at, "收到请确认")}
		collectAndAdmit(h)
		waitTriage(h)
		it := larkItem(h, "M2")
		if it == nil {
			t.Fatal("missing migrated item")
		}
		h.Service.inbox.Hold()
		attachReplyDraft(it, "twin")
		h.Service.inbox.Release()

		reactThing := larkDM("M2", "1", "1", 1, at, "收到请确认")
		reactThing.OwnerResponse = &connectorwire.OwnerResponse{Kind: connectorwire.OwnerResponseReaction, Position: "reaction:m1:OK", Reaction: "OK", At: time.Now()}
		lark.things = []connector.InboxThing{reactThing}
		collectAndAdmit(h)
		h.settleAndWait()
		h.Service.deliverNotes(context.Background(), h.Service.inbox.inboxRef(it))

		h.Service.inbox.Hold()
		open, by, of, sug, draft := it.Open(), it.DoneBy, it.SettledOf, record.CurrentSuggestion(it), it.Agent.Draft
		h.Service.inbox.Release()
		wantPrompt := "s1: " + inboxProcessingPrompt("", renderNote(record.InboxNote{Name: prompts.NoteClosed, Text: "self_replied"}, h.Service.owner(context.Background())))
		if sent := h.f.sentToAgents(); len(sent) != 1 || sent[0] != wantPrompt {
			t.Fatalf("migrated reaction NoteClosed deliveries=%q, want [%q]", sent, wantPrompt)
		}
		if open || by != "replied" || of != "reaction:m1:OK" || sug != nil || draft != "" || len(m.asked()) != 1 {
			t.Fatalf("migrated reaction failed: open=%v by=%q of=%q sug=%+v draft=%q asks=%d", open, by, of, sug, draft, len(m.asked()))
		}
	})

	t.Run("plain DoneReplied without OwnerResponse clears replaceable drafts via settleThing", func(t *testing.T) {
		for _, mode := range []string{"twin", "on_demand"} {
			t.Run(mode, func(t *testing.T) {
				_, model := newOwnerModel(t, `{"state":"open"}`)
				lark := &extensionLark{}
				h, _ := admitHub(t, model, lark)
				at := time.Now().Add(-time.Minute)
				lark.things = []connector.InboxThing{larkDM("M3", "1", "1", 1, at, "在吗")}
				collectAndAdmit(h)
				waitTriage(h)
				it := larkItem(h, "M3")
				h.Service.inbox.Hold()
				attachReplyDraft(it, mode)
				h.Service.inbox.Release()

				done := larkDM("M3", "1", "1", 1, at, "在吗")
				done.Done = connector.DoneReplied
				lark.things = []connector.InboxThing{done}
				collectAndAdmit(h)

				h.Service.inbox.Hold()
				open, by, sug, instr := it.Open(), it.DoneBy, record.CurrentSuggestion(it), it.ReplyInstruction
				draft := ""
				if it.Agent != nil {
					draft = it.Agent.Draft
				}
				rejected := it.RejectedReplyDraft
				h.Service.inbox.Release()
				if open || by != "replied" || sug != nil || draft != "" || instr != nil {
					t.Fatalf("settleThing left ghost draft (%s): open=%v by=%q sug=%+v draft=%q instr=%+v", mode, open, by, sug, draft, instr)
				}
				if mode == "on_demand" && rejected != "示例：按需生成草稿" {
					t.Fatalf("settleThing did not remember superseded on-demand draft: %q", rejected)
				}
			})
		}
	})
}

// Negative guards on owner-response paths when a reply draft is present: ownSend, VisibilityExcluded,
// ExternallyRouted, inboxVisibilityModelAllowed=false, and active conversationHandles states.
func TestOwnerResponseNegativeGuardsWithReplyDraft(t *testing.T) {
	for _, tc := range []struct {
		name         string
		handling     string
		last         string
		pos          string
		wantOpen     bool
		wantDoneBy   string
		wantSugAlive bool
	}{
		{"ownSend t.Last empty stays open", record.HandlingDone, "", "101", true, "", true},
		{"ownSend t.Last matches open.Last stays open", record.HandlingDone, "100", "101", true, "", true},
		{"ownSend t.Last matches r.Position stays open", record.HandlingDone, "101", "101", true, "", true},
		{"newer inbound t.Last with external reply not swallowed (HandlingDone)", record.HandlingDone, "102", "103", false, "replied", false},
		{"newer inbound t.Last with external reply not swallowed (HandlingWaiting)", record.HandlingWaiting, "102", "103", false, "replied", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, lark, m, it, at := ownerHub(t, `{"state":"replied","reason":"已答复"}`)
			h.Service.inbox.Hold()
			it.Last = "100"
			attachReplyDraft(it, "twin")
			it.Handling.State = tc.handling
			it.Agent.SentOf = "100"
			h.Service.inbox.Release()

			rep := replied(at, "示例：回复文本", tc.pos)
			rep.Last = tc.last
			lark.things = []connector.InboxThing{rep}
			collectAndAdmit(h)
			h.settleAndWait()

			h.Service.inbox.Hold()
			open, doneBy, sug, ev := it.Open(), it.DoneBy, record.CurrentSuggestion(it), it.OwnerResponse
			h.Service.inbox.Release()
			if open != tc.wantOpen || doneBy != tc.wantDoneBy || (sug != nil) != tc.wantSugAlive || ev != nil || len(m.asked()) != 0 {
				t.Fatalf("%s: open=%v doneBy=%q sug=%+v ev=%+v asks=%d", tc.name, open, doneBy, sug, ev, len(m.asked()))
			}
		})
	}

	t.Run("VisibilityExcluded blocks reaction judgment", func(t *testing.T) {
		h, lark, m, it, at := ownerHub(t, `{"state":"replied","reason":"已确认"}`)
		h.Service.inbox.Hold()
		attachReplyDraft(it, "twin")
		it.VisibilityExcluded = true
		h.Service.inbox.Release()

		lark.things = []connector.InboxThing{reacted(at, "OK")}
		collectAndAdmit(h)
		h.settleAndWait()

		h.Service.inbox.Hold()
		open, sug := it.Open(), record.CurrentSuggestion(it)
		h.Service.inbox.Release()
		if !open || sug == nil || sug.Kind != record.SuggestReply || len(m.asked()) != 0 {
			t.Fatalf("VisibilityExcluded breached: open=%v sug=%+v asks=%d", open, sug, len(m.asked()))
		}
	})

	t.Run("externallyRouted blocks reaction judgment", func(t *testing.T) {
		h, lark, m, it, at := ownerHub(t, `{"state":"replied","reason":"已确认"}`)
		h.Service.inbox.Hold()
		attachReplyDraft(it, "twin")
		it.ExternalRouteOf = it.Last
		h.Service.inbox.Release()

		lark.things = []connector.InboxThing{reacted(at, "OK")}
		collectAndAdmit(h)
		h.settleAndWait()

		h.Service.inbox.Hold()
		open, sug := it.Open(), record.CurrentSuggestion(it)
		h.Service.inbox.Release()
		if !open || sug == nil || sug.Kind != record.SuggestReply || len(m.asked()) != 0 {
			t.Fatalf("externallyRouted breached: open=%v sug=%+v asks=%d", open, sug, len(m.asked()))
		}
	})

	t.Run("dynamic visibility config fails closed before model", func(t *testing.T) {
		h, lark, m, it, at := ownerHub(t, `{"state":"replied","reason":"已答复"}`)
		h.Service.inbox.Hold()
		attachReplyDraft(it, "twin")
		h.Service.inbox.Release()

		lark.things = []connector.InboxThing{replied(at, "私密回复", "2")}
		collectAndAdmit(h)
		h.setConfig(func(cfg *assistantwire.InboxConfig) {
			cfg.Visibility = &assistantwire.InboxVisibilityConfig{Sources: []string{"example"}, DirectChats: true}
		})
		h.settleAndWait()

		h.Service.inbox.Hold()
		open, excluded, sug := it.Open(), it.VisibilityExcluded, record.CurrentSuggestion(it)
		h.Service.inbox.Release()
		if !open || !excluded || sug == nil || sug.Kind != record.SuggestReply || len(m.asked()) != 0 {
			t.Fatalf("visibility fail-closed breached: open=%v excluded=%v sug=%+v asks=%d", open, excluded, sug, len(m.asked()))
		}
	})

	t.Run("visibility config error fails closed and retries next pass", func(t *testing.T) {
		h, lark, m, it, at := ownerHub(t, `{"state":"replied","reason":"已答复"}`)
		h.Service.inbox.Hold()
		attachReplyDraft(it, "twin")
		h.Service.inbox.Release()

		lark.things = []connector.InboxThing{replied(at, "下午三点给你", "2")}
		collectAndAdmit(h)

		h.in.mu.Lock()
		h.in.configErr = errors.New("config unavailable")
		h.in.mu.Unlock()
		h.settleAndWait()

		h.Service.inbox.Hold()
		open, sug := it.Open(), record.CurrentSuggestion(it)
		h.Service.inbox.Release()
		if !open || sug == nil || sug.Kind != record.SuggestReply || len(m.asked()) != 0 {
			t.Fatalf("configErr did not fail closed: open=%v sug=%+v asks=%d", open, sug, len(m.asked()))
		}

		h.in.mu.Lock()
		h.in.configErr = nil
		h.in.mu.Unlock()
		h.settleAndWait()

		h.Service.inbox.Hold()
		open, doneBy, sug := it.Open(), it.DoneBy, record.CurrentSuggestion(it)
		h.Service.inbox.Release()
		if open || doneBy != "replied" || sug != nil || len(m.asked()) != 1 {
			t.Fatalf("retry after config recovery failed: open=%v doneBy=%q sug=%+v asks=%d", open, doneBy, sug, len(m.asked()))
		}
	})

	t.Run("save failure rolls back reply draft replacement and retries next pass", func(t *testing.T) {
		h, lark, m, it, at := ownerHub(t, `{"state":"committed","reason":"答应明天","todo":"明天把初稿发给 Alice"}`)
		h.Service.inbox.Hold()
		attachReplyDraft(it, "twin")
		h.Service.inbox.Release()

		lark.things = []connector.InboxThing{replied(at, "明天发你", "2")}
		collectAndAdmit(h)

		inboxWriteFails(h.st, true)
		h.settleAndWait()

		h.Service.inbox.Hold()
		open, sug := it.Open(), record.CurrentSuggestion(it)
		h.Service.inbox.Release()
		if !open || sug == nil || sug.Kind != record.SuggestReply || sug.Version != 2 {
			t.Fatalf("failed save did not roll back draft: open=%v sug=%+v", open, sug)
		}

		inboxWriteFails(h.st, false)
		h.settleAndWait()

		h.Service.inbox.Hold()
		open, sug = it.Open(), record.CurrentSuggestion(it)
		h.Service.inbox.Release()
		if !open || sug == nil || sug.Kind != SuggestTodo || sug.Version != 3 || len(m.asked()) != 2 {
			t.Fatalf("retry after save recovery failed: open=%v sug=%+v asks=%d", open, sug, len(m.asked()))
		}
	})

	now := time.Now().UTC()
	for _, tc := range []struct {
		name  string
		setup func(*record.InboxItem)
	}{
		{"HandlingLooking", func(it *record.InboxItem) { attachReplyDraft(it, "twin"); it.Handling.State = record.HandlingLooking }},
		{"HandlingAgent", func(it *record.InboxItem) { attachReplyDraft(it, "twin"); it.Handling.State = record.HandlingAgent }},
		{"HandlingWaiting", func(it *record.InboxItem) { attachReplyDraft(it, "twin"); it.Handling.State = record.HandlingWaiting }},
		{"Wake", func(it *record.InboxItem) { attachReplyDraft(it, "twin"); it.Agent.Wake = true }},
		{"DeferredAt", func(it *record.InboxItem) { attachReplyDraft(it, "twin"); it.Agent.DeferredAt = &now }},
		{"WakeSlot", func(it *record.InboxItem) { attachReplyDraft(it, "twin"); it.Agent.WakeSlot = true }},
		{"savingRetry", func(it *record.InboxItem) { attachReplyDraft(it, "twin"); it.Agent.HoldForRetry() }},
	} {
		t.Run("active conversationHandles "+tc.name+" blocks reaction judgment", func(t *testing.T) {
			h, lark, m, it, at := ownerHub(t, `{"state":"replied","reason":"已确认"}`)
			holdHandPass(t, h)
			h.Service.inbox.Hold()
			tc.setup(it)
			h.Service.inbox.Release()

			lark.things = []connector.InboxThing{reacted(at, "OK")}
			collectAndAdmit(h)
			h.settleAndWait()

			h.Service.inbox.Hold()
			open, sug := it.Open(), record.CurrentSuggestion(it)
			h.Service.inbox.Release()
			if !open || sug == nil || sug.Kind != record.SuggestReply || len(m.asked()) != 0 {
				t.Fatalf("conversationHandles %s breached: open=%v sug=%+v asks=%d", tc.name, open, sug, len(m.asked()))
			}
		})
	}
}
