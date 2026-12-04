//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

func waitDelegate(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A question the assistant may answer is answered for the user, with why, and nothing is pushed: the apps see the card
// as delegating meanwhile, then answered by the assistant with its reason and answers.
func TestDelegateAnswersForTheUser(t *testing.T) {
	df := newDelegateFleet(t, func(DelegateParams) (DelegateResult, error) {
		return DelegateResult{Answer: true, Answers: map[string]string{"用哪个分支？": "feat/x"}, Reason: "任务就在 feat/x 上"}, nil
	})
	ix := delegateQuestion("ix_d1")
	res := answerOf(t, df.ask(ix))
	if res.Answers["用哪个分支？"] != "feat/x" || res.AnsweredBy != proto.AnsweredByAssistant || res.Reason != "任务就在 feat/x 上" {
		t.Fatalf("resolution %+v", res)
	}
	waitDelegate(t, "the resolved event", func() bool { return df.resolvedAs(ix.ID) != nil })
	if ev := df.resolvedAs(ix.ID); ev.AnsweredBy != "assistant" || ev.Reason != "任务就在 feat/x 上" || ev.Answers["用哪个分支？"] != "feat/x" {
		t.Fatalf("resolved event %+v", ev)
	}
	if shown := df.shownAs(ix.ID); len(shown) != 1 || !shown[0].Delegating {
		t.Fatalf("shown %+v", shown)
	}
	if df.pushedFor(ix.ID) != nil {
		t.Fatal("pushed a question the assistant answered")
	}
	if st, kept, _ := df.st.InteractionOutcome(context.Background(), ix.ID); st != "resolved" || kept == nil || kept.Reason == "" {
		t.Fatalf("history %q %+v", st, kept)
	}
	if got := df.delegateCalls(); got != 1 {
		t.Fatalf("delegated %d times", got)
	}
}

// A question the assistant leaves to the user is pushed then, with the context it filled in.
func TestDelegateLeavesItToTheUser(t *testing.T) {
	df := newDelegateFleet(t, func(DelegateParams) (DelegateResult, error) {
		return DelegateResult{Ask: &proto.Delegate{What: "修登录页崩溃", Recommend: "main", Reason: "要合并到主分支"}}, nil
	})
	ix := delegateQuestion("ix_d2")
	answered := df.ask(ix)
	waitDelegate(t, "the push", func() bool { return df.pushedFor(ix.ID) != nil })
	if p := df.pushedFor(ix.ID); p.Delegating || p.Delegate == nil || p.Delegate.Recommend != "main" {
		t.Fatalf("pushed %+v", p)
	}
	shown := df.shownAs(ix.ID)
	if len(shown) != 2 || !shown[0].Delegating || shown[1].Delegating || shown[1].Delegate == nil || shown[1].Delegate.What != "修登录页崩溃" {
		t.Fatalf("shown %+v", shown)
	}
	if list := df.s.pendingInteractions(); len(list) != 1 || list[0].Delegating || list[0].Delegate == nil {
		t.Fatalf("pending %+v", list)
	}
	if err := df.s.resolve(ix.ID, proto.Resolution{Answers: map[string]string{"用哪个分支？": "main"}}); err != nil {
		t.Fatal(err)
	}
	if res := answerOf(t, answered); res.AnsweredBy != "" || res.Answers["用哪个分支？"] != "main" {
		t.Fatalf("resolution %+v", res)
	}
}

// The assistant not deciding in time, or failing, leaves the question to the user as it came: it never waits on the
// assistant.
func TestDelegateTimesOut(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	df := newDelegateFleet(t, func(DelegateParams) (DelegateResult, error) {
		<-release
		return DelegateResult{}, nil
	})
	df.f.setHello(func(h *Hello) { h.Agents.Delegate.TimeoutSeconds = 1 })
	ix := delegateQuestion("ix_d3")
	df.ask(ix)
	time.Sleep(300 * time.Millisecond)
	if df.pushedFor(ix.ID) != nil {
		t.Fatal("pushed before the assistant had its time")
	}
	waitDelegate(t, "the push after the timeout", func() bool { return df.pushedFor(ix.ID) != nil })
	if list := df.s.pendingInteractions(); len(list) != 1 || list[0].Delegating || list[0].Delegate != nil {
		t.Fatalf("pending %+v", list)
	}

	failing := newDelegateFleet(t, func(DelegateParams) (DelegateResult, error) {
		return DelegateResult{}, context.DeadlineExceeded
	})
	failing.ask(delegateQuestion("ix_d3b"))
	waitDelegate(t, "the push after a failure", func() bool { return failing.pushedFor("ix_d3b") != nil })
}

// An answer the user gives while the assistant thinks wins: the assistant's comes too late and nothing is pushed.
func TestDelegateUserAnswersFirst(t *testing.T) {
	release := make(chan struct{})
	df := newDelegateFleet(t, func(DelegateParams) (DelegateResult, error) {
		<-release
		return DelegateResult{Answer: true, Answers: map[string]string{"用哪个分支？": "feat/x"}}, nil
	})
	ix := delegateQuestion("ix_d4")
	answered := df.ask(ix)
	waitDelegate(t, "the assistant asked", func() bool { return df.delegateCalls() == 1 })
	if err := df.s.resolve(ix.ID, proto.Resolution{Answers: map[string]string{"用哪个分支？": "main"}}); err != nil {
		t.Fatal(err)
	}
	if res := answerOf(t, answered); res.Answers["用哪个分支？"] != "main" || res.AnsweredBy != "" {
		t.Fatalf("resolution %+v", res)
	}
	close(release)
	time.Sleep(300 * time.Millisecond)
	if df.pushedFor(ix.ID) != nil {
		t.Fatal("pushed a question the user answered")
	}
}

// Permissions, plans, the assistant's own ask_user and forms are not the assistant's to answer: pushed at once, the
// assistant not asked. With agents.delegate off, or unset (the default), a question is pushed at once too.
func TestDelegateOnlyQuestions(t *testing.T) {
	df := newDelegateFleet(t, func(DelegateParams) (DelegateResult, error) { return DelegateResult{Answer: true}, nil })
	perm := proto.Interaction{ID: "ix_p", MachineID: "mac", SessionID: "s1", Kind: proto.IxPermission, OutwardWrite: true, ToolName: "Bash",
		CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Hour).UTC()}
	plan := proto.Interaction{ID: "ix_plan", MachineID: "mac", SessionID: "s1", Kind: proto.IxPlan, Plan: "1. 改",
		CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Hour).UTC()}
	own := delegateQuestion("ix_own")
	own.ToolName = "ask_user"
	own.ToolInput = json.RawMessage(`{"why_owner":"priority"}`)
	form := delegateQuestion("ix_form")
	form.Fields = []proto.Field{{Key: "pw", Label: "密码", Secret: true}}
	for _, ix := range []proto.Interaction{perm, plan, own, form} {
		df.ask(ix)
		waitDelegate(t, ix.ID+" pushed", func() bool { return df.pushedFor(ix.ID) != nil })
	}
	off := false
	df.f.setHello(func(h *Hello) { h.Agents.Delegate.Enabled = &off })
	df.ask(delegateQuestion("ix_off"))
	waitDelegate(t, "pushed with delegate off", func() bool { return df.pushedFor("ix_off") != nil })
	df.f.setHello(func(h *Hello) { h.Agents.Delegate.Enabled = nil })
	df.ask(delegateQuestion("ix_unset"))
	waitDelegate(t, "pushed with delegate unset", func() bool { return df.pushedFor("ix_unset") != nil })
	if got := df.delegateCalls(); got != 0 {
		t.Fatalf("delegated %d times", got)
	}
}

