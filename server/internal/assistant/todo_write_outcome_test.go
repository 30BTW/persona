//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/testkit/decisionrelay"
)

// What a to-do's write that failed did with the owner's words (todo_write_outcome.go, #10465): the shared cases of
// spec/fixtures/todo-writes replayed against the conversation route and the asks route, the accept route's answer in
// doubt, and how each kind of error reads. All names and texts are made up.

// writeFailStore is a database whose writes after a to-do's words went out can be made to fail: the conversation's
// routed item, or the decision the words answer (InsertTodoDecision answers so for a to-do deleted meanwhile); and
// whose deletion ledger can mark a session deleted once deletedAfter says so (the node took a send to it meanwhile).
type writeFailStore struct {
	DB                       *db.DB
	failRouted, failDecision atomic.Bool
	deletedAfter             atomic.Pointer[func(session string) bool]
}

func (s *writeFailStore) ConversationDeletion(ctx context.Context, machine, session string) (json.RawMessage, bool, error) {
	if after := s.deletedAfter.Load(); after != nil && (*after)(session) {
		raw, err := json.Marshal(deletedConversation{Machine: machine, ID: session, At: time.Now().UTC()})
		return raw, true, err
	}
	return s.DB.ConversationDeletion(ctx, machine, session)
}

func (s *writeFailStore) AppendFeed(ctx context.Context, r db.FeedRow) error {
	if s.failRouted.Load() && r.Kind == feedRouted {
		return errors.New("the feed could not be written")
	}
	return s.DB.AppendFeed(ctx, r)
}

func (s *writeFailStore) CommitTodoDecisionAnswer(ctx context.Context, r db.TodoDecisionRow, a any) (db.TodoDecisionRow, bool, error) {
	if s.failDecision.Load() {
		return r, false, db.ErrTodoNotFound
	}
	return s.DB.CommitTodoDecisionAnswer(ctx, r, a)
}

// writeScene sets up what (spec/fixtures/todo-writes/README.md "Scenes") for a write on route, and posts it with
// answer: the manager's reply.
func writeScene(t *testing.T, route, what string, answer json.RawMessage) *httptest.ResponseRecorder {
	t.Helper()
	st := &writeFailStore{DB: todoTestDB(t)}
	s, f, todo := newDecisionAnswerServiceOn(t, overrideDB(st.DB, st))
	path, body := "/api/v1/assistant/conversations/conv1/route", `{"todo_id":"`+todo.ID+`","text":"Book the earlier train"}`
	a := todo.Agents[0]
	if route == "message" { // its Agent works on it
		f.setSessions(a.MachineID, proto.Session{SessionID: a.SessionID, MachineID: a.MachineID, Cwd: a.Cwd, Agent: "claude",
			Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: time.Now()})
	}
	if route == "answer" {
		askRyokanDecision(t, s, f, todo.ID)
		round := viewRound(t, s, todo.ID, askDecisionPrefix)
		if what == "round_over" {
			at, _ := time.Parse(timeKeyLayout, round)
			round = at.Add(-time.Hour).Format(timeKeyLayout) // an earlier round's, from a screen that is behind
		}
		id := todo.ID
		if what == "no_such_todo" {
			id = "todo_gone"
		}
		path, body = "/api/v1/todos/"+id+"/asks/"+askDecisionPrefix+round+"/answer", string(answer)
	}
	stopped := func() { // the task's Agent stops: the node lists it read-only
		f.setSessions(a.MachineID, proto.Session{SessionID: a.SessionID, MachineID: a.MachineID, Cwd: a.Cwd, Agent: "claude",
			Status: proto.StatusOffline, State: proto.StateOffline, UpdatedAt: time.Now(),
			Capabilities: &proto.SessionCapabilities{Read: true, Terminal: true}, ReadOnlyReason: "stopped"})
	}
	switch what {
	case "taken", "round_over", "no_such_todo":
	case "no_agent":
		f.setSessions(a.MachineID)
	case "not_this_conversation":
		path = "/api/v1/assistant/conversations/conv_other/route"
	case "refused":
		failSends(f, &rpc.Error{Code: "input_draft", Message: "the input box has a draft",
			Data: json.RawMessage(`{"delivered":"none","draft":"half a line"}`)})
	case "not_sent":
		failSends(f, rpc.NotSent(errors.New("the link closed before the request went out")))
	case "in_doubt":
		failSends(f, context.DeadlineExceeded)
	case "node_not_sure":
		failSends(f, &rpc.Error{Message: "typing stopped part way", Data: json.RawMessage(`{"delivered":"unknown"}`)})
	case "start_in_doubt", "start_refused":
		stopped()
		f.mu.Lock()
		f.failStart = context.DeadlineExceeded
		if what == "start_refused" {
			f.failStart = rpc.NotSent(errors.New("launcher not found"))
		}
		f.mu.Unlock()
	case "typed_then_not_kept":
		st.failRouted.Store(true)
	case "start_then_not_kept":
		stopped()
		st.failRouted.Store(true)
	case "typed_then_gone":
		st.failDecision.Store(true)
	case "typed_then_deleted": // the Agent's conversation is marked deleted once the node has the message
		after := func(session string) bool {
			f.mu.Lock()
			defer f.mu.Unlock()
			return session == a.SessionID && slices.ContainsFunc(f.agentSent, func(p map[string]any) bool { return p["session_id"] == session })
		}
		st.deletedAfter.Store(&after)
	default:
		t.Fatalf("no scene %q", what)
	}
	calls := func() (sends, starts int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, c := range f.calls {
			switch c.Method {
			case DeviceSessionSend:
				sends++
			case DeviceSessionStart:
				starts++
			}
		}
		return sends, starts
	}
	sends, starts := calls()
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("POST", path, strings.NewReader(body)))
	s.waitWorkEvents() // do not let the next case's database truncate an event still in flight
	// The scene happened, not another refusal on the way: the manager called the node's send, or a new Agent's start,
	// or neither.
	nowSends, nowStarts := calls()
	start := what == "start_in_doubt" || what == "start_refused" || what == "start_then_not_kept"
	neither := slices.Contains([]string{"no_agent", "not_this_conversation", "round_over", "no_such_todo", "typed_then_gone"}, what)
	want := [2]bool{!start && !neither, start}
	if got := [2]bool{nowSends > sends, nowStarts > starts}; got != want {
		t.Fatalf("%s: sent %v, started %v; want sent %v, started %v: %d %s", what, got[0], got[1], want[0], want[1], rec.Code, rec.Body)
	}
	return rec
}

