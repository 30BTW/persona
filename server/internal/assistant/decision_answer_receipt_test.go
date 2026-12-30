//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/agentdelivery/deliverytest"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance/acceptancetest"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func askRyokanDecision(t *testing.T, s *Service, f *fakeHub, id string) {
	t.Helper()
	waitsForReview(t, s, f, id, "Three ryokan fit the dates.")
	reviewTask(t, s, id, ryokanDecision())
}
func recordedDecisionFixture(t *testing.T) (*Service, *fakeHub, Todo, *db.DB, acceptance.Ask) {
	t.Helper()
	database := todoTestDB(t)
	s, f, todo := newDecisionAnswerServiceOn(t, database)
	askRyokanDecision(t, s, f, todo.ID)
	a := askOf(s, todo.ID)
	if a == nil {
		t.Fatal("no decision ask")
	}
	return s, f, todo, database, *a
}
func assertDecisionRecorded(t *testing.T, s *Service, database *db.DB, todoID string, a acceptance.Ask) {
	t.Helper()
	deliverytest.CheckDecisionRows(t, database, todoID, decisionReceiptKey(a.AskedAt))
	if got := askOf(s, todoID); got == nil || got.AcceptedAt.IsZero() || got.Answer == nil {
		t.Fatalf("ask receipt not settled: %+v", got)
	}
	if state := todoNow(s, todoID).Supervision.State; state == todobook.ReviewNeedsUser {
		t.Fatalf("supervision still needs_user")
	}
	if listedAsk(t, s, todoID) != nil {
		t.Fatal("answered ask still listed")
	}
}
func TestRecordedDecisionRetryKeepsOriginalChoice(t *testing.T) {
	_, f, todo, database, a := recordedDecisionFixture(t)
	key := decisionReceiptKey(a.AskedAt)
	row := db.TodoDecisionRow{ID: "dec_first", TodoID: todo.ID, AskID: key, Question: a.Reason,
		Choice: a.Recommend, Source: db.DecisionManual, SourceMessage: key, CreatedAt: decisionNow()}
	if ok, err := database.InsertTodoDecision(t.Context(), row); err != nil || !ok {
		t.Fatalf("decision fixture: %v, %v", ok, err)
	}
	s := newServiceOn(t, f, database)
	s.replayPendingDecisionAnswers(t.Context(), 0)
	for _, body := range []string{`{"option":"Kaede"}`, `{"text":"Choose another hotel"}`} {
		rec := answerTodoAsk(s, todo.ID, key, body)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "answer_recorded") || len(sentToAgent(f)) != 0 || askOf(s, todo.ID).Answer != nil {
			t.Fatalf("conflicting reply: HTTP %d, sends %q", rec.Code, sentToAgent(f))
		}
	}
	if rec := answerAsk(s, todo.ID, map[string]string{}); rec.Code != http.StatusOK {
		t.Fatalf("matching retry: %d %s", rec.Code, rec.Body)
	}
	assertDecisionRecorded(t, s, database, todo.ID, a)
	got, sends := askOf(s, todo.ID).Answer, sentToAgent(f)
	if got.Choice != row.Choice || got.Answer != row.Choice || len(sends) != 1 || sends[0] != got.RelayText || !strings.Contains(sends[0], row.Choice) {
		t.Fatalf("receipt %+v, sends %q", got, sends)
	}
}
func TestRecordedDecisionDeliverySuccess(t *testing.T) {
	s, f, todo, database, a := recordedDecisionFixture(t)
	if rec := answerAsk(s, todo.ID, map[string]string{}); rec.Code != http.StatusOK {
		t.Fatalf("accept: %d %s", rec.Code, rec.Body)
	}
	assertDecisionRecorded(t, s, database, todo.ID, a)
	if got := askOf(s, todo.ID).Answer; got.Delivery != decisionAnswerSent || got.FeedItemID == "" {
		t.Fatalf("delivery receipt: %+v", got)
	}
	if sends := len(sentToAgent(f)); sends != 1 {
		t.Fatalf("agent sends: %d, want 1", sends)
	}
}
func TestRecordedDecisionUnknownKeepsReceiptAndRetryIsIdempotent(t *testing.T) {
	s, f, todo, database, a := recordedDecisionFixture(t)
	deliverytest.CheckUnknownAnswer(t, waitFor, deliverytest.UnknownAnswer{
		Key:      agentdelivery.SendKey(todo.ID, a.AskedAt),
		Fail:     func(err error) { failSends(f, err) },
		Accept:   func() *httptest.ResponseRecorder { return answerAsk(s, todo.ID, map[string]string{}) },
		Recorded: func() { assertDecisionRecorded(t, s, database, todo.ID, a) },
		Receipt:  func() *agentdelivery.DecisionAnswerReceipt { return askOf(s, todo.ID).Answer },
		Waiting:  func() bool { r := askOf(s, todo.ID).Answer; return r != nil && r.Delivery == decisionAnswerPending },
		Sends:    func() int { return len(sentToAgent(f)) },
		Retry: func() {
			f.answerNode(proto.MethodSessionEchoStatus, deliverytest.DecisionUnseen)
			f.setHello(func(h *Hello) { h.TodoAnswerDelivery = true })
			s.scheduleDecisionAnswer(todo.ID, a.AskedAt)
		},
		Told: func() []assistantwire.TodoAnswerDelivery { return answerDeliveriesTold(f) },
	})
}
func TestRecordedDecisionRecoveryAfterRestart(t *testing.T) {
	s, f, todo, database, a := recordedDecisionFixture(t)
	failSends(f, context.DeadlineExceeded)
	if rec := answerAsk(s, todo.ID, map[string]string{}); rec.Code != http.StatusAccepted {
		t.Fatalf("accept: %d %s", rec.Code, rec.Body)
	}
	failSends(f, nil)
	f.answerNode(proto.MethodSessionEchoStatus, deliverytest.DecisionUnseen)
	restarted := newServiceOn(t, f, database)
	restarted.replayPendingDecisionAnswers(context.Background(), 2*decisionSweepEvery)
	waitFor(t, "restarted decision delivery", func() bool {
		got := askOf(restarted, todo.ID)
		return got != nil && got.Answer != nil && got.Answer.Delivery == decisionAnswerSent
	})
	assertDecisionRecorded(t, restarted, database, todo.ID, a)
	if told := answerDeliveriesTold(f); len(told) != 0 { // a hub whose hello does not take it is told nothing
		t.Fatalf("told an older hub %+v", told)
	}
}