// An Orca item question stays with the owner. The assistant is not asked, and interaction_answer cannot
// resolve it: the local runtime refuses the owner comment, so a delivered answer would not land.
func TestOrcaOwnerItemStaysWithTheOwner(t *testing.T) {
	df := newDelegateFleet(t, func(DelegateParams) (DelegateResult, error) {
		return DelegateResult{Answer: true, Answers: map[string]string{"用哪个分支？": "main"}}, nil
	})
	ix := delegateQuestion("orcaitem_abc")
	if routable(ix) {
		t.Fatal("an Orca owner item is routable")
	}
	answered := df.ask(ix)
	waitDelegate(t, "pushed to the owner", func() bool { return df.pushedFor(ix.ID) != nil })
	if df.delegateCalls() != 0 {
		t.Fatalf("delegated %d times", df.delegateCalls())
	}
	ok, err := df.s.answerQuestion("mac", "s1", ix.ID, map[string]string{"用哪个分支？": "main"}, "because")
	if ok || err == nil || !strings.Contains(err.Error(), "only the owner can answer") {
		t.Fatalf("answerQuestion = %v, %v", ok, err)
	}
	select {
	case res := <-answered:
		t.Fatalf("resolved %+v", res)
	case <-time.After(200 * time.Millisecond):
	}
}

