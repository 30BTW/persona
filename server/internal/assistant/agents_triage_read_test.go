//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// What triage reads of a session (agents_triage.go triageRead, #8132): a turn once, and nothing that would start a
// stopped agent. An engine that lets idle agents go (Paseo) loads one to answer for its items, which relaunches its
// provider's process; with a triage model that kept failing, every retry read the turn again.

func triageCalls(f *fakeHub) []modelCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]modelCall(nil), f.triageAsked...)
}

func setTriageAnswer(f *fakeHub, answer string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.triage = answer
}

// Backfill retries a failed model call even after the user reads the turn. Only a failed read is repeated.
func TestTriageRetryReadsTheTurnOnce(t *testing.T) {
	s, f := workService(t)
	f.items = []proto.Item{
		{Seq: 1, ID: "1#0", Kind: proto.KindText, Role: "user", Text: "把登录修好"},
		{Seq: 2, ID: "2#0", Kind: proto.KindText, Role: "assistant", Text: "修好了，测试都过了"},
	}
	f.itemsFail = 1 // the node does not answer the first read
	c := stopped("s1", "修好了")
	c.UpdatedAt = time.Now().Add(-time.Hour)
	f.setSessions("box", c)
	triage(t, s, "s1") // no model answer: it fails
	if _, ok := s.workEntry([2]string{"box", "s1"}); ok {
		t.Fatal("a turn whose model call failed was triaged")
	}
	if n, asked := itemReads(f), triageCalls(f); n != 1 || len(asked) != 1 {
		t.Fatalf("first attempt: %d reads, %d model calls", n, len(asked))
	}
	triage(t, s, "s1")
	if n := itemReads(f); n != 2 {
		t.Fatalf("a read that failed is read again: %d reads, want 2", n)
	}
	setTriageAnswer(f, `{"phase":"done","line":"登录修好了"}`)
	c.State = proto.StateIdle
	f.setSessions("box", c)
	s.backfillWork(t.Context(), s.newWorkView(t.Context()), time.Now().Add(workRetryTriage))
	waitForTriage(t, s, c.SessionID)
	if n := itemReads(f); n != 2 {
		t.Fatalf("the retry read the turn again: %d reads, want 2", n)
	}
	asked := triageCalls(f)
	if len(asked) != 3 || !strings.Contains(asked[2].User, "修好了，测试都过了") || !strings.Contains(asked[2].User, "把登录修好") {
		t.Fatalf("the retry did not judge the turn read before: %+v", asked)
	}
	if e := entryOf(t, s, "s1"); e.Work.Phase != proto.WorkDone {
		t.Fatalf("work %+v", e.Work)
	}
	s.work.mu.Lock()
	kept := s.work.tried[[2]string{"box", "s1"}].read
	s.work.mu.Unlock()
	if kept != nil {
		t.Fatal("a triaged turn is not tried again: its read is not kept")
	}

	next := stopped("s1", "又改了一处")
	next.UpdatedAt = time.Now()
	f.setSessions("box", next)
	triage(t, s, "s1")
	if n := itemReads(f); n != 3 {
		t.Fatalf("the next turn: %d reads, want 3", n)
	}
}