// answerDeliveriesTold is what f was told of recorded answers' deliveries (todo.answer_delivery), in order.
func answerDeliveriesTold(f *fakeHub) []assistantwire.TodoAnswerDelivery {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []assistantwire.TodoAnswerDelivery
	for _, e := range f.told {
		var d assistantwire.TodoAnswerDelivery
		if e.event == assistantwire.EventTodoAnswerDelivery && json.Unmarshal(e.params, &d) == nil {
			out = append(out, d)
		}
	}
	return out
}
func TestRecordedFreeTextRecoveryStaysADirectOwnerMessage(t *testing.T) {
	s, f, todo, database, a := recordedDecisionFixture(t)
	text := "Use the smaller rollout and watch the error budget"
	round := viewRound(t, s, todo.ID, askDecisionPrefix)
	raw, _ := json.Marshal(map[string]string{"text": text})
	failSends(f, errors.New("temporary network break"))
	rec := answerTodoAsk(s, todo.ID, askDecisionPrefix+round, string(raw))
	if rec.Code != http.StatusOK {
		t.Fatalf("record text: %d %s", rec.Code, rec.Body)
	}
	intent := askOf(s, todo.ID).Answer
	if intent == nil || intent.Answer != "" || intent.Delivery != decisionAnswerPending || intent.ProbeID == "" {
		t.Fatalf("free-text receipt: %+v", intent)
	}
	failSends(f, nil)
	var methods []string
	for _, method := range []string{proto.MethodSessionEchoStatus, proto.MethodSessionSendUnseen} {
		f.answerNode(method, func(machine string, raw json.RawMessage) (any, error) {
			var p proto.SessionEchoParams
			if json.Unmarshal(raw, &p) != nil || machine != intent.ProbeMachine || string(p.SessionID) != intent.ProbeSession || string(p.ClientMsgID) != intent.ProbeID {
				return nil, errors.New("different decision recipient or key")
			}
			methods = append(methods, method)
			if method == proto.MethodSessionEchoStatus {
				return proto.SessionEchoStatus{State: proto.EchoKnownUnseen}, nil
			}
			return proto.SessionSendReceipt{OK: true}, nil
		})
	}
	mustDo(t, s.deliverRecordedDecision(context.Background(), todo.ID, a.AskedAt))
	if !slices.Equal(methods, []string{proto.MethodSessionEchoStatus, proto.MethodSessionSendUnseen}) {
		t.Fatalf("unexpected free-text recovery: %v", methods)
	}
	assertDecisionRecorded(t, s, database, todo.ID, a)
	feedBody, rawBody := latestRoutedForTodo(t, s, todo.Origin, todo.ID)
	if feedBody.Text != text || feedBody.Relay != "" || feedBody.Answer != "" {
		t.Fatalf("retry changed the owner's words into a relay: %+v", feedBody)
	}
	if _, found := rawBody["relay"]; found {
		t.Fatalf("direct retry feed has relay marker: %v", rawBody)
	}
}
func TestRecordedRecoverySkipsASendAlreadyInFlight(t *testing.T) {
	s, f, todo, _, _ := recordedDecisionFixture(t)
	inFlight := make(chan struct{})
	release := make(chan struct{})
	f.mu.Lock()
	f.beforeSend = func() {
		close(inFlight)
		<-release
	}
	f.mu.Unlock()

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- answerAsk(s, todo.ID, map[string]string{}) }()
	<-inFlight
	// The periodic sweep must not be able to claim this round while its first send is still blocked.
	key := agentdelivery.SendKey(todo.ID, askOf(s, todo.ID).AskedAt)
	if s.decisionSends.Begin(key) {
		s.decisionSends.End(key)
		close(release)
		t.Fatal("recovery could claim a round whose initial send is still in flight")
	}
	close(release)
	if rec := <-done; rec.Code != http.StatusOK {
		t.Fatalf("first send: %d %s", rec.Code, rec.Body)
	}
}