// "Change answer": the user's answer to a question the assistant answered goes to the agent as a message (with what the
// assistant had said), once; one the user answered themselves is refused.
func TestReanswer(t *testing.T) {
	df := newDelegateFleet(t, func(DelegateParams) (DelegateResult, error) {
		return DelegateResult{Answer: true, Answers: map[string]string{"用哪个分支？": "feat/x"}, Reason: "任务在 feat/x"}, nil
	})
	answerOf(t, df.ask(delegateQuestion("ix_re")))
	h := df.s.fleetHandler(http.NotFoundHandler())
	post := func(id, body string) int {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/interactions/"+id+"/reanswer", strings.NewReader(body)))
		return w.Code
	}
	if code := post("ix_re", `{"answers":{"用哪个分支？":"main"}}`); code != 200 {
		t.Fatalf("reanswer: %d", code)
	}
	sent := df.f.sentToAgents()
	if len(sent) != 1 || !strings.HasPrefix(sent[0], "s1: ") || !strings.Contains(sent[0], "用哪个分支？ → main（助手答的是：feat/x）") {
		t.Fatalf("sent %q", sent)
	}
	if !strings.Contains(df.f.eventTypes(), "interaction_reanswered") {
		t.Fatalf("the apps were not told: %s", df.f.eventTypes())
	}
	if code := post("ix_re", `{"answers":{"用哪个分支？":"main"}}`); code != 200 || len(df.f.sentToAgents()) != 1 {
		t.Fatalf("again: %d, sent %q", code, df.f.sentToAgents())
	}
	if code := post("ix_re", `{"answers":{}}`); code != 400 {
		t.Fatalf("no answers: %d", code)
	}

	off := false
	df.f.setHello(func(h *Hello) { h.Agents.Delegate.Enabled = &off })
	mine := delegateQuestion("ix_mine")
	answered := df.ask(mine)
	df.waitPending(1)
	if err := df.s.resolve(mine.ID, proto.Resolution{Answers: map[string]string{"用哪个分支？": "main"}}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, answered)
	if code := post("ix_mine", `{"answers":{"用哪个分支？":"feat/x"}}`); code != 409 {
		t.Fatalf("reanswer of the user's own answer: %d", code)
	}
}

