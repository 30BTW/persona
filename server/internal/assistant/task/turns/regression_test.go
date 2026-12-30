package turns

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// failPutStore fails every PutSetting until the test lets it through.
type failPutStore struct {
	*memStore
	fail atomic.Bool
}

func (s *failPutStore) PutSetting(ctx context.Context, key string, value any) error {
	if s.fail.Load() {
		return errors.New("store down")
	}
	return s.memStore.PutSetting(ctx, key, value)
}

// TestAbandonInboxEventOnlyDropsUnretried covers the first-delivery failure cleanup: a record the automatic resend
// already claimed (Retried) must survive the late error, the delete is one save, and a failed save rolls the map back.
func TestAbandonInboxEventOnlyDropsUnretried(t *testing.T) {
	ctx := context.Background()
	st := &failPutStore{memStore: newMemStore()}
	st.fail.Store(true)
	now := time.Unix(7000, 0).UTC()
	seedTurns(t, st.memStore, TaskTurnsDoc{Turns: map[string]TaskTurn{}, InboxEvents: map[string]TaskInboxEvent{
		"fresh":   {ID: "fresh", Todo: "todo", Machine: "m", Session: "s1", Prompt: "p1"},
		"retried": {ID: "retried", Todo: "todo", Machine: "m", Session: "s1", Prompt: "p2", Retried: true, RetryAt: now},
	}})
	b := newTestLedger(st)

	removed, err := b.AbandonInboxEvent(ctx, "fresh")
	if err == nil || removed {
		t.Fatalf("save failure: removed=%v err=%v, want false and the store error", removed, err)
	}
	b.mu.Lock()
	_, freshKept := b.doc.InboxEvents["fresh"]
	_, retriedKept := b.doc.InboxEvents["retried"]
	b.mu.Unlock()
	if !freshKept || !retriedKept {
		t.Fatalf("failed save did not roll the map back: fresh=%v retried=%v", freshKept, retriedKept)
	}

	st.fail.Store(false)
	removed, err = b.AbandonInboxEvent(ctx, "fresh")
	if err != nil || !removed {
		t.Fatalf("abandon fresh: removed=%v err=%v", removed, err)
	}
	if removed, err = b.AbandonInboxEvent(ctx, "fresh"); err != nil || removed {
		t.Fatalf("abandon missing: removed=%v err=%v, want false,nil", removed, err)
	}
	if removed, err = b.AbandonInboxEvent(ctx, "retried"); err != nil || removed {
		t.Fatalf("abandon retried: removed=%v err=%v, want false,nil", removed, err)
	}
	if !b.InboxUnhandled(ctx, "retried") {
		t.Fatal("the retried record was deleted by the late first-send error")
	}
	raw := st.getRaw(Key)
	if strings.Contains(string(raw), `"fresh"`) {
		t.Fatalf("the unretried record stayed in the stored document: %s", raw)
	}
	if !strings.Contains(string(raw), `"retried"`) {
		t.Fatalf("the retried record disappeared from the stored document: %s", raw)
	}
}

// TestRegisterSignalKeepsSession proves notification ingestion stores the source session.
func TestRegisterSignalKeepsSession(t *testing.T) {
	ctx := context.Background()
	st := newMemStore()
	work := time.Unix(5000, 0).UTC()
	seedTurns(t, st, TaskTurnsDoc{Turns: map[string]TaskTurn{"todo": {
		Machine: "m", Session: "s1", Key: "k1", State: Done, Work: work,
	}}})
	b := newTestLedger(st)
	if _, ok, _ := b.Lookup(ctx, "todo"); !ok { // loads the document, as startup does before signals arrive
		t.Fatal("seed turn missing")
	}

	told, held := b.RegisterSignal("todo", "", TurnSignal{
		Kind: supervisequeue.SigReview, Key: "review-1", Machine: "m", Session: "s2",
	})
	if told || held {
		t.Fatalf("first signal: told=%v held=%v, want false,false", told, held)
	}
	e, ok, _ := b.Lookup(ctx, "todo")
	if !ok || e.Signal == nil {
		t.Fatalf("signal missing: ok=%v %+v", ok, e)
	}
	if e.Signal.Session != "s2" || e.Signal.Machine != "m" {
		t.Fatalf("ingested signal lost its source: %+v", e.Signal)
	}
	if raw := string(st.getRaw(Key)); !strings.Contains(raw, `"session":"s2"`) {
		t.Fatalf("stored signal lacks session: %s", raw)
	}
}

