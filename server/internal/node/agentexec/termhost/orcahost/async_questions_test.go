package orcahost

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
)

func asyncChat(t *testing.T) (*orcaisotest.Chats, *orcarttest.Journal) {
	t.Helper()
	o := onlyInOrca(t)
	j := orcarttest.NewJournal("epoch")
	j.Work(true)
	j.Write("start", said("user", "Plan a trip."))
	o.Fake.Handle("agentSession.history", func(p body) any { return j.History(p) })
	asyncChatState(o, "waiting", "waiting")
	return o, j
}

func asyncChatState(o *orcaisotest.Chats, state, main string) {
	row := body{"paneKey": "structured-agent-session-" + orcaisotest.CodexID + ":bb", "agentType": "codex", "state": state, "mainAgent": body{"state": main}, "updatedAt": 1793850001000}
	o.Fake.SetWorktrees(body{"worktreeId": "repo::/w/app", "hostId": "local", "agents": []any{row}})
}

func asyncMessage(title string) body {
	return body{"kind": "message", "role": "assistant", "blocks": []any{
		body{"type": "text", "text": title + "\n- Bus\n- Train"},
		body{"type": "tool-call", "callId": "call-trip", "name": "request_user_input_async", "input": body{"questions": []any{body{"title": title, "options": []string{"Bus", "Train"}}}}},
	}}
}

func TestOrcaAsyncQuestionWhileWorking(t *testing.T) {
	o, j := asyncChat(t)
	j.Write("choice", asyncMessage("How to travel?"))
	j.Write("later", called("weather", "shell", `{"command":"date"}`, "running"))
	h := runCards(t, o)
	ix := h.card(1)
	if ix.SessionID != "persona-of-"+orcaisotest.CodexID || ix.Kind != proto.IxQuestion || ix.TerminalOnly || ix.AnswerIn != "" || !strings.HasPrefix(ix.ID, "orcaitem_") || len(ix.Questions) != 1 {
		t.Fatalf("expected an answerable owner question, got %+v", ix)
	}
	q := ix.Questions[0]
	if q.Question != "How to travel?" || q.MultiSelect || len(q.Options) != 2 || q.Options[0].Label != "Bus" || q.Options[1].Label != "Train" {
		t.Fatalf("wrong choices: %+v", q)
	}
	h.end(1, proto.Resolution{Answers: map[string]string{q.Question: "Train"}}, nil)
	h.eventually("quoted reply", func() bool { return o.Fake.Count("agentSession.send") > 0 })
	polls := o.Fake.Count("worktree.ps")
	h.eventually("three more refreshes", func() bool { return o.Fake.Count("worktree.ps") >= polls+3 })
	sent := o.Fake.Params("agentSession.send")
	if len(sent) != 1 || sent[0]["envelope"].(body)["sessionId"] != orcaisotest.CodexID || sent[0]["delivery"] != nil ||
		sent[0]["body"].(body)["blocks"].([]any)[0].(body)["text"] != "> How to travel?\n\nTrain" || h.answers() != 0 || o.Fake.Count("agentSession.cancel") != 0 || len(h.asked()) != 1 || len(o.Fake.Invalid()) > 0 {
		t.Fatalf("sends %+v, requests %d, cards %d, invalid %v", sent, h.answers(), len(h.asked()), o.Fake.Invalid())
	}
}