// #12216 item 3: an extension token calling POST /api/v1/interactions/{id}/reanswer on a private card,
// a health-space card (by cwd, listed session, or noted space), or an empty-cwd card whose session is not
// listed must be refused identically to an unknown/non-delegated card without sending anything to the agent.
func TestReanswerRefusesExtensionOnHiddenAndPrivateCards(t *testing.T) {
	df := newDelegateFleet(t, func(DelegateParams) (DelegateResult, error) {
		return DelegateResult{Answer: true, Answers: map[string]string{"用哪个分支？": "feat/x"}, Reason: "任务在 feat/x"}, nil
	})
	healthDir := identity.HealthDir("/home/owner")
	list := []proto.Session{
		{SessionID: "s1", Title: "修登录", Cwd: "/code/app", Status: proto.StatusBlocked, UpdatedAt: time.Now().UTC()},
		{SessionID: "sh", Title: "Health chat", Cwd: healthDir, Space: SpaceHealth, Status: proto.StatusBlocked, UpdatedAt: time.Now().UTC()},
	}
	df.d.setSessions("mac", list)
	df.f.setSessions("mac", list...)
	df.s.noteConversationSpaces(context.Background(), []db.ConversationSpace{{MachineID: "mac", SessionID: "sh_quiet", Space: SpaceHealth}})

	makeCard := func(id, sid, cwd string, private bool) proto.Interaction {
		ix := delegateQuestion(id)
		ix.SessionID = sid
		ix.Cwd = cwd
		ix.Private = private
		return ix
	}
	seedAssistantResolved := func(ix proto.Interaction) {
		res := &proto.Resolution{Answers: map[string]string{"用哪个分支？": "feat/x"}, AnsweredBy: proto.AnsweredByAssistant}
		df.st.fmu.Lock()
		df.st.recs = append(df.st.recs, db.InteractionRecord{Interaction: ix, Status: "resolved", Resolution: res})
		df.st.status[ix.ID] = "resolved"
		df.st.res[ix.ID] = res
		df.st.fmu.Unlock()
	}
	for _, ix := range []proto.Interaction{
		makeCard("ix_ok", "s1", "/code/app", false),
		makeCard("ix_private", "s1", "/code/app", true),
		makeCard("ix_health_cwd", "s1", healthDir, false),
		makeCard("ix_health_session", "sh", "", false),
		makeCard("ix_health_noted", "sh_quiet", "/code/app", false),
		makeCard("ix_unlisted_empty", "s_gone", "", false),
	} {
		seedAssistantResolved(ix)
	}

	h := df.s.fleetHandler(http.NotFoundHandler())
	postAs := func(role, id, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/api/v1/interactions/"+id+"/reanswer", strings.NewReader(body))
		if role != "" {
			req.Header.Set(RoleHeader, role)
			req.Header.Set(ExtensionHeader, "example-ext")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	unknown := postAs(roleExtension, "ix_does_not_exist", `{"answers":{"用哪个分支？":"main"}}`)
	if unknown.Code != http.StatusConflict {
		t.Fatalf("unknown id: %d %s", unknown.Code, unknown.Body)
	}
	for _, id := range []string{"ix_private", "ix_health_cwd", "ix_health_session", "ix_health_noted", "ix_unlisted_empty"} {
		for _, body := range []string{`{"answers":{"用哪个分支？":"main"}}`, `{"answers":{}}`} {
			w := postAs(roleExtension, id, body)
			if w.Code != unknown.Code || w.Body.String() != unknown.Body.String() {
				t.Fatalf("extension reanswer %s (%s): got %d %q, want %d %q", id, body, w.Code, w.Body.String(), unknown.Code, unknown.Body.String())
			}
		}
	}
	if sent := df.f.sentToAgents(); len(sent) != 0 {
		t.Fatalf("refused extension reanswers sent messages to agents: %q", sent)
	}
	if strings.Contains(df.f.eventTypes(), "interaction_reanswered") {
		t.Fatalf("refused extension reanswers broadcast event: %s", df.f.eventTypes())
	}

	// Normal visible delegated card still works for an extension caller.
	if w := postAs(roleExtension, "ix_ok", `{"answers":{"用哪个分支？":"main"}}`); w.Code != http.StatusOK {
		t.Fatalf("extension reanswer visible card: %d %s", w.Code, w.Body)
	}
	// Full device can still reanswer private and health cards.
	for _, id := range []string{"ix_private", "ix_health_cwd"} {
		if w := postAs("", id, `{"answers":{"用哪个分支？":"main"}}`); w.Code != http.StatusOK {
			t.Fatalf("full device reanswer %s: %d %s", id, w.Code, w.Body)
		}
	}
}

// A card the manager made from a turn that ended on a statement asks nothing: it goes to the user, not the assistant.
// One whose question has a question mark, or options of its own, is a question and is delegated as before.
func TestDelegateLeavesAStatementToTheUser(t *testing.T) {
	df := newDelegateFleet(t, func(p DelegateParams) (DelegateResult, error) {
		q := p.Interaction.Questions[0]
		return DelegateResult{Answer: true, Answers: map[string]string{q.Question: q.Options[0].Label}}, nil
	})
	statement := delegateQuestion("work_stmt")
	statement.ToolName = workCardTool
	statement.Questions = []proto.Question{{Question: "等 runner 恢复和 0.14.0 发版",
		Options: []proto.QuestionOption{{Label: answerOK}, {Label: answerSkip}}}}
	df.askWorkCard(statement)
	waitDelegate(t, "the push", func() bool { return df.pushedFor(statement.ID) != nil })
	if got := df.delegateCalls(); got != 0 {
		t.Fatalf("a statement was delegated %d times", got)
	}

	asked := delegateQuestion("work_q")
	asked.ToolName = workCardTool
	asked.Questions = []proto.Question{{Question: "PR 还是 Draft，下一步？",
		Options: []proto.QuestionOption{{Label: answerOK}, {Label: answerSkip}}}}
	if res := answerOf(t, df.askWorkCard(asked)); res.AnsweredBy != proto.AnsweredByAssistant {
		t.Fatalf("a question with a question mark: %+v", res)
	}
	options := delegateQuestion("work_opts")
	options.ToolName = workCardTool
	options.Questions = []proto.Question{{Question: "下一步走哪条路",
		Options: []proto.QuestionOption{{Label: "先做 A"}, {Label: "先做 B"}, {Label: answerSkip}}}}
	if res := answerOf(t, df.askWorkCard(options)); res.AnsweredBy != proto.AnsweredByAssistant {
		t.Fatalf("a question with options of its own: %+v", res)
	}
}

// The assistant answers a question of an agent's once: the same one again (a new card, worded a little differently)
// goes to the user, and the assistant is not asked.
func TestDelegateDoesNotAnswerTheSameQuestionTwice(t *testing.T) {
	df := newDelegateFleet(t, func(p DelegateParams) (DelegateResult, error) {
		q := p.Interaction.Questions[0]
		return DelegateResult{Answer: true, Answers: map[string]string{q.Question: q.Options[0].Label}}, nil
	})
	first := delegateQuestion("work_r1")
	first.ToolName = workCardTool
	first.Questions = []proto.Question{{Question: "等 runner 恢复 + 0.14.0 发版，可以吗？",
		Options: []proto.QuestionOption{{Label: answerOK}, {Label: answerSkip}}}}
	if res := answerOf(t, df.askWorkCard(first)); res.AnsweredBy != proto.AnsweredByAssistant {
		t.Fatalf("first: %+v", res)
	}
	again := first
	again.ID = "work_r2"
	again.Questions = []proto.Question{{Question: "等 runner 恢复和 0.14.0 发版，可以吗？",
		Options: []proto.QuestionOption{{Label: answerOK}, {Label: answerSkip}}}}
	answered := df.askWorkCard(again)
	waitDelegate(t, "the push", func() bool { return df.pushedFor(again.ID) != nil })
	if got := df.delegateCalls(); got != 1 {
		t.Fatalf("asked the assistant %d times", got)
	}
	// Another agent's same question, or another question of this one's, is the assistant's to answer.
	other := delegateQuestion("ix_r3")
	if res := answerOf(t, df.ask(other)); res.AnsweredBy != proto.AnsweredByAssistant {
		t.Fatalf("another question: %+v", res)
	}
	if err := df.s.resolve(again.ID, proto.Resolution{Answers: map[string]string{again.Questions[0].Question: answerSkip}}); err != nil {
		t.Fatal(err)
	}
	if res := answerOf(t, answered); res.AnsweredBy != "" {
		t.Fatalf("the repeat: %+v", res)
	}
}

// The same question of an agent's coming again while the assistant still decides on the first goes to the user: the
// assistant is asked once, the user gets one push, and the first is still answered for the user.
func TestDelegateSameQuestionWhileDeciding(t *testing.T) {
	release := make(chan struct{})
	df := newDelegateFleet(t, func(p DelegateParams) (DelegateResult, error) {
		<-release // a slow call
		q := p.Interaction.Questions[0]
		return DelegateResult{Answer: true, Answers: map[string]string{q.Question: q.Options[0].Label}}, nil
	})
	first := delegateQuestion("ix_w1")
	firstAnswered := df.ask(first)
	waitDelegate(t, "the first call", func() bool { return df.delegateCalls() == 1 })
	again := delegateQuestion("ix_w2")
	againAnswered := df.ask(again)
	waitDelegate(t, "the push or a second call", func() bool { return df.pushedFor(again.ID) != nil || df.delegateCalls() > 1 })
	close(release)
	if got := df.delegateCalls(); got != 1 {
		t.Fatalf("asked the assistant %d times", got)
	}
	if res := answerOf(t, firstAnswered); res.AnsweredBy != proto.AnsweredByAssistant {
		t.Fatalf("first: %+v", res)
	}
	pushes := 0
	for _, n := range df.f.pushed() {
		if n.Interaction != nil && (n.Interaction.ID == first.ID || n.Interaction.ID == again.ID) {
			pushes++
		}
	}
	if pushes != 1 || df.pushedFor(again.ID) == nil {
		t.Fatalf("%d pushes", pushes)
	}
	if err := df.s.resolve(again.ID, proto.Resolution{Answers: map[string]string{again.Questions[0].Question: "main"}}); err != nil {
		t.Fatal(err)
	}
	if res := answerOf(t, againAnswered); res.AnsweredBy != "" {
		t.Fatalf("again: %+v", res)
	}
}

// A call that fails takes its note back: the same question again is the assistant's to answer.
func TestDelegateFailedCallForgets(t *testing.T) {
	fail := true
	var mu sync.Mutex
	df := newDelegateFleet(t, func(p DelegateParams) (DelegateResult, error) {
		mu.Lock()
		defer mu.Unlock()
		if fail {
			fail = false
			return DelegateResult{}, context.DeadlineExceeded
		}
		q := p.Interaction.Questions[0]
		return DelegateResult{Answer: true, Answers: map[string]string{q.Question: q.Options[0].Label}}, nil
	})
	first := delegateQuestion("ix_f1")
	// The app can receive the escalated card before the goroutine that sent it returns.
	// Check the failed claim at that handoff as well as actually submitting the next question.
	claimedAtHandoff := make(chan bool, 1)
	df.f.mu.Lock()
	df.f.onTell = func() {
		shown := df.shownAs(first.ID)
		if len(shown) == 0 || shown[len(shown)-1].Delegating {
			return
		}
		df.s.work.mu.Lock()
		claimed := slices.ContainsFunc(df.s.work.delegated[[2]string{first.MachineID, first.SessionID}],
			func(ask delegatedAsk) bool { return ask.id == first.ID })
		df.s.work.mu.Unlock()
		select {
		case claimedAtHandoff <- claimed:
		default:
		}
	}
	df.f.mu.Unlock()
	firstAnswered := df.ask(first)
	waitDelegate(t, "the push", func() bool { return df.pushedFor(first.ID) != nil })
	select {
	case claimed := <-claimedAtHandoff:
		if claimed {
			t.Error("the failed call still owns the question as the app receives its escalation")
		}
	default:
		t.Error("the app was not told the question had escalated")
	}
	if res := answerOf(t, df.ask(delegateQuestion("ix_f2"))); res.AnsweredBy != proto.AnsweredByAssistant {
		t.Fatalf("after a failed call: %+v", res)
	}
	if err := df.s.resolve(first.ID, proto.Resolution{Answers: map[string]string{first.Questions[0].Question: "main"}}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, firstAnswered)
}

func TestSameAsk(t *testing.T) {
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"等 runner 恢复 + im-extension 0.14.0 发版", "等 runner 恢复和 im-extension 0.14.0 发版", true},
		{"用哪个分支？", "用哪个分支?", true},
		{"用哪个分支？", "要不要合并？", false},
		{"PR #100 还是 Draft，下一步？", "PR #3407 的 CI 一直排队，接下来怎么处理？", false},
	} {
		a := delegateText(proto.Interaction{Questions: []proto.Question{{Question: c.a}}})
		b := delegateText(proto.Interaction{Questions: []proto.Question{{Question: c.b}}})
		if got := sameAsk(a, b); got != c.same {
			t.Errorf("sameAsk(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

func TestFleetDelegateCoversRoutineAskUserOnAgyAndBlocksP0(t *testing.T) {
	df := newDelegateFleet(t, func(p DelegateParams) (DelegateResult, error) {
		q := p.Interaction.Questions[0]
		return DelegateResult{Answer: true, Answers: map[string]string{q.Question: q.Options[0].Label}, Reason: "Matches delegate rules"}, nil
	})
	on := true
	df.f.setHello(func(h *Hello) {
		h.Agents.Delegate.Enabled = &on
		h.Agents.Delegate.Rules = "Answer routine reversible technical choices; escalate all P0 actions."
	})
	agySession := proto.Session{
		SessionID: "agy-lead-1", Agent: "agy", Assistant: true, Title: "Lead",
		Cwd: "/home/owner/.persona/assistant", Status: proto.StatusWorking, UpdatedAt: time.Now().UTC(),
	}
	df.d.setSessions("mac", []proto.Session{agySession})
	df.f.setSessions("mac", agySession)

	routine := proto.Interaction{
		ID: "ix_agy_ask", MachineID: "mac", SessionID: "agy-lead-1", Kind: proto.IxQuestion, ToolName: "ask_user",
		ToolInput: json.RawMessage(`{"why_owner":"priority","reversible":true}`), DecisionClass: proto.DecisionDirection,
		Questions: []proto.Question{{Question: "Use 4 parallel shards for unit tests?", Options: []proto.QuestionOption{{Label: "4 shards"}, {Label: "2 shards"}}}},
		CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Hour).UTC(),
	}
	if res := answerOf(t, df.ask(routine)); res.AnsweredBy != proto.AnsweredByAssistant || res.Answers["Use 4 parallel shards for unit tests?"] != "4 shards" {
		t.Fatalf("routine agy ask_user was not delegated: %+v", res)
	}
	if df.pushedFor(routine.ID) != nil {
		t.Fatal("routine delegated ask_user should not push to owner")
	}

	// P0 red lines must bypass delegate and push directly to the owner with zero additional delegate calls.
	beforeCalls := df.delegateCalls()
	p0Cards := []proto.Interaction{
		{
			ID: "ix_p0_send_user", MachineID: "mac", SessionID: "agy-lead-1", Kind: proto.IxQuestion, ToolName: "ask_user",
			ToolInput: json.RawMessage(`{"why_owner":"visible_to_others"}`), DecisionClass: proto.DecisionOutward,
			Questions: []proto.Question{{Question: "Send as user to external channel?", Options: []proto.QuestionOption{{Label: "Yes"}, {Label: "No"}}}},
			CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Hour).UTC(),
		},
		{
			ID: "ix_p0_irrev", MachineID: "mac", SessionID: "agy-lead-1", Kind: proto.IxQuestion, ToolName: "ask_user",
			ToolInput: json.RawMessage(`{"why_owner":"irreversible"}`), DecisionClass: proto.DecisionIrreversible,
			Questions: []proto.Question{{Question: "Drop staging table?", Options: []proto.QuestionOption{{Label: "Yes"}, {Label: "No"}}}},
			CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Hour).UTC(),
		},
		{
			ID: "ix_p0_perm", MachineID: "mac", SessionID: "agy-lead-1", Kind: proto.IxPermission, ToolName: "Bash", OutwardWrite: true,
			CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Hour).UTC(),
		},
	}
	for _, ix := range p0Cards {
		df.ask(ix)
		waitDelegate(t, ix.ID+" pushed to owner", func() bool { return df.pushedFor(ix.ID) != nil })
	}
	if got := df.delegateCalls(); got != beforeCalls {
		t.Fatalf("P0 cards invoked delegate %d times", got-beforeCalls)
	}
}