// Every case of spec/fixtures/todo-writes: the status, the code and what delivered says, and for words that may be
// with the Agent, that it is never retryable and its words say so in place of the refusal's (the refusal is the detail).
func TestTodoWriteOutcomeFixtures(t *testing.T) {
	for _, c := range decisionrelay.Outcomes(t) {
		t.Run(c.Name, func(t *testing.T) {
			rec := writeScene(t, c.Input.Route, c.Input.What, c.Input.Answer)
			var reply map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
				t.Fatalf("reply %d: %s", rec.Code, rec.Body)
			}
			got, _ := reply["delivered"].(string)
			if rec.Code != c.Expected.Status || got != c.Expected.Delivered || c.Expected.Code != "" && reply["code"] != c.Expected.Code ||
				(reply["recorded"] == true) != c.Expected.Recorded || (got == "pending") != (reply["delivery_ref"] != nil && reply["delivery_ref"] != "") {
				t.Fatalf("%d %s, want %d code %q delivered %q recorded %v", rec.Code, rec.Body, c.Expected.Status, c.Expected.Code, c.Expected.Delivered, c.Expected.Recorded)
			}
			if c.Expected.Code != codeSendInDoubt {
				return
			}
			keys := routeInDoubtKeys
			if c.Input.Route == "answer" {
				keys = answerInDoubtKeys
			}
			if reply["retryable"] != false || reply["error"] != i18n.T(i18n.En, keys[got]) || reply["detail"] == "" {
				t.Fatalf("in doubt: %s", rec.Body)
			}
		})
	}
}

