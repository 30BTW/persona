//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A refused recorded answer stays visible and answerable in Story, then closes only after the recorded answer is sent (#25490).
func TestBlockedRoundStaysOpenUntilAnsweredAgain(t *testing.T) {
	s, f, todo, _, a := recordedDecisionFixture(t)
	ctx := context.Background()
	asked := ownAsk{todo: todo.ID, kind: assistantwire.OwnerAskKindDecision, round: a.AskedAt.Format(timeKeyLayout)}
	answer := func() error {
		return s.answerDecision(ctx, asked, assistantwire.TodoAskAnswer{Option: "Ryokan Hanami"}, &assistantwire.TodoAskAnswered{})
	}
	failSends(f, &rpc.Error{Code: "dialog_open", Message: "a dialog is open"})
	if err := answer(); !errors.As(err, new(recordedRefusal)) {
		t.Fatalf("answer: %v, want a recorded refusal", err)
	}
	row := listedTodos(t, s)[todo.ID]
	ask, _ := row["ask"].(map[string]any)
	view, _ := row["view"].(map[string]any)
	asks, _ := view["asks"].([]any)
	var listed map[string]any
	for _, x := range asks {
		if m, _ := x.(map[string]any); m["delivery"] == "blocked" {
			listed = m
		}
	}
	if ask["delivery"] != "blocked" || ask["chosen"] != "Ryokan Hanami" || listed["chosen"] != "Ryokan Hanami" || ask["default"] != "never" || ask["deadline"] != nil || listed["default_at"] != nil || view["section"] != string(assistantwire.TodoListSectionNeedsYou) {
		t.Fatalf("the blocked round is not listed open: ask %v, view %v", ask, view)
	}
	status, journeyBody := serveJSON(t, s, "GET", "/api/v1/todos/"+todo.ID+"/journey", "en", "")
	rawJourney, _ := json.Marshal(journeyBody)
	var journeyStory assistantwire.TodoJourney
	if err := json.Unmarshal(rawJourney, &journeyStory); err != nil || status != http.StatusOK || journeyStory.Story == nil || !journeyStory.Story.PendingDecisionKnown || journeyStory.Story.PendingDecision == nil ||
		journeyStory.Story.PendingDecision.AskID != assistantwire.TodoAskID(askDecisionPrefix+a.AskedAt.Format(timeKeyLayout)) || journeyStory.Story.PendingDecision.Ask.Delivery != "blocked" || journeyStory.Story.NextAction.Action != assistantwire.TodoJourneyActionAnswerDecision {
		t.Fatalf("blocked Story decision = status %d, story %v, %v", status, journeyStory.Story, err)
	}
	pending, _ := s.pendingDecisionEntries(ctx, false)
	r := *askOf(s, todo.ID)
	r.Deadline = r.AskedAt
	if len(s.awaitingAcceptance(ctx)) != 0 || len(s.acceptanceRounds(ctx, true)) != 0 || len(pending) != 0 || r.DeadlineDue(r.AskedAt.Add(time.Hour)) {
		t.Fatalf("taken up again: board %d, sweeps %d, batch %d", len(s.awaitingAcceptance(ctx)), len(s.acceptanceRounds(ctx, true)), len(pending))
	}
	failSends(f, nil)
	sends := len(sentToAgent(f))
	if err := answer(); err != nil || len(sentToAgent(f)) != sends+1 {
		t.Fatalf("answered again: %v, %d sends", err, len(sentToAgent(f))-sends)
	}
	if got := askOf(s, todo.ID).Answer; got == nil || got.Delivery == decisionAnswerBlocked || listedAsk(t, s, todo.ID) != nil {
		t.Fatalf("still open after the resend: %+v", got)
	}
	s.waitWorkEvents()
}

// A blocked round accepts only its recorded answer or a supervisor handoff; every other answer is 409 answer_recorded (#25534).
func TestBlockedRoundTakesOnlyItsAnswerOrGoesToTheSupervisor(t *testing.T) {
	s, f, todo, _, a := recordedDecisionFixture(t)
	failSends(f, &rpc.Error{Code: "dialog_open", Message: "a dialog is open"})
	round := a.AskedAt.Format(timeKeyLayout)
	if err := s.answerDecision(context.Background(), ownAsk{todo: todo.ID, kind: assistantwire.OwnerAskKindDecision, round: round},
		assistantwire.TodoAskAnswer{Option: "Ryokan Hanami"}, &assistantwire.TodoAskAnswered{}); !errors.As(err, new(recordedRefusal)) {
		t.Fatalf("answer: %v, want a recorded refusal", err)
	}
	ask, asked := askDecisionPrefix+round, `"asked_at":"`+round+`"`
	for _, w := range []struct{ path, body, code string }{
		{"/api/v1/todos/" + todo.ID + "/asks/" + url.PathEscape(ask) + "/answer", `{"option":"Kaede"}`, "answer_recorded"},
		{"/api/v1/todos/" + todo.ID + "/asks/" + url.PathEscape(ask) + "/answer", `{"response":"decide_yourself"}`, "answer_recorded"},
		{"/api/v1/todos/" + todo.ID + "/accept", `{"option":"Kaede",` + asked + `}`, "answer_recorded"},
		{"/api/v1/assistant/conversations/conv1/route", `{"todo_id":"` + todo.ID + `","text":"Kaede",` + asked + `}`, "answer_recorded"},
		{"/api/v1/assistant/conversations/conv1/route", `{"todo_id":"` + todo.ID + `","text":"Ryokan Hanami",` + asked + `}`, "dialog_open"},
	} {
		status, body := serveJSON(t, s, "POST", w.path, "en", w.body)
		if msg, _ := body["error"].(string); status != http.StatusConflict || body["code"] != w.code ||
			w.code == "answer_recorded" && !strings.Contains(msg, "Ryokan Hanami") {
			t.Fatalf("%s %s: %d %v, want 409 %s", w.path, w.body, status, body, w.code)
		}
	}
	sends := len(sentToAgent(f))
	answer := func(body string) map[string]any {
		rec := answerTodoAsk(s, todo.ID, ask, body)
		var out map[string]any
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body)
		}
		return out
	}
	if out := answer(`{"outcome":"later"}`); out["outcome"] != "later" || askOf(s, todo.ID).Answer.Delivery != decisionAnswerBlocked {
		t.Fatalf("later: %v", out)
	}
	if out := answer(`{"outcome":"decline"}`); out["delivered"] != "none" || askOf(s, todo.ID).Answer.Delivery != decisionAnswerNone ||
		listedAsk(t, s, todo.ID) != nil {
		t.Fatalf("Don't handle: %v, receipt %+v", out, askOf(s, todo.ID).Answer)
	}
	key := "undelivered|" + a.AskedAt.UTC().Format(time.RFC3339Nano)
	s.supervise.dedupMu.Lock()
	s.supervise.mu.Lock()
	g, pending := s.supervise.pending[decisionHandbackSlot(todo.ID, key)]
	told := s.supervise.sent[decisionHandbackSlot(todo.ID, key)] == key
	s.supervise.mu.Unlock()
	s.supervise.dedupMu.Unlock()
	if (!pending || g.Key != key || !strings.Contains(g.Detail, "Ryokan Hanami")) && !told || len(sentToAgent(f)) != sends {
		t.Fatalf("supervisor not handed it: %+v (told %v), %d sends", g, told, len(sentToAgent(f))-sends)
	}
	s.waitWorkEvents()
}