// A refusal by the Agent's computer that typed nothing is answered as that refusal, the answer kept (recorded), on the
// first answer and on its replay: never as pending, which the hub would tell the app as on its way (#25289).
func TestBlockedAsksRouteAnswerIsARecordedRefusal(t *testing.T) {
	s, f, todo, _, a := recordedDecisionFixture(t)
	failSends(f, &rpc.Error{Code: "dialog_open", Message: "a dialog is open"})
	asked := ownAsk{todo: todo.ID, kind: assistantwire.OwnerAskKindDecision, round: a.AskedAt.Format(timeKeyLayout)}
	for attempt := 0; attempt < 2; attempt++ {
		out := assistantwire.TodoAskAnswered{}
		err := s.answerDecision(context.Background(), asked, assistantwire.TodoAskAnswer{Option: "Ryokan Hanami"}, &out)
		if !errors.As(err, new(recordedRefusal)) || out.Delivered != "" {
			t.Fatalf("answer %d: %v, delivered %q; want a recorded refusal", attempt+1, err, out.Delivered)
		}
		rec := httptest.NewRecorder()
		s.writeAnswerError(rec, httptest.NewRequest("POST", "/", nil), todo.ID, err)
		var reply map[string]any
		if json.Unmarshal(rec.Body.Bytes(), &reply) != nil || rec.Code != http.StatusLocked || reply["code"] != "dialog_open" ||
			reply["delivered"] != "none" || reply["recorded"] != true {
			t.Fatalf("answer %d: %d %s", attempt+1, rec.Code, rec.Body)
		}
	}
	if got := askOf(s, todo.ID).Answer; got == nil || got.Delivery != decisionAnswerBlocked {
		t.Fatalf("the answer is not kept: %+v", got)
	}
}

func TestRecordedDecisionConfirmedWriteNeverRedelivers(t *testing.T) {
	st := &writeFailStore{DB: todoTestDB(t)}
	s, f, todo := newDecisionAnswerServiceOn(t, overrideDB(st.DB, st))
	askRyokanDecision(t, s, f, todo.ID)
	a := askOf(s, todo.ID)
	st.failRouted.Store(true)
	rec := answerTodoAsk(s, todo.ID, askDecisionPrefix+a.AskedAt.Format(timeKeyLayout), `{"text":"Ryokan Hanami, please"}`)
	var out assistantwire.TodoAskAnswered
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil || out.Delivered != "" {
		t.Fatalf("confirmed write: %d %s", rec.Code, rec.Body)
	}
	if got := askOf(s, todo.ID).Answer; got == nil || got.Delivery != decisionAnswerSent || got.NeedsReconcile {
		t.Fatalf("confirmed write left pending/reconcile: %+v", got)
	}
	if sends := len(sentToAgent(f)); sends != 1 {
		t.Fatalf("initial sends = %d, want 1", sends)
	}
	st.failRouted.Store(false)
	f.answerNode(proto.MethodSessionEchoStatus, func(string, json.RawMessage) (any, error) {
		return proto.SessionEchoStatus{State: proto.EchoKnownUnseen}, nil
	})
	mustDo(t, s.deliverRecordedDecision(context.Background(), todo.ID, a.AskedAt))
	if sends := len(sentToAgent(f)); sends != 1 {
		t.Fatalf("recovery resent confirmed answer: %d sends", sends)
	}
	s.waitWorkEvents()
}