func TestOrcaAsyncQuestionLifecycle(t *testing.T) {
	o, j := asyncChat(t)
	j.Short(2)
	j.Write("choice", asyncMessage("How to travel?"))
	j.WriteAs("worker", "child", asyncMessage("Another question?"))
	j.Write("tool", called("c2", "shell", `{"command":"date"}`, "completed"))
	j.Write("reply", said("assistant", "Still checking."))
	h := runCards(t, o)
	ix := h.card(1)
	if ix.Questions[0].Question != "How to travel?" {
		t.Fatalf("wrong question: %+v", ix)
	}
	j.Work(false)
	j.Write("choice", asyncMessage("How to travel?"))
	j.Write("end", said("assistant", "I can wait."))
	polls := o.Fake.Count("worktree.ps")
	h.eventually("three refreshes at rest", func() bool { return o.Fake.Count("worktree.ps") >= polls+3 })
	if len(h.asked()) != 1 || h.takenBack(ix.ID) {
		t.Fatal("same question replaced after a row revision")
	}
	j.Write("choice", asyncMessage("Which route?"))
	next := h.card(2)
	h.eventually("old card withdrawn", func() bool { return h.takenBack(ix.ID) })
	if next.ID == ix.ID || next.Questions[0].Question != "Which route?" {
		t.Fatalf("changed choices: %+v", next)
	}
	j.Write("native", said("user", "> Which route?\n\nCoast"))
	h.eventually("answered in Orca", func() bool { return h.takenBack(next.ID) })
	j.Write("new", asyncMessage("Which route?"))
	last := h.card(3)
	asyncChatState(o, "working", "working")
	h.eventually("dismissed in Orca", func() bool { return h.takenBack(last.ID) })
	if o.Fake.Count("agentSession.send") != 0 || h.answers() != 0 {
		t.Fatal("withdrawal sent a reply")
	}
}

func TestOrcaAsyncQuestionSeveralAnswers(t *testing.T) {
	o, j := asyncChat(t)
	j.Write("questions", body{"kind": "message", "role": "assistant", "blocks": []any{
		body{"type": "tool-call", "name": codexAsyncQuestion, "callId": "multi", "input": body{"questions": []any{
			body{"title": "Which\r\nroute?", "options": []string{"Scenic", "Fast"}},
			body{"title": "Any stops?"},
		}}},
	}})
	h := runCards(t, o)
	ix := h.card(1)
	if len(ix.Questions) != 2 || ix.Questions[1].Options == nil || len(ix.Questions[1].Options) != 0 {
		t.Fatalf("expected a free answer: %+v", ix)
	}
	h.end(1, proto.Resolution{Answers: map[string]string{"Any stops?": "Museum, then lunch", "Which\r\nroute?": "Scenic"}}, nil)
	h.eventually("both answers", func() bool { return o.Fake.Count("agentSession.send") > 0 })
	send := o.Fake.Params("agentSession.send")[0]
	if got := send["body"].(body)["blocks"].([]any)[0].(body)["text"]; got != "> Which route?\n\nScenic\n\n> Any stops?\n\nMuseum, then lunch" {
		t.Fatalf("reply: %q", got)
	}
}

func TestOrcaAsyncQuestionNeedsLiveEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, state, main string
		write             func(*orcarttest.Journal)
	}{
		{"prose", "waiting", "waiting", func(j *orcarttest.Journal) { j.Write("choice", said("assistant", "Which route?\n- Scenic\n- Fast")) }},
		{"child only", "waiting", "working", nil},
		{"dismissed", "working", "working", nil},
		{"answered", "waiting", "waiting", func(j *orcarttest.Journal) { j.Write("answer", said("user", "Try another route.")) }},
		{"interrupted", "waiting", "waiting", func(j *orcarttest.Journal) { j.Write("end", said("system", orcaInterrupted)) }},
		{"invalid latest call", "waiting", "waiting", func(j *orcarttest.Journal) { j.Write("incomplete", asyncMessage("")) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, j := asyncChat(t)
			j.Write("choice", asyncMessage("Which route?"))
			if tc.write != nil {
				tc.write(j)
			}
			asyncChatState(o, tc.state, tc.main)
			h := runCards(t, o)
			h.eventually("three refreshes", func() bool { return o.Fake.Count("worktree.ps") >= 3 })
			if len(h.asked()) != 0 {
				t.Fatalf("unexpected card: %+v", h.asked())
			}
		})
	}
}

func TestOrcaAsyncQuestionCannotReplaceBlockingRequest(t *testing.T) {
	o, j := asyncChat(t)
	j.Write("choice", asyncMessage("Which route?"))
	o.Set("waiting", twoQuestions)
	asyncChatState(o, "waiting", "waiting")
	h := runCards(t, o)
	if ix := h.card(1); !ix.AnsweredElsewhere() || ix.AnswerIn != proto.AnswerAppOrca {
		t.Fatalf("blocking request: %+v", ix)
	}
}