// A retry of a failed model call that cannot read the to-dos leaves the read turn retryable (#48557): the failed
// attempt stays in memory and backfill retries after the cooldown once the to-dos can be read again.
func TestTriageIdleRetryKeepsModelFailureAfterTodoReadError(t *testing.T) {
	ctx := t.Context()
	f, st := newFakeHub(), &restoredTodoCIStore{}
	c := stopped("s1", "修好了")
	c.UpdatedAt = time.Now().Add(-time.Hour)
	f.setSessions("box", c)
	s := newServiceOn(t, f, st)
	if err := s.putTriageSwitches(ctx, TriageSwitches{Enabled: true, Wake: true}); err != nil {
		t.Fatal(err)
	}
	key := [2]string{"box", "s1"}
	triage(t, s, "s1") // no model answer: the model call fails
	if _, ok := s.workEntry(key); ok {
		t.Fatal("a turn whose model call failed was triaged")
	}
	s.work.mu.Lock()
	tried := s.work.tried[key]
	s.work.mu.Unlock()
	if !tried.modelFailed || len(triageCalls(f)) != 1 {
		t.Fatalf("failed attempt: modelFailed=%v, %d model calls", tried.modelFailed, len(triageCalls(f)))
	}
	// The user reads the turn: it becomes idle, and backfill still retries the same turn's failed model triage.
	setTriageAnswer(f, `{"phase":"done","line":"登录修好了"}`)
	c.State = proto.StateIdle
	f.setSessions("box", c)
	// The to-dos cannot be read during the retry: the attempt exits without saving a result.
	st.failTodo.Store(true)
	s.todos.mu.Lock()
	s.todos.loaded = false
	s.todos.mu.Unlock()
	s.work.mu.Lock()
	tried.at = time.Now().Add(-workRetryTriage - time.Second)
	s.work.tried[key] = tried
	s.work.mu.Unlock()
	triage(t, s, "s1")
	if _, ok := s.workEntry(key); ok {
		t.Fatal("a result was saved while the to-dos could not be read")
	}
	s.work.mu.Lock()
	kept := s.work.tried[key]
	s.work.mu.Unlock()
	if !kept.modelFailed {
		t.Fatal("the to-do read failure cleared the model-failure marker")
	}
	if got := len(triageCalls(f)); got != 1 {
		t.Fatalf("the model was called during the failed retry: %d calls", got)
	}
	// The ten-minute cooldown still holds: backfill does not retry before it elapses.
	s.backfillWork(ctx, s.newWorkView(ctx), time.Now())
	if got := len(triageCalls(f)); got != 1 {
		t.Fatalf("retried before the cooldown: %d calls", got)
	}
	// After the cooldown, with the to-dos readable, backfill saves the retry and clears the marker.
	st.failTodo.Store(false)
	s.work.mu.Lock()
	kept.at = time.Now().Add(-workRetryTriage - time.Second)
	s.work.tried[key] = kept
	s.work.mu.Unlock()
	s.backfillWork(ctx, s.newWorkView(ctx), time.Now())
	waitForTriage(t, s, "s1")
	if e := entryOf(t, s, "s1"); e.Work.Phase != proto.WorkDone {
		t.Fatalf("work %+v", e.Work)
	}
	s.work.mu.Lock()
	cleared := s.work.tried[key].modelFailed
	s.work.mu.Unlock()
	if cleared {
		t.Fatal("a successful triage kept the model-failure marker")
	}
}

// Triage never has a stopped agent started to read its turn. A session not running is not triaged; a read its runtime
// refuses because it would start the agent (not_loaded: Paseo loads an agent it let go to answer for its items) counts
// as read with nothing in it: the row's last words stand in for the reply, and the retry asks the node nothing.
func TestTriageStartsNoStoppedAgent(t *testing.T) {
	s, f := workService(t)
	off := stopped("s1", "做完了")
	off.Status, off.State = proto.StatusOffline, proto.StateOffline
	f.setSessions("box", off)
	triage(t, s, "s1")
	if n, asked := itemReads(f), triageCalls(f); n != 0 || len(asked) != 0 {
		t.Fatalf("a session not running: %d reads, %d model calls", n, len(asked))
	}

	f.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) {
		return nil, &rpc.Error{Code: proto.CodeNotLoaded, Message: "reading it would start the agent"}
	})
	f.setSessions("box", stopped("s2", "部署完了，等你确认"))
	triage(t, s, "s2") // no model answer: it fails
	asked := triageCalls(f)
	if n := itemReads(f); n != 1 || len(asked) != 1 || !strings.Contains(asked[0].User, "部署完了，等你确认") {
		t.Fatalf("a refused read: %d reads, the model asked %+v", n, asked)
	}
	setTriageAnswer(f, `{"phase":"done","line":"部署完了"}`)
	triage(t, s, "s2")
	if n := itemReads(f); n != 1 {
		t.Fatalf("the retry asked the node again: %d reads", n)
	}
	if e := entryOf(t, s, "s2"); e.Work.Phase != proto.WorkDone {
		t.Fatalf("work %+v", e.Work)
	}
}