// releaseTodoAgent releases the one agent link task id has: taskAgents then resolves none of its agents, while the
// stored link stays in t.Agents (a released link is kept, the task's history).
func releaseTodoAgent(t *testing.T, s *Service, id string) {
	t.Helper()
	s.todos.mu.Lock()
	defer s.todos.mu.Unlock()
	cur, ok := s.todos.todos[id]
	if !ok || len(cur.Agents) != 1 {
		t.Fatalf("task %s's links: %+v", id, cur)
	}
	released := time.Now()
	cur.Agents[0].ReleasedAt = &released
	delete(s.todos.activeBySession, [2]string{cur.Agents[0].MachineID, cur.Agents[0].SessionID})
}

// A receipt may have reached the Agent and needs reconciling before another send. Its task's only agent was released
// meanwhile: t.Agents still names it, taskAgents no longer lists it. The echo then asked that released agent's
// session with the empty list its guard had just approved, and the index past the end of pickTaskAgent took the whole
// manager process down — a background goroutine, no recover (#27079). With no agent left to ask there is no answer
// either way, so the receipt stays pending, never a claim of delivery.
func TestRecordedDecisionEchoWithoutALiveAgentKeepsTheReceiptPending(t *testing.T) {
	s, f, todo, _, a := recordedDecisionFixture(t)
	// An answer whose transport result is in doubt: it may have reached the Agent, so it must reconcile first.
	failSends(f, &rpc.Error{Code: devicewire.CodeDeadline, Message: "the node did not answer in time"})
	if rec := answerAsk(s, todo.ID, map[string]string{}); rec.Code != http.StatusAccepted {
		t.Fatalf("uncertain accept: %d %s", rec.Code, rec.Body)
	}
	if got := askOf(s, todo.ID).Answer; got == nil || got.Delivery != decisionAnswerPending || !got.NeedsReconcile {
		t.Fatalf("receipt after an uncertain send: %+v", got)
	}
	sent := len(sentToAgent(f))

	releaseTodoAgent(t, s, todo.ID)
	if agents := s.taskAgents(context.Background(), todoNow(s, todo.ID)); len(agents) != 0 {
		t.Fatalf("the released agent is still resolved: %+v", agents)
	}
	if err := s.deliverRecordedDecision(context.Background(), todo.ID, a.AskedAt); err != nil {
		t.Fatalf("delivery with no agent to ask: %v", err)
	}
	if got := askOf(s, todo.ID).Answer; got == nil || got.Delivery != decisionAnswerPending || !got.NeedsReconcile {
		t.Fatalf("receipt after an unanswerable echo: %+v", got)
	}
	if got := len(sentToAgent(f)); got != sent {
		t.Fatalf("an unanswerable echo sent the answer anyway: %d -> %d sends", sent, got)
	}
}

type interruptedDecisionResume struct {
	database *db.DB
	deliverytest.WakeFault
}