// The accept route answers words that may be with the Agent as the asks route does (502 send_in_doubt), never
// "nothing was changed"; a send that failed for a reason the hub cannot tell stays 502 accept_not_taken, saying
// delivered "none", and a node's refusal 423. Either way the decision still waits: the button works again. (A send
// that never went out is recorded for the supervisor instead: TestDecisionWithoutLiveAgentIsRecordedForSupervisor.)
func TestAcceptRouteSaysWhatItTyped(t *testing.T) {
	for _, c := range []struct {
		name     string
		fail     error
		option   string
		status   int
		code     string
		recorded bool
	}{
		{"the recommendation in doubt", context.DeadlineExceeded, "", http.StatusAccepted, "", true},
		{"an option in doubt", rpc.ErrClosed, "Kaede", http.StatusAccepted, "", true},
		{"the node not sure", &rpc.Error{Code: "peer_unconfirmed", Message: "the inbox read it",
			Data: json.RawMessage(`{"delivered":"unknown"}`)}, "Kaede", http.StatusAccepted, "", true},
		{"failed, nothing typed", errors.New("the link dropped"), "Kaede", http.StatusAccepted, "", true},
		{"refused by the node", &rpc.Error{Code: "dialog_open", Message: "a dialog is open"}, "", http.StatusLocked, "dialog_open", true},
		{"refused with a code it does not word", &rpc.Error{Code: "held_full", Message: "too many held"}, "Kaede",
			http.StatusLocked, "held_full", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, f, todo := newDecisionAnswerServiceOn(t, todoTestDB(t))
			askRyokanDecision(t, s, f, todo.ID)
			failSends(f, c.fail)
			body := map[string]string{}
			if c.option != "" {
				body["option"] = c.option
			}
			rec := answerAsk(s, todo.ID, body)
			var reply map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil || rec.Code != c.status {
				t.Fatalf("%d %s, want %d", rec.Code, rec.Body, c.status)
			}
			if c.code != "" && reply["code"] != c.code {
				t.Fatalf("code: %s", rec.Body)
			}
			if c.recorded {
				if reply["recorded"] == true {
					// 423 carries it explicitly; 202 is itself the recorded receipt.
				} else if c.status != http.StatusAccepted || reply["delivered"] != "pending" {
					t.Fatalf("not a recorded pending reply: %s", rec.Body)
				}
				if got := askOf(s, todo.ID); got == nil || got.AcceptedAt.IsZero() || got.Answer == nil {
					t.Fatalf("answer was not recorded: %+v", got)
				}
				if state := todoNow(s, todo.ID).Supervision.State; state == todobook.ReviewNeedsUser {
					t.Fatal("supervision still needs_user")
				}
			}
			s.waitWorkEvents()
		})
	}
}

// How each kind of failure reads: yes once the words went out and what followed failed, whatever that was; unknown
// for a send or a start whose answer never came (a deadline or a dropped link, in its words only too) or that the node
// is not sure of; none for the rest, a send that never left, an offline computer and a node's refusal included.
func TestWriteDeliveredReadsEachKind(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{wordsSent{errors.New("the feed could not be written")}, "yes"},
		{wordsSent{db.ErrTodoNotFound}, "yes"},
		{wordsSent{context.DeadlineExceeded}, "yes"},
		// The node answered OK, then Service.call's own check or its decoding failed: the words are with the Agent.
		{afterNodeWrite(DeviceSessionSend, errors.New("the conversation was deleted meanwhile")), "yes"},
		{&uncertainTaskStart{cause: afterNodeWrite(DeviceSessionStart, errors.New("unexpected end of JSON input"))}, "yes"},
		{&uncertainTaskStart{cause: context.DeadlineExceeded}, "unknown"},      // a new Agent's start that never answered
		{beforeNodeWrite(DeviceSessionSend, context.DeadlineExceeded), "none"}, // its wait ran out before it went out
		{context.DeadlineExceeded, "unknown"},
		{context.Canceled, "unknown"},
		{rpc.ErrClosed, "unknown"},
		{&rpc.Error{Message: rpc.ErrClosed.Error()}, "unknown"},
		{&rpc.Error{Message: context.DeadlineExceeded.Error()}, "unknown"}, // a deadline past the bus: its words only
		{io.ErrUnexpectedEOF, "unknown"},
		{rpc.NotSent(rpc.ErrClosed), "none"},
		{fmt.Errorf("box: %w", apierr.ErrOffline), "none"},
		{&rpc.Error{Code: "peer_unconfirmed", Data: json.RawMessage(`{"delivered":"unknown"}`)}, "unknown"},
		{rpc.NotSent(context.DeadlineExceeded), "none"},
		{&rpc.Error{Code: "input_draft", Data: json.RawMessage(`{"delivered":"none"}`)}, "none"},
		{machineOffline("box"), "none"},
		{agentUnavailable("assistant-tasks.route_no_agent"), "none"},
		{i18n.Err("assistant-tasks.route_starting"), "none"},
		// A message that waited for a new Agent's start in doubt, and typed nothing itself (#11274).
		{i18n.Err("assistant-tasks.route_waited_unconfirmed"), "none"},
		{db.ErrTodoCompleted, "none"},
		{acceptance.ErrStore, "none"},
		{fmt.Errorf("%w: %w", acceptance.ErrStore, context.DeadlineExceeded), "none"}, // a save that timed out sent nothing
	} {
		if got := writeDelivered(c.err); got != c.want {
			t.Errorf("%v: %s, want %s", c.err, got, c.want)
		}
	}
}

