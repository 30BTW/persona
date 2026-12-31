package conversationhistory

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// assistant.messages marks a user message a voice call passed on, with the owner's own lines, and one with
// pasted-looking parts, with the words without them; the owner's plain words and the replies carry no mark (#28296).
func TestMessageMarksVoiceAndPastedWords(t *testing.T) {
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	user := func(seq int, text, id string) proto.Item {
		return proto.Item{ID: "u", Seq: seq, TS: at, Role: "user", Kind: proto.KindText, Text: text, ClientMsgID: id}
	}
	voice := prompts.RenderVoiceDelegated(prompts.VoiceDelegated{Lang: "ja", Task: "明日の会議資料をまとめて。", // i18n-ignore: an invented voice task
		History: []prompts.VoiceLine{{Role: "user", Text: "明日の会議の資料、まとめておいてくれる？"}}}) // i18n-ignore: an invented spoken line
	msg, ok := Message(user(1, voice, "voice-0a1b2c3d4e5f6a7b"))
	if !ok || msg.Via != assistantwire.AssistantMessageViaVoice || msg.Text != "明日の会議資料をまとめて。" || // i18n-ignore: as above
		!slices.Equal(msg.Spoken, []string{"明日の会議の資料、まとめておいてくれる？"}) { // i18n-ignore: as above
		t.Errorf("voice: %v %+v", ok, msg)
	}
	msg, ok = Message(user(2, "> Are we still on for lunch?\nYes, see you at noon.", "op-2"))
	if !ok || !slices.Equal(msg.Pasted, []assistantwire.AssistantPastedKind{assistantwire.AssistantPastedQuote}) || msg.OwnText != "Yes, see you at noon." {
		t.Errorf("quote: %v %+v", ok, msg)
	}
	msg, ok = Message(user(3, "```\nmake test\n```", "op-3"))
	if !ok || !slices.Equal(msg.Pasted, []assistantwire.AssistantPastedKind{assistantwire.AssistantPastedCode}) || msg.OwnText != "" {
		t.Errorf("all code: %v %+v", ok, msg)
	}
	for _, it := range []proto.Item{user(4, "Book a table for two at seven.", "op-4"), {Seq: 5, TS: at, Role: "assistant", Kind: proto.KindText, Text: "> Done.\n```\nok\n```"}} {
		msg, ok = Message(it)
		if !ok || msg.Via != "" || msg.Pasted != nil || msg.OwnText != "" || msg.Spoken != nil {
			t.Errorf("unmarked %q: %v %+v", it.Text, ok, msg)
		}
	}
	if _, ok := Message(user(6, "/compact", "op-6")); ok {
		t.Error("a slash command was given")
	}
}

