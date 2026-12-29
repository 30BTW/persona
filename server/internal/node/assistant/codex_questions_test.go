package assistant

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestMainCodexQuestion(t *testing.T) {
	const call = `{"type":"response_item","payload":{"type":"function_call","name":"request_user_input_async","call_id":"shape","arguments":"{\"questions\":[{\"title\":\"Which shape?\",\"options\":[\"Circle\",\"Square\",\"Star\",\"Triangle\"]}]}"}}`
	const item = `{"timestamp":"2026-01-01T10:00:00Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","delivery":"async","id":"shape","questions":[{"title":"Which shape?","options":["Circle","Square","Star","Triangle"]}],"content":[{"type":"Text","text":"Which shape?\n- Circle\n- Square\n- Star\n- Triangle"}]}}}`
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	var asks transcript.CodexAsks
	asks.Feed([]byte(call))
	if len(asks.Open()) != 0 {
		t.Fatal("a tool attempt alone opened a card")
	}
	line := []byte(strings.Replace(item, "2026-01-01T10:00:00Z", stamp, 1))
	asks.Feed(line)
	asks.Feed(line)
	asks.Feed([]byte(`{"type":"response_item","payload":{"type":"function_call_output","call_id":"shape","output":"{\"accepted\":true}"}}`))
	asks.Feed([]byte(`{"type":"event_msg","payload":{"type":"task_complete"}}`))
	if len(asks.Open()) != 1 {
		t.Fatalf("open calls = %d", len(asks.Open()))
	}
	ask := asks.Open()[0]
	now := ask.At.Add(time.Minute)
	card, ok := MainCodexQuestion(ask, "main", "", now)
	if !ok || !card.IsNativeCodexQuestion() || !card.CanQueueAnswer || !card.CanAnswerWorking || card.SessionID != "main" ||
		len(card.Questions) != 1 || len(card.Questions[0].Options) != 4 || card.Questions[0].Options[2].Label != "Star" {
		t.Fatalf("wrong main chat card: %+v", card)
	}
	list, skip, _, key, _ := codexask.Publishable([]proto.Interaction{card}, map[string]bool{card.ID: true}, nil, now, nil, &codexask.HoldBook{}, "clq_")
	if len(list) != 1 || len(skip) != 1 || string(skip[0]) != card.ID || key == "" {
		t.Fatal("native card was lost during publication")
	}
	if _, ok := MainCodexQuestion(ask, "main", "", card.ExpiresAt); ok {
		t.Fatal("expired question returned")
	}
	read := func(visit func(*transcript.CodexAsks)) bool { visit(&asks); return true }
	sent := 0
	send := func(_ context.Context, msg string) error {
		sent++
		if !strings.Contains(msg, `request_user_input_async`) {
			t.Fatal("missing question envelope")
		}
		asks.Feed([]byte(`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"text":` + strconv.Quote(msg) + `}]}}}`))
		return nil
	}
	r := proto.Resolution{Answers: map[string]string{"Which shape?": "Star"}}
	if err := DeliverMainCodexReply(t.Context(), card, r, time.Second, read, send); err != nil {
		t.Fatal(err)
	}
	if err := DeliverMainCodexReply(t.Context(), card, r, time.Second, read, send); err == nil || sent != 1 || len(asks.Open()) != 0 {
		t.Fatal("answered card delivered twice")
	}
	facts := asks.Facts()
	if len(facts) != 1 || facts[0].Answer == nil || *facts[0].Answer != "Star" || facts[0].Index != 0 || facts[0].CallID != "shape" {
		t.Fatalf("missing native answer receipt: %+v", facts)
	}
}

func TestMainCodexQuestionKeepsBlockingAndTextPaths(t *testing.T) {
	var asks transcript.CodexAsks
	asks.Feed([]byte(`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"text","delivery":"async","content":[{"text":"- Circle\n- Star"}]}}}`))
	asks.Feed([]byte(`{"timestamp":"2026-01-01T10:00:00Z","type":"response_item","payload":{"type":"function_call","name":"request_user_input","call_id":"sync","arguments":"{\"questions\":[{\"question\":\"Which shape?\"}]}"}}`))
	if len(asks.Open()) != 1 {
		t.Fatalf("open calls = %d", len(asks.Open()))
	}
	ask := asks.Open()[0]
	if _, ok := MainCodexQuestion(ask, "main", "", ask.At); ok || ask.CallID != "sync" {
		t.Fatal("text or blocking request created an async card")
	}
}

func TestMainCodexQuestionStaleAndUnconfirmed(t *testing.T) {
	var asks transcript.CodexAsks
	now := time.Now().UTC()
	asks.Feed([]byte(`{"timestamp":"` + now.Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","delivery":"async","id":"pick","questions":[{"title":"Shape?"},{"title":"Color?"}]}}}`))
	card, ok := MainCodexQuestion(asks.Open()[0], "main", "", now)
	if !ok {
		t.Fatal("missing card")
	}
	read := func(visit func(*transcript.CodexAsks)) bool { visit(&asks); return true }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	send := func(_ context.Context, msg string) error {
		cancel() // app-server accepted the input, but no matching UserMessage arrived
		return nil
	}
	r := proto.Resolution{Answers: map[string]string{"Shape?": "Circle"}}
	var re *rpc.Error
	if err := DeliverMainCodexReply(ctx, card, r, time.Second, read, send); !errors.As(err, &re) || re.Code != proto.AnswerUnconfirmed {
		t.Fatalf("submission without a receipt: %v", err)
	}
	msg := transcript.CodexReplyMessage([]transcript.CodexReply{{QuestionItemID: transcript.QuestionItemID("pick", 0), Question: "Shape?", Answer: "Circle"}})
	asks.Feed([]byte(`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"text":` + strconv.Quote(msg) + `}]}}}`))
	stale := func(context.Context, string) error { t.Fatal("sent a stale reply"); return nil }
	if err := DeliverMainCodexReply(t.Context(), card, r, time.Second, read, stale); !errors.As(err, &re) || re.Code != proto.CodexAnswerGone {
		t.Fatalf("old selection survived a partial answer: %v", err)
	}
	remaining, ok := MainCodexQuestion(asks.Open()[0], "main", "", now)
	if !ok || remaining.ID == card.ID || len(remaining.NativeQuestionIndices) != 1 || remaining.NativeQuestionIndices[0] != 1 {
		t.Fatal("remaining question lost its original index")
	}
	asks.Feed([]byte(`{"type":"event_msg","payload":{"type":"turn_aborted"}}`))
	if len(asks.Open()) != 0 {
		t.Fatal("aborted question still open")
	}
}