// The conversation route answering a decision says what the asks route says of a recorded answer (#25289): one whose
// send is in doubt is answered 200 with delivered pending and its delivery_ref, which the hub keeps unknown until the
// manager settles it; one the Agent's computer refused, typing nothing, is this route's 409 with the node's code,
// delivered none and recorded.
func TestConversationRouteAnswerRecordedSaysPendingOrRefused(t *testing.T) {
	for _, c := range []struct {
		name string
		fail error
		code int
		want map[string]any
	}{
		{"in doubt", context.DeadlineExceeded, http.StatusOK, map[string]any{"delivered": "pending"}},
		{"refused", &rpc.Error{Code: "dialog_open", Message: "a dialog is open"}, http.StatusConflict,
			map[string]any{"code": "dialog_open", "delivered": "none", "recorded": true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := &writeFailStore{DB: todoTestDB(t)}
			s, f, todo := newDecisionAnswerServiceOn(t, overrideDB(st.DB, st))
			askRyokanDecision(t, s, f, todo.ID)
			round := viewRound(t, s, todo.ID, askDecisionPrefix)
			failSends(f, c.fail)
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/assistant/conversations/conv1/route",
				strings.NewReader(`{"todo_id":"`+todo.ID+`","text":"Ryokan Hanami, please","asked_at":"`+round+`"}`)))
			s.waitWorkEvents()
			var reply map[string]any
			if json.Unmarshal(rec.Body.Bytes(), &reply) != nil || rec.Code != c.code {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			for key, want := range c.want {
				if reply[key] != want {
					t.Fatalf("%s = %v, want %v: %s", key, reply[key], want, rec.Body)
				}
			}
			at, _ := time.Parse(timeKeyLayout, round)
			if ref := agentdelivery.SendKey(todo.ID, at); c.want["delivered"] == "pending" && reply["delivery_ref"] != ref {
				t.Fatalf("delivery_ref %v, want %q", reply["delivery_ref"], ref)
			}
		})
	}
}

// The conversation route answering a decision (asked_at) records the decision before sending (#24952), so a decision
// insert failure sends nothing; an in-doubt write error on that route still words its doubt as an answer's.
func TestConversationRouteAnswerInDoubtSaysAnAnswer(t *testing.T) {
	st := &writeFailStore{DB: todoTestDB(t)}
	s, f, todo := newDecisionAnswerServiceOn(t, overrideDB(st.DB, st))
	askRyokanDecision(t, s, f, todo.ID)
	round, sent := viewRound(t, s, todo.ID, askDecisionPrefix), len(sentToAgent(f))
	st.failDecision.Store(true)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/assistant/conversations/conv1/route",
		strings.NewReader(`{"todo_id":"`+todo.ID+`","text":"Ryokan Hanami, please","asked_at":"`+round+`"}`)))
	s.waitWorkEvents()
	var reply map[string]any
	if json.Unmarshal(rec.Body.Bytes(), &reply) != nil || rec.Code != http.StatusConflict || reply["code"] != "conflict" ||
		reply["delivered"] != "none" || len(sentToAgent(f)) != sent {
		t.Fatalf("failed decision record sent or returned wrong status: %d %s (sends=%d)", rec.Code, rec.Body, len(sentToAgent(f))-sent)
	}
	inDoubt := httptest.NewRecorder()
	writeRouteError(inDoubt, wordsSent{db.ErrTodoNotFound}, answerInDoubtKeys)
	reply = nil
	if json.Unmarshal(inDoubt.Body.Bytes(), &reply) != nil || inDoubt.Code != http.StatusConflict || reply["code"] != codeSendInDoubt ||
		reply["delivered"] != "yes" || reply["error"] != i18n.T(i18n.En, answerInDoubtKeys["yes"]) {
		t.Fatalf("answer doubt wording: %d %s", inDoubt.Code, inDoubt.Body)
	}
}