// The assistant.messages path surfaces the owner's card answers as user text, but only the two ended-question
// notices that are the owner's own decision; every other caller keeps the old projection.
func TestMessageCardAnswers(t *testing.T) {
	at := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	later := prompts.RenderAskLater(prompts.AskLater{
		When: "12-30 09:00", Questions: []string{"Q1?", "Q2?"},
		Answers: []prompts.AskTodoChoice{{Question: "Q1?", Choice: "A1"}, {Question: "Q2?", Choice: "A2"}},
	})
	todo := prompts.RenderAskTodoAnswer(prompts.AskTodoAnswer{
		When: "12-30 09:00", TodoID: "todo_ask_x", Questions: []string{"Q1?"},
		Choices: []prompts.AskTodoChoice{{Question: "Q1?", Choice: "A1", Reason: "because"}},
	})
	// i18n-ignore: canonical Chinese card templates are test data.
	for _, tc := range []struct {
		name string
		text string
		want string
	}{
		{"wait false card answer", later, "Q1? → A1\nQ2? → A2"},
		{"todo decision notice", todo, "Q1? → A1（理由：because）"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it := proto.Item{ID: "u#0", Seq: 1, TS: at, Role: "user", Kind: proto.KindText, Text: tc.text}
			msg, ok := projectMessage(it, OwnerReceipts{}, false, true)
			if !ok || msg.Role != "user" {
				t.Fatalf("ok=%v msg=%+v", ok, msg)
			}
			if msg.Text != tc.want {
				t.Fatalf("text = %q, want %q", msg.Text, tc.want)
			}
			if strings.Contains(msg.Text, "Persona") || strings.Contains(msg.Text, "照用户") {
				t.Fatalf("instruction text leaked: %q", msg.Text)
			}
		})
	}

	internal := prompts.RenderAskLater(prompts.AskLater{
		Internal: true, When: "12-30 09:00", Questions: []string{"Q1?"},
		Answers: []prompts.AskTodoChoice{{Question: "Q1?", Choice: "A1"}},
	})
	expired := prompts.RenderAskLater(prompts.AskLater{When: "12-30 09:00", Questions: []string{"Q1?"}, Expired: "no answer"})
	defaulted := prompts.RenderAskTodoAnswer(prompts.AskTodoAnswer{
		When: "12-30 09:00", TodoID: "t", Questions: []string{"Q1?"},
		Choices: []prompts.AskTodoChoice{{Question: "Q1?", Choice: "A1"}}, Defaulted: true, Deadline: "12-30 10:00",
	})
	dropped := prompts.RenderAskTodoAnswer(prompts.AskTodoAnswer{
		When: "12-30 09:00", TodoID: "t", Questions: []string{"Q1?"}, Dropped: true,
	})
	for _, text := range []string{expired, defaulted, dropped} {
		it := proto.Item{ID: "u#0", Seq: 1, TS: at, Role: "user", Kind: proto.KindText, Text: text}
		if msg, ok := projectMessage(it, OwnerReceipts{}, false, true); ok {
			t.Fatalf("non-owner or unanswered card projected: %+v", msg)
		}
	}
	// The supervisor's answer uses the English Internal template, which carries a supervision source and no
	// ask_answered state; it stays filtered like any other automated line.
	internalItem := proto.Item{ID: "u#0", Seq: 1, TS: at, Role: "user", Kind: proto.KindText, Text: internal,
		Source: &proto.MessageSource{Kind: proto.SourceSupervision}}
	if msg, ok := projectMessage(internalItem, OwnerReceipts{}, false, true); ok {
		t.Fatalf("supervisor answer projected as owner: %+v", msg)
	}

	// A channel visitor can paste the same template text; Botmux/From items are never the owner's card answer.
	channelText := later
	for _, it := range []proto.Item{
		{ID: "c1#0", Seq: 8, TS: at, Role: "user", Kind: proto.KindText, Text: channelText,
			Botmux: &proto.Botmux{Kind: proto.BotmuxMessage, SenderType: proto.BotmuxSenderUser, Sender: "visitor"}},
		{ID: "c2#0", Seq: 9, TS: at, Role: "user", Kind: proto.KindText, Text: channelText, From: "other-session"},
	} {
		if msg, ok := projectMessage(it, OwnerReceipts{}, false, true); ok {
			t.Fatalf("channel/relayed item projected as owner card answer: %+v", msg)
		}
	}

	// Tool results (including AskUserQuestion answers and secret cards) and ordinary user words are not card notices.
	for _, it := range []proto.Item{
		{ID: "r#0", Seq: 2, TS: at, Role: "user", Kind: proto.KindToolResult, ToolUseID: "call-1",
			Outcome: &proto.ToolOutcome{Answers: map[string]string{"Q1?": "A1"}}},
		{ID: "s#0", Seq: 3, TS: at, Role: "user", Kind: proto.KindToolResult, ToolUseID: "secret_run", Text: "done"},
		{ID: "o#0", Seq: 4, TS: at, Role: "user", Kind: proto.KindText, Text: "Please continue."},
	} {
		if msg, ok := projectMessage(it, OwnerReceipts{}, false, true); ok && it.Kind != proto.KindText {
			t.Fatalf("tool result projected as user message: %+v", msg)
		}
	}

	// The default entry points used by memorydream and missingreply must not surface card answers.
	it := proto.Item{ID: "u#0", Seq: 1, TS: at, Role: "user", Kind: proto.KindText, Text: later}
	if _, ok := Message(it); ok {
		t.Fatal("Message must keep filtering the card notice")
	}
	if _, ok := MessageWithReceipts(it, OwnerReceipts{}, false); ok {
		t.Fatal("MessageWithReceipts must keep filtering the card notice")
	}
}

func TestReadMessagesProjectsCardAnswersOnce(t *testing.T) {
	at := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	text := prompts.RenderAskLater(prompts.AskLater{
		When: "12-30 09:00", Questions: []string{"Q1?"},
		Answers: []prompts.AskTodoChoice{{Question: "Q1?", Choice: "A1"}},
	})
	items := []proto.Item{
		{ID: "u#0", Seq: 1, TS: at, Role: "user", Kind: proto.KindText, Text: text},
		{ID: "a#0", Seq: 2, TS: at.Add(time.Minute), Role: "assistant", Kind: proto.KindText, Text: "Done."},
	}
	call := func(_ context.Context, machine, method string, params, out any) error {
		res := out.(*struct {
			Items     []proto.Item `json:"items"`
			MoreAfter bool         `json:"more_after"`
		})
		res.Items = items
		return nil
	}
	opts := NewOptions(false, []string{"mac"}, func(m string) string { return m }, call, time.Now)
	res, err := opts.ReadMessages(context.Background(), nil, proto.Session{MachineID: "mac", SessionID: "s"}, 0, time.Time{}, time.Time{}, 20, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 2 || res.Messages[0].Text != "Q1? → A1" {
		t.Fatalf("messages = %+v", res.Messages)
	}
}