// TestReplayCarriesSessionAndOnlyReleasesMatchingAgent proves the replay literal carries Session into the queued
// signal, and a same-machine two-agent release gate releases only the source session's held report.
func TestReplayCarriesSessionAndOnlyReleasesMatchingAgent(t *testing.T) {
	ctx := context.Background()
	st := newMemStore()
	work := time.Unix(5000, 0).UTC()
	sig := TurnSignal{Kind: supervisequeue.SigReview, Key: "review-1", Machine: "m", Session: "s1"}
	seedTurns(t, st, TaskTurnsDoc{Turns: map[string]TaskTurn{"todo": {
		Machine: "m", Session: "s1", Key: "k1", State: Done, Work: work, Signal: &sig,
	}}})
	b := newTestLedger(st)
	expected, ok, _ := b.Lookup(ctx, "todo")
	if !ok {
		t.Fatal("seed turn missing")
	}

	var queued TurnSignal
	b.Replay("todo", expected, nil, func(n TurnSignal, _ string, _ string, _ []UnlinkedPane) { queued = n })
	if queued.Session != "s1" || queued.Machine != "m" {
		t.Fatalf("replayed signal lost source: %+v", queued)
	}

	type heldReport struct {
		todo, machine, session string
		notBefore              time.Time
	}
	now := time.Unix(8000, 0).UTC()
	pending := map[string]heldReport{
		"a": {todo: "todo", machine: "m", session: "s1", notBefore: now},
		"b": {todo: "todo", machine: "m", session: "s2", notBefore: now},
	}
	scope := supervisequeue.NewReportReleaseScope(true, 2, "m", "s1")
	ids := supervisequeue.ReleaseHeldReports(pending, "todo", true, scope, queued.Machine, queued.Session,
		func(h heldReport) (bool, string, string, string, time.Time) {
			return true, h.todo, h.machine, h.session, h.notBefore
		},
		func(h heldReport) heldReport { h.notBefore = time.Time{}; return h })
	if len(ids) != 1 || ids[0] != "a" {
		t.Fatalf("released ids = %v, want only the matching session's report", ids)
	}
	if pending["b"].notBefore.IsZero() {
		t.Fatal("the other agent's held report was released")
	}
}

// TestJudgeExhaustionSentinelAndClippedError checks the shared sentinel identity after exhaustion, the reconstructed
// Cause error, and single-line truncation of a multiline provider error.
func TestJudgeExhaustionSentinelAndClippedError(t *testing.T) {
	ctx := context.Background()
	st := newMemStore()
	work := time.Unix(6000, 0).UTC()
	seedTurns(t, st, TaskTurnsDoc{Turns: map[string]TaskTurn{"todo": {
		Machine: "m", Session: "s1", Key: "k1", State: Done, Work: work,
	}}})
	b := newTestLedger(st)
	multiline := strings.Repeat("x", 400) + "\nsecond line with a lot of detail " + strings.Repeat("y", 400)

	var exhausted error
	for i := 1; i <= TaskDoneDeferredRetries+1; i++ {
		deferred, err := b.DeferJudgment(ctx, "todo", true, work, errors.New(multiline))
		if i <= TaskDoneDeferredRetries {
			if !deferred || err != nil {
				t.Fatalf("attempt %d: deferred=%v err=%v, want true,nil", i, deferred, err)
			}
			continue
		}
		if deferred || !errors.Is(err, ErrTaskDoneJudgeExhausted) {
			t.Fatalf("exhaustion: deferred=%v err=%v, want false wrapping the shared sentinel", deferred, err)
		}
		exhausted = err
	}
	if exhausted == nil {
		t.Fatal("exhaustion error was not returned")
	}
	e, ok, _ := b.Lookup(ctx, "todo")
	if !ok {
		t.Fatal("turn missing")
	}
	if strings.ContainsAny(e.JudgeError, "\n\r") || utf8.RuneCountInString(e.JudgeError) > 301 {
		t.Fatalf("JudgeError must be one line clipped to 300 runes plus ellipsis, got %d runes: %q", utf8.RuneCountInString(e.JudgeError), e.JudgeError)
	}

	// The error rebuilt from the saved judgment history keeps the sentinel identity.
	_, stored := b.RecordJudgment(ctx, "todo", true, TaskDoneCheck{Verdict: "done"}, exhausted, "")
	if !stored {
		t.Fatal("exhausted judgment was not stored")
	}
	e, _, _ = b.Lookup(ctx, "todo")
	if e.Judged == nil {
		t.Fatal("judgment missing")
	}
	if cause := e.Judged.Cause(); cause == nil || !errors.Is(cause, ErrTaskDoneJudgeExhausted) {
		t.Fatalf("reconstructed cause %v does not identify the exhausted sentinel", cause)
	}
}

// TestDeliveryVerificationChecksJSONSemantics pins nil / empty / non-empty slice semantics through the judgment clone:
// an empty non-nil slice must stay [] rather than becoming null.
func TestDeliveryVerificationChecksJSONSemantics(t *testing.T) {
	for _, tc := range []struct {
		name   string
		checks []assistantwire.DeliveryCheck
		want   string
	}{
		{name: "nil", checks: nil, want: `"checks":null`},
		{name: "empty", checks: []assistantwire.DeliveryCheck{}, want: `"checks":[]`},
		{name: "nonempty", checks: []assistantwire.DeliveryCheck{{Kind: "test", Status: "met", Reason: "r"}}, want: `"checks":[`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cloned := cloneCheck(TaskDoneCheck{DeliveryVerification: &assistantwire.DeliveryVerification{Checks: tc.checks}})
			raw, err := json.Marshal(cloned)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(raw), tc.want) {
				t.Fatalf("marshalled check %s does not contain %s: %s", raw, tc.want, raw)
			}
			if tc.name == "nonempty" && strings.Count(string(raw), `"kind":"test"`) != 1 {
				t.Fatalf("check item lost on clone: %s", raw)
			}
		})
	}
}