// The Lark card and OK reply record an uncertain answer and say delivery is unconfirmed, rather than claiming the
// answer was not taken. Repeating the same round replays its receipt.
func TestLarkSaysTheRecommendationMayHaveArrived(t *testing.T) {
	needsLarkLayer(t)
	s, f, todo, _, notes := conclusionService(t, false)
	ctx := context.Background()
	waitsForReview(t, s, f, todo.ID, "Three ryokan fit the dates.")
	reviewTask(t, s, todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "verdict": "needs_user", "reason": "Which ryokan?", "recommend": "Ryokan Hanami"})
	a := askOf(s, todo.ID)
	failSends(f, context.DeadlineExceeded)
	pending := i18n.T(s.botLang(ctx), "assistant-reports.decision_chosen_pending_delivery", i18n.Args{"option": "Ryokan Hanami"})
	press := &botcard.CardAction{}
	press.Action.Value = map[string]any{"a": "accept", "id": todo.ID}
	if r := s.larkModule().Action(ctx, press, ""); r == nil || r.Toast == nil || r.Toast.Type != "success" || r.Toast.Content != pending {
		t.Fatalf("the Lark button: %+v, toast=%+v, want %q", r, r.Toast, pending)
	}
	s.acceptReply(ctx, "om_ok", "OK", false, a.MessageID)
	if n := notes(); len(n) == 0 || n[len(n)-1] != i18n.T(s.botLang(ctx), "assistant-feishu_cards.already_handled") {
		t.Fatalf("the repeated reply: %q", n)
	}
	if got := askOf(s, todo.ID); got.AcceptedAt.IsZero() || got.Answer == nil {
		t.Fatalf("answer not recorded: %+v", got)
	}
}

// The owner's answer is settled before delivery. A failed/uncertain send therefore neither revives the deadline default
// nor leaves the decision open; the durable receipt can be retried without a second decision row.
func TestOwnerOKInDoubtTakesNoDefaultAtTheDeadline(t *testing.T) {
	for _, fail := range []error{context.DeadlineExceeded, errors.New("the link dropped")} {
		s, f, todo, _, _ := conclusionService(t, false)
		waitsForReview(t, s, f, todo.ID, "Three ryokan fit the dates.")
		reviewTask(t, s, todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "verdict": "needs_user", "reason": "Which ryokan?", "recommend": "Ryokan Hanami",
			"deadline": "2h", "reversible": true})
		failSends(f, fail)
		result, err := s.acceptTry(context.Background(), todo.ID, "")
		if !result.taken || err != nil || result.delivery != "pending" {
			t.Fatalf("recorded answer: %+v %v", result, err)
		}
		failSends(f, nil)
		before := len(sentToAgent(f))
		pastDeadline(t, s, todo.ID)
		s.sweepDecisionDeadlines(time.Now())
		if got := len(sentToAgent(f)) - before; got != 0 {
			t.Fatalf("deadline resent a settled answer: %d", got)
		}
	}
}