func TestOrcaAsyncQuestionSendFailure(t *testing.T) {
	for _, code := range []string{"agent_session_refused", "agent_session_operation_unknown"} {
		t.Run(code, func(t *testing.T) {
			o, j := asyncChat(t)
			j.Write("choice", asyncMessage("How to travel?"))
			o.Fake.Handle("agentSession.send", func(body) any { return orcarttest.Fail{Code: code} })
			h := runCards(t, o)
			ix := h.card(1)
			h.end(1, proto.Resolution{Answers: map[string]string{"How to travel?": "Train"}}, nil)
			retry := h.card(2)
			q := retry.Questions[0].Question
			if ix.ID == retry.ID || q == "How to travel?" || !strings.HasSuffix(q, "How to travel?") || o.Fake.Count("agentSession.send") != 1 {
				t.Fatalf("missing warning or automatic resend: %+v", retry)
			}
			h.end(2, proto.Resolution{Answers: map[string]string{q: "Another way"}}, nil)
			h.eventually("explicit retry", func() bool { return o.Fake.Count("agentSession.send") == 2 })
			send := o.Fake.Params("agentSession.send")[1]
			if got := send["body"].(body)["blocks"].([]any)[0].(body)["text"]; got != "> How to travel?\n\nAnother way" {
				t.Fatalf("reply included warning: %q", got)
			}
		})
	}
}

// Change the source after the card was built, without letting the poller see
// the change. The reply path must fence the write on its own.
func TestOrcaAsyncQuestionRechecksBeforeSending(t *testing.T) {
	for _, reason := range []string{"dismissed", "answered", "replaced", "rewound", "queued", "blocking", "retired", "handed back", "assistant", "partial"} {
		t.Run(reason, func(t *testing.T) {
			const id = orcaisotest.CodexID
			o, j := asyncChat(t)
			j.Write("choice", asyncMessage("Which route?"))
			b := NewBridge(&orcart.Client{MetaPath: o.Fake.MetaPath}, nil, chatsLocal{}, t.Logf)
			p, err := (&chatJournal{c: b.c, orca: id}).asyncQuestion(t.Context())
			if err != nil || len(p.questions) != 1 {
				t.Fatalf("missing question: %v", err)
			}
			mine := &orcaAsk{orca: id, byReply: true}
			b.asks[p.key], b.orcaOf["session"] = mine, id
			ix := p.replyCard("session", "")
			ix.ID = mine.cardID(p.key)
			res := proto.Resolution{Answers: map[string]string{"Which route?": "Train"}}
			switch reason {
			case "dismissed":
				asyncChatState(o, "working", "working")
			case "answered":
				j.Write("answer", said("user", "Go ahead"))
			case "replaced":
				j.Write("choice", asyncMessage("Where next?"))
			case "rewound":
				j.Rewind("choice", "new-epoch")
				j.Write("choice", asyncMessage("Which route?"))
			case "queued":
				o.Fake.Handle("agentSession.history", func(params body) any {
					reply := j.History(params)
					reply["page"].(body)["queuedMessages"] = []any{body{"messageId": "waiting", "body": said("user", "> Which route?\n\nBus")}}
					return reply
				})
			case "blocking":
				o.Set("waiting", aBashRequest)
				asyncChatState(o, "waiting", "waiting")
			case "retired":
				delete(b.asks, p.key)
			case "handed back":
				res.Dismiss = true
			case "assistant":
				res.AnsweredBy = proto.AnsweredByAssistant
			case "partial":
				res.Answers = nil
			}
			b.replyToQuestion(t.Context(), mine, p, ix, res)
			if o.Fake.Count("agentSession.send")+o.Fake.Count("agentSession.cancel")+o.Fake.Count("agentSession.respondToQuestion") != 0 {
				t.Fatal("stale or invalid answer reached Orca")
			}
		})
	}
}