// TestReplaceDeferredRejectsSameContentNewSignal proves a new signal object with identical content is not the
// snapshot's signal: replacement of the deferred action is refused until the caller re-reads the ledger, and the
// successful replacement result carries the new action.
func TestReplaceDeferredRejectsSameContentNewSignal(t *testing.T) {
	ctx := context.Background()
	st := newMemStore()
	work := time.Unix(6100, 0).UTC()
	oldSignal := &TurnSignal{Kind: supervisequeue.SigReview, Key: "review-1", Machine: "m", Session: "s1", Recipient: "boss"}
	seedTurns(t, st, TaskTurnsDoc{Turns: map[string]TaskTurn{"todo": {
		Machine: "m", Session: "s1", Key: "k1", State: Done, Work: work,
		Judged: &TurnJudged{At: time.Unix(6200, 0).UTC(), Check: TaskDoneCheck{Verdict: "done"}},
		Signal: oldSignal,
	}}})
	b := newTestLedger(st)
	expected, ok, _ := b.Lookup(ctx, "todo")
	if !ok {
		t.Fatal("seed turn missing")
	}

	// Another writer replaces the signal with a fresh object carrying the same content.
	b.mu.Lock()
	cur := b.doc.Turns["todo"]
	cur.Signal = &TurnSignal{Kind: oldSignal.Kind, Key: oldSignal.Key, Machine: oldSignal.Machine,
		Session: oldSignal.Session, Recipient: oldSignal.Recipient}
	b.doc.Turns["todo"] = cur
	b.mu.Unlock()

	d := assistantwire.DeferredTaskAction{ResultID: "result-1", Parent: "boss"}
	if _, err := b.ReplaceDeferred(ctx, "todo", expected, d, false); !errors.Is(err, taskapp.ErrTaskResultChanged) {
		t.Fatalf("same-content new signal was treated as the old one: err=%v", err)
	}

	current, ok, _ := b.Lookup(ctx, "todo")
	if !ok {
		t.Fatal("reload missing turn")
	}
	out, err := b.ReplaceDeferred(ctx, "todo", current, d, false)
	if err != nil {
		t.Fatalf("re-read snapshot replacement failed: %v", err)
	}
	if out.DeferredAction() == nil || out.DeferredAction().ResultID != "result-1" {
		t.Fatalf("replacement result did not carry the new action: %+v", out)
	}
}

// oldTurnsDocBytes is the fixed on-disk spelling of a pre-refactor document. It is hand-written JSON, never generated
// from the current structs, so a renamed tag or dropped session field fails compatibility.
const oldTurnsDocBytes = `{
  "since": "2026-01-01T00:00:00Z",
  "turns": {
    "todo_old": {
      "machine": "box",
      "session": "s1",
      "key": "turn-1",
      "state": "done",
      "work": "2026-01-02T00:00:00Z",
      "at": "2026-01-02T00:01:00Z",
      "signal": {
        "kind": "review",
        "key": "review-key",
        "machine": "box",
        "session": "s1",
        "recipient": "box/boss",
        "judged": true
      }
    }
  },
  "agent_directives": {
    "todo_old": [
      {"machine": "box", "session": "s1", "at": "2026-01-02T00:02:00Z"}
    ]
  }
}`

// TestOldDocumentBytesKeepSessionAndDirectives loads a fixed old-format document and saves it without losing fields.
func TestOldDocumentBytesKeepSessionAndDirectives(t *testing.T) {
	ctx := context.Background()
	st := newMemStore()
	st.putRaw(Key, []byte(oldTurnsDocBytes))
	b := newTestLedger(st)

	e, ok, _ := b.Lookup(ctx, "todo_old")
	if !ok {
		t.Fatal("old document did not load")
	}
	if e.Signal == nil || e.Signal.Session != "s1" || e.Signal.Key != "review-key" || e.Signal.Recipient != "box/boss" {
		t.Fatalf("old signal fields lost: %+v", e.Signal)
	}
	agent := supervisequeue.NewTurnAgent("box", "s1")
	wantAt := time.Date(2026, 1, 2, 0, 2, 0, 0, time.UTC)
	if at := b.doc.AgentDirectives["todo_old"].At(agent); !at.Equal(wantAt) {
		t.Fatalf("old agent directive not decoded: %v want %v", at, wantAt)
	}

	if err := b.saveLocked(ctx); err != nil {
		t.Fatal(err)
	}
	raw := string(st.getRaw(Key))
	for _, want := range []string{`"session":"s1"`, `"agent_directives"`, `"recipient":"box/boss"`} {
		if !strings.Contains(raw, want) {
			t.Fatalf("saved old document lost %s: %s", want, raw)
		}
	}
}