func (st *interruptedDecisionResume) PutAcceptanceSettings(ctx context.Context, asks, outside any) error {
	return deliverytest.PutWakeSettings(&st.WakeFault, asks.(map[string]*acceptance.Ask),
		func(a *acceptance.Ask) *agentdelivery.DecisionAnswerReceipt { return a.Answer },
		func() error { return st.database.PutAcceptanceSettings(ctx, asks, outside) })
}
func (st *interruptedDecisionResume) ReleaseTodoAgent(ctx context.Context, todoID, mid, sid string, at time.Time) error {
	return deliverytest.ReleaseWithFault(&st.WakeFault, func() error { return st.database.ReleaseTodoAgent(ctx, todoID, mid, sid, at) })
}
func TestRecordedStoppedDecisionRestartHandsBackOnce(t *testing.T) {
	deliverytest.CheckHandbackRestart(t, todoTestDB, waitFor, recordedHandback)
}
func TestUnconfirmedDecisionGoesToTheSupervisor(t *testing.T) {
	deliverytest.CheckUnconfirmed(t, todoTestDB, recordedHandback)
}
func recordedHandback(t *testing.T, database *db.DB, st Store, stop proto.StopCause) deliverytest.Handback {
	s, f, todo := newDecisionAnswerServiceOn(t, st)
	askRyokanDecision(t, s, f, todo.ID)
	a, link := askOf(s, todo.ID), todo.Agents[0]
	s.stopSuperviseTimers()
	f.setHello(func(h *Hello) { h.TodoAnswerDelivery = true })
	if stop != "" {
		worker := stoppedBoxAgent(link.SessionID)
		worker.Capabilities.StopCause = stop
		f.setSessions(link.MachineID, worker)
	} else {
		agentAtWork(f, todo)
	}
	replay := func(retell time.Duration) {
		s.replayPendingDecisionAnswers(t.Context(), retell)
		deliverytest.Swept(t, waitFor, &s.decisionSends, agentdelivery.SendKey(todo.ID, a.AskedAt))
	}
	return deliverytest.Handback{Task: todo.ID, Machine: link.MachineID, Session: link.SessionID, AskedAt: a.AskedAt, Choice: a.Recommend,
		OnNode: func(method string, reply deliverytest.NodeReply) { f.answerNode(method, reply) },
		List:   func(rows ...proto.Session) { f.setSessions(link.MachineID, rows...) },
		Note:   func() string { return acceptedNote(en(), askOf(s, todo.ID)) },
		Relay:  func() { deliveredSupervisorChoice(t, s, supervisorRef(), a.Recommend, "relayed-answer") },
		End:    func() { s.supersedeDecision(t.Context(), todo.ID, "The supervisor took it back") },
		Accept: func() *httptest.ResponseRecorder { return answerAsk(s, todo.ID, map[string]string{}) },
		AskAgain: func() bool {
			return s.askConclusion(t.Context(), todoNow(s, todo.ID), conclusionInput{Outcome: acceptance.OutcomeDecide, Note: "Another decision"})
		},
		Pending: func() bool {
			return slices.ContainsFunc(pendingFor(s, todo.ID), func(g superviseSignal) bool { return g.Handoff })
		},
		Restart: func(on ...Store) {
			agentAtWork(f, todo)
			s = newServiceOn(t, f, append(on, Store(database))[0])
			s.stopSuperviseTimers()
			setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
			if !s.accept.Ready(t.Context()) {
				t.Fatal("the book could not be read")
			}
		},
		Replay:    func() { replay(0) },
		Reconnect: func() { replay(24 * time.Hour) },
		Told:      func() []assistantwire.TodoAnswerDelivery { return answerDeliveriesTold(f) },
		Wake:      func() { wakeRound(s) },
		Receipt:   func() *agentdelivery.DecisionAnswerReceipt { return askOf(s, todo.ID).Answer },
		Sent:      func() []map[string]any { return assistantSendsTo(f, "conv1") },
	}
}
func TestRecordedDecisionAGYIdentityAcrossRestart(t *testing.T) {
	deliverytest.CheckAGYDecisionIdentity(t, func(t *testing.T, pane string) deliverytest.AGYDecisionFixture {
		database := todoTestDB(t)
		store := &interruptedDecisionResume{database: database, WakeFault: deliverytest.WakeFault{Mode: "wake"}}
		s, f := newQuietServiceTimed(t, overrideDB(database, store), superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour})
		s.stopSuperviseTimers()
		todo := onBoxTask(t, s, pane, "conv1", false, "The change is reviewed")
		_, _, err := s.updateSupervision(t.Context(), todo.ID, func(v *Supervision) bool { v.State = todobook.ReviewPending; return true })
		mustDo(t, err)
		reviewTask(t, s, todo.ID, ryokanDecision())
		setLink := func(t *testing.T, id, session string, add bool) {
			if add {
				mustDo(t, s.linkTodoAgent(t.Context(), id, "box", session, todo.Title, "/code/example", "agy"))
			} else if a, ok := ownerAnswerLink(todoNow(s, id), proto.Session{MachineID: "box", SessionID: session}); ok {
				mustDo(t, s.releaseStoppedAgents(t.Context(), id, []TodoAgent{a}))
			} else {
				t.Fatalf("no link to release for %s", session)
			}
		}
		return deliverytest.AGYDecisionFixture{
			OnNode: func(m string, fn func(string, json.RawMessage) (any, error)) { f.answerNode(m, fn) },
			OnWake: func(fn func(string, json.RawMessage) (any, error)) {
				f.answerNodeLoopback(devicewire.MethodResumeSessionOnce, fn)
			},
			List: func(rows ...proto.Session) { f.setSessions("box", rows...) },
			Answer: func() (int, string) {
				out := answerAsk(s, todo.ID, map[string]string{})
				return out.Code, out.Body.String()
			},
			Receipt: func() *agentdelivery.DecisionAnswerReceipt { return askOf(s, todo.ID).Answer },
			Blocked: func() bool {
				r := askOf(s, todo.ID).Answer
				return r != nil && (r.OwnershipBlocked || r.BindingPending || r.Delivery == decisionAnswerPending || r.Delivery == "verifying")
			},
			Restart: func() {
				s.stopSuperviseTimers()
				store.Mode = "none"
				s = newServiceOn(t, f, overrideDB(database, store))
				s.stopSuperviseTimers()
			},
			Fault: &store.WakeFault,
			SupervisorAnswer: func(t *testing.T) {
				deliveredSupervisorChoice(t, s, supervisorRef(), askOf(s, todo.ID).Options[1].Label, "agy-pending-answer")
			},
			SetLink: func(t *testing.T, session string, add bool) { setLink(t, todo.ID, session, add) },
			LinkState: func(session string) (time.Time, bool) {
				a, ok := ownerAnswerLink(todoNow(s, todo.ID), proto.Session{MachineID: "box", SessionID: session})
				return a.LinkedAt, ok && a.Active()
			},
			RollbackLink: func(session string, at time.Time) { s.rollbackResumeTodo(t.Context(), todo.ID, "box", session, at) },
			ServeHTTP:    s.ServeHTTP,
			TodoID:       todo.ID,
			OtherTask:    func(t *testing.T) string { return mustCreateTodo(t, t.Context(), s, "Other task", "").ID },
			SetTaskLink:  setLink,
			ClaimTaskLink: func(t *testing.T, id, sid string) {
				s.todos.writing.Lock()
				err := s.writeTodoAgentMembership(t.Context(), id, "box", sid, todo.Title, "/code/example", "agy", "", "manual", "", todoAgentLinkMode{})
				s.todos.writing.Unlock()
				mustDo(t, err)
			},
			StaleRelinkAttempt: func(t *testing.T, _ string, stopped proto.Session, mutate func()) error {
				stale := todoNow(s, todo.ID)
				mutate()
				_, _, err := s.resumeForOwnerAnswer(t.Context(), stale, stopped, "answer", nil, &ownerDecisionAnswer{})
				return err
			},
			SupervisorMessages: func() []string {
				wakeRound(s)
				drainQueuedDigest(t, s, f)
				var out []string
				for _, send := range assistantSendsTo(f, "conv1") {
					if text, _ := send["text"].(string); strings.Contains(text, "signal="+sigIdle) {
						out = append(out, text)
					}
				}
				return out
			},
			Retry: func() error { return s.deliverRecordedDecision(t.Context(), todo.ID, askOf(s, todo.ID).AskedAt) },
			Sweep: func() { s.replayPendingDecisionAnswers(t.Context(), 0) },
		}
	})
}
func TestRecordedDecisionAGYResumableOfflinePreparedEntersResume(t *testing.T) {
	const entity = "agy-188d8b74-0e65-4660-8392-be7c5d414db4"
	s, f := newQuietServiceTimed(t, nil, superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour})
	s.stopSuperviseTimers()
	todo := onBoxTask(t, s, entity, "conv1", false, "The change is reviewed")
	_, _, err := s.updateSupervision(t.Context(), todo.ID, func(v *Supervision) bool { v.State = todobook.ReviewPending; return true })
	mustDo(t, err)
	reviewTask(t, s, todo.ID, ryokanDecision())
	a := askOf(s, todo.ID)
	if a == nil {
		t.Fatal("no decision ask")
	}
	f.setSessions("box") // unlisted inventory on the first answer
	rec := answerAsk(s, todo.ID, map[string]string{})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("unlisted AGY answer: %d %s", rec.Code, rec.Body)
	}
	original := askOf(s, todo.ID).Answer
	if original == nil || !original.BindingPending || original.Resume.Required ||
		original.ProbeSession != entity || string(original.Resume.Entity) != entity ||
		original.ProbePhase != proto.SessionDeliveryPrepared || original.ProbeID == "" {
		t.Fatalf("unlisted AGY answer did not record direct prepared intent: %+v", original)
	}
	// The AGY target reappears offline with a resumable stop cause.
	stopped := proto.Session{MachineID: "box", SessionID: entity, Agent: "agy", Cwd: "/code/example",
		Status: proto.StatusOffline, Capabilities: &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopIdle}, UpdatedAt: time.Now()}
	f.setSessions("box", stopped)
	live := stopped
	live.Status, live.Capabilities = proto.StatusWorking, &proto.SessionCapabilities{Read: true, Terminal: true, Send: true, StopCause: proto.StopIdle}
	wakes, sends := 0, 0
	f.answerNodeLoopback(devicewire.MethodResumeSessionOnce, func(_ string, raw json.RawMessage) (any, error) {
		var p map[string]any
		if json.Unmarshal(raw, &p) != nil || p["resume_session_id"] != entity || p["resume_key"] == nil || p["prompt"] != nil {
			return nil, errors.New("unexpected resume request")
		}
		wakes++
		f.setSessions("box", live)
		return map[string]any{"session": live}, nil
	})
	f.answerNode(assistantwire.DeviceSessionSend, func(_ string, raw json.RawMessage) (any, error) {
		var p map[string]any
		if json.Unmarshal(raw, &p) != nil || p["session_id"] != entity || p["client_msg_id"] != original.ProbeID {
			return nil, errors.New("unexpected answer send")
		}
		sends++
		return proto.SessionSendReceipt{OK: true}, nil
	})
	if err := s.deliverRecordedDecision(t.Context(), todo.ID, a.AskedAt); err != nil {
		t.Fatalf("resumable offline retry: %v", err)
	}
	got := askOf(s, todo.ID).Answer
	if got == nil || got.Delivery != decisionAnswerSent || !got.Resume.Required || got.BindingPending ||
		got.ProbeID != original.ProbeID || wakes != 1 || sends != 1 {
		t.Fatalf("resumable AGY retry did not enter and settle owner-answer resume: receipt=%+v wakes=%d sends=%d",
			got, wakes, sends)
	}
}
func TestWriteDecisionIntentBindsInitialVerifyingReceipt(t *testing.T) {
	s, id, at := newTestService(t, healthHub()), "work-0000-0000", time.Now().UTC()
	acceptancetest.PutAll(s.accept, map[string]*acceptance.Ask{id: {AskedAt: at}})
	row := db.TodoDecisionRow{ID: "dec_initial", TodoID: id, AskID: decisionReceiptKey(at), Choice: "A", CreatedAt: at}
	r := agentdelivery.DecisionAnswerReceipt{Delivery: "verifying", Choice: row.Choice, Answer: row.Choice, RelayText: "relay", Observed: &row, DecisionAskedAt: at}
	mustDo(t, s.accept.Intend(context.Background(), id, at, nil, &r))
	other := r
	other.Choice = "other"
	if err := s.accept.Intend(context.Background(), id, at, nil, &other); !errors.Is(err, acceptance.ErrRoundOver) {
		t.Fatalf("different receipt allowed: %v", err)
	}
	bound := r
	bound.ProbeMachine, bound.ProbeSession, bound.ProbeID = "box", "s1", "msg-1"
	mustDo(t, s.accept.Intend(context.Background(), id, at, nil, &bound))
	if got := askOf(s, id).Answer; got == nil || got.ProbeID != "msg-1" {
		t.Fatalf("bound receipt = %+v", got)
	}
	if err := s.accept.Intend(context.Background(), id, at, nil, &bound); !errors.Is(err, acceptance.ErrRoundOver) {
		t.Fatalf("nil previous after bind allowed: %v", err)
	}
	prev := bound
	prev.ProbeID = "other"
	if err := s.accept.Intend(context.Background(), id, at, &prev, &bound); !errors.Is(err, acceptance.ErrRoundOver) {
		t.Fatalf("mismatched previous allowed: %v", err)
	}
}