// The decision and supervision settle before the Agent send returns. An uncertain delivery leaves a pending receipt,
// not an open owner question; repeating the same round resumes delivery and keeps the same stable message id.
func TestAcceptRecommendationSettlesBeforeDeliveryAndRetriesTheReceipt(t *testing.T) {
	s, f, todo, _, _ := conclusionService(t, false)
	askRyokanDecision(t, s, f, todo.ID)

	inFlight := make(chan struct{})
	release := make(chan struct{})
	f.mu.Lock()
	f.beforeSend = func() {
		close(inFlight)
		<-release
	}
	f.failSend = context.DeadlineExceeded
	f.mu.Unlock()

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- answerAsk(s, todo.ID, map[string]string{}) }()
	<-inFlight
	if a := askOf(s, todo.ID); a == nil || a.AcceptedAt.IsZero() || a.Answer == nil {
		close(release)
		t.Fatalf("answer not committed while send is in flight: %+v", a)
	}
	if state := todoNow(s, todo.ID).Supervision.State; state == todobook.ReviewNeedsUser {
		close(release)
		t.Fatalf("supervision still needs_user while send is in flight")
	}
	close(release)
	rec := <-done
	if rec.Code != http.StatusAccepted {
		t.Fatalf("pending receipt: %d %s", rec.Code, rec.Body)
	}
	if got := listedAsk(t, s, todo.ID); got != nil {
		t.Fatalf("answered ask still listed: %+v", got)
	}
	intent := askOf(s, todo.ID).Answer
	if intent == nil || intent.ProbeID == "" {
		t.Fatalf("in-doubt recommendation lost its original target: %+v", intent)
	}
	failSends(f, nil)
	before := len(sentToAgent(f))
	if pending := answerAsk(s, todo.ID, map[string]string{}); pending.Code != http.StatusAccepted || len(sentToAgent(f)) != before {
		t.Fatalf("retry without receipt evidence: %d %s", pending.Code, pending.Body)
	}
	var methods []string
	for _, method := range []string{proto.MethodSessionEchoStatus, proto.MethodSessionSendUnseen} {
		f.answerNode(method, func(machine string, raw json.RawMessage) (any, error) {
			var p proto.SessionEchoParams
			if json.Unmarshal(raw, &p) != nil || machine != intent.ProbeMachine || string(p.SessionID) != intent.ProbeSession || string(p.ClientMsgID) != intent.ProbeID {
				return nil, errors.New("different recommendation recipient or key")
			}
			methods = append(methods, method)
			if method == proto.MethodSessionEchoStatus {
				return proto.SessionEchoStatus{State: proto.EchoKnownUnseen}, nil
			}
			return proto.SessionSendReceipt{OK: true}, nil
		})
	}
	retry := answerAsk(s, todo.ID, map[string]string{})
	if retry.Code != http.StatusOK {
		t.Fatalf("retry after cleared failure failed: %d %s", retry.Code, retry.Body)
	}
	if !slices.Equal(methods, []string{proto.MethodSessionEchoStatus, proto.MethodSessionSendUnseen}) {
		t.Fatalf("unexpected recommendation retry: %v", methods)
	}
	if a := askOf(s, todo.ID); a == nil || a.Answer.Delivery != decisionAnswerSent {
		t.Fatalf("delivery not confirmed: %+v", a)
	}
	s.waitWorkEvents()
}

func TestDecisionRelaySendsStableClientMsgIDAndReconcilesEchoSeen(t *testing.T) {
	decisionrelay.CheckDelivery(t, func(t *testing.T, scenario decisionrelay.Scenario) decisionrelay.Fixture {
		var s *Service
		var f *fakeHub
		var todo Todo
		if scenario == decisionrelay.Database {
			s, f, todo = newDecisionAnswerServiceOn(t, todoTestDB(t))
		} else {
			s, f, todo, _, _ = conclusionService(t, false)
		}
		if scenario == decisionrelay.Deadline {
			waitsForReview(t, s, f, todo.ID, "Three ryokan fit the dates.")
			reviewTask(t, s, todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "verdict": "needs_user", "reason": "Which ryokan?", "recommend": "Ryokan Hanami",
				"deadline": "2h", "reversible": true})
		} else {
			askRyokanDecision(t, s, f, todo.ID)
		}
		return decisionrelay.Fixture{
			Handler: s, TodoID: todo.ID, SessionID: todo.Agents[0].SessionID,
			DecisionPrefix: askDecisionPrefix, Pending: decisionAnswerPending,
			AnswerNode: func(method string, reply func(string, json.RawMessage) (any, error)) {
				f.answerNode(method, reply)
			},
			FailSends:   func(err error) { failSends(f, err) },
			SetSessions: f.setSessions,
			LinkBackup: func() error {
				return s.linkTodoAgent(context.Background(), todo.ID, "box", "s2", "Backup", "/code/app", "claude")
			},
			Round:     func() string { return viewRound(t, s, todo.ID, askDecisionPrefix) },
			Answer:    func(body map[string]string) *httptest.ResponseRecorder { return answerAsk(s, todo.ID, body) },
			ListedAsk: func() map[string]any { return listedAsk(t, s, todo.ID) },
			Ask: func() *decisionrelay.Ask {
				a := askOf(s, todo.ID)
				if a == nil {
					return nil
				}
				return &decisionrelay.Ask{AcceptedAt: a.AcceptedAt, Answer: a.Answer}
			},
			NeedsUser:      func() bool { return todoNow(s, todo.ID).Supervision.State == todobook.ReviewNeedsUser },
			WaitWorkEvents: s.waitWorkEvents,
		}
	})
}
