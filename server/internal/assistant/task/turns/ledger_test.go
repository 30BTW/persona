package turns

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// memStore is an in-memory roundbind.RoundStore that records the writes a test counts.
type memStore struct {
	mu           sync.Mutex
	raw          map[string][]byte
	puts         int
	settingReads int
}

func newMemStore() *memStore { return &memStore{raw: map[string][]byte{}} }

func (m *memStore) Setting(_ context.Context, key string, out any) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.settingReads++
	b, ok := m.raw[key]
	if !ok {
		return false, nil
	}
	if err := json.Unmarshal(b, out); err != nil {
		return false, err
	}
	return true, nil
}

func (m *memStore) PutSetting(_ context.Context, key string, value any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.puts++
	var b []byte
	switch v := value.(type) {
	case []byte:
		b = append([]byte(nil), v...)
	default:
		encoded, err := json.Marshal(v)
		if err != nil {
			return err
		}
		b = encoded
	}
	m.raw[key] = b
	return nil
}

func (m *memStore) putRaw(key string, b []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.raw[key] = append([]byte(nil), b...)
}

func (m *memStore) getRaw(key string) []byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]byte(nil), m.raw[key]...)
}

func newTestLedger(st roundbind.RoundStore) *Ledger {
	return New(
		func() roundbind.RoundStore { return st },
		&roundbind.Judging{},
		&roundbind.RecoverGate{},
		nil,
		nil,
		func(string, ...any) {},
		nil,
		nil,
		nil,
	)
}

func seedTurns(t *testing.T, st *memStore, doc TaskTurnsDoc) {
	t.Helper()
	if doc.Turns == nil {
		doc.Turns = map[string]TaskTurn{}
	}
	if doc.Since.IsZero() {
		doc.Since = time.Unix(1000, 0).UTC()
	}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	st.putRaw(Key, b)
}

// TestLedgerSnapshotsKeepJudgmentIdentity checks that snapshots deep-copy nested values while keeping the stored
// object's identity for stale replacement detection.
func TestLedgerSnapshotsKeepJudgmentIdentity(t *testing.T) {
	ctx := context.Background()
	work := time.Unix(2000, 0).UTC()
	at := time.Unix(3000, 0).UTC()
	jd := &TurnJudged{
		At: at, Check: TaskDoneCheck{Verdict: "done", ClaimCurrent: []string{"claim-a"}, ClaimEarlier: []string{"old"}},
		Unlinked: []UnlinkedPane{{MachineID: "m", SessionID: "s"}},
		Deferred: &assistantwire.DeferredTaskAction{ResultID: "result-1"},
	}
	st := newMemStore()
	seedTurns(t, st, TaskTurnsDoc{Turns: map[string]TaskTurn{"todo": {Machine: "m", Session: "s", Key: "k", State: Done, Work: work, Judged: jd}}})
	b := newTestLedger(st)

	// The Check claim slices are json:"-": populate them on the loaded in-memory judgment, as the runtime does,
	// before snapshotting. The serialized nested fields (Unlinked, Deferred) come from the store.
	b.mu.Lock()
	if !b.loadLocked(ctx, false) {
		b.mu.Unlock()
		t.Fatal("ledger did not load")
	}
	storedTurn := b.doc.Turns["todo"]
	storedJudged := storedTurn.Judged
	if storedJudged == nil {
		b.mu.Unlock()
		t.Fatal("seed judgment did not round-trip")
	}
	storedJudged.Check.ClaimCurrent = []string{"claim-a"}
	storedJudged.Check.ClaimEarlier = []string{"old"}
	b.doc.Turns["todo"] = storedTurn
	b.mu.Unlock()

	e, ok, readable := b.Lookup(ctx, "todo")
	if !ok || !readable {
		t.Fatalf("lookup: ok=%v readable=%v", ok, readable)
	}
	if e.Judged == nil || e.judgedRef != storedJudged {
		t.Fatal("snapshot did not carry the stored judgment identity")
	}
	// Mutate every nested reference the snapshot hands out.
	e.Judged.Check.ClaimCurrent[0] = "mutated"
	e.Judged.Check.ClaimEarlier[0] = "mutated-old"
	e.Judged.Unlinked[0].SessionID = "mutated"
	e.Judged.Deferred.ResultID = "mutated-result"
	e.Signal = &TurnSignal{Kind: "review", Key: "k"}

	again, ok, _ := b.Lookup(ctx, "todo")
	if !ok {
		t.Fatal("second lookup missing turn")
	}
	if got := again.Judged.Check.ClaimCurrent[0]; got != "claim-a" {
		t.Fatalf("stored claim mutated by snapshot: %q", got)
	}
	if got := again.Judged.Check.ClaimEarlier[0]; got != "old" {
		t.Fatalf("stored earlier claim mutated by snapshot: %q", got)
	}
	if got := again.Judged.Unlinked[0].SessionID; got != "s" {
		t.Fatalf("stored unlinked pane mutated: %q", got)
	}
	if got := again.Judged.Deferred.ResultID; got != "result-1" {
		t.Fatalf("stored deferred action mutated: %q", got)
	}
	if again.Signal != nil {
		t.Fatal("stored signal mutated by snapshot")
	}

	// A successful replacement with equal content creates a new judgment object.
	d := *again.Judged.Deferred
	if _, err := b.ReplaceDeferred(ctx, "todo", again, d, false); err != nil {
		t.Fatalf("same-object replace failed: %v", err)
	}
	// The old snapshot's identity is stale now, even though content is equal.
	_, err := b.ReplaceDeferred(ctx, "todo", again, d, false)
	if !errors.Is(err, taskapp.ErrTaskResultChanged) {
		t.Fatalf("stale judgment replaced: want ErrTaskResultChanged, got %v", err)
	}
}

// TestResumeRechecksTurnAfterWork ensures AdvanceWork only applies to the same keyed turn: a newer Take of the same id
// is left untouched, with no extra write.
func TestResumeRechecksTurnAfterWork(t *testing.T) {
	ctx := context.Background()
	st := newMemStore()
	b := newTestLedger(st)

	oldWork := time.Unix(4000, 0).UTC()
	if _, again := b.Take(ctx, "todo", nil, proto.Session{MachineID: "m", SessionID: "s1", Rev: 1}, nil, TurnClose{Key: "k1"}, true, oldWork, Done, "", "", nil); again {
		t.Fatal("first take is new")
	}
	if judging, tries := b.ResumeAttempt("todo", false); judging || tries != 1 {
		t.Fatalf("resume attempt: judging=%v tries=%d", judging, tries)
	}

	newWork := oldWork.Add(time.Hour)
	if _, again := b.Take(ctx, "todo", nil, proto.Session{MachineID: "m", SessionID: "s2", Rev: 2}, nil, TurnClose{Key: "k2"}, true, newWork, Done, "", "", nil); again {
		t.Fatal("second take is new")
	}
	beforePuts := st.puts
	// The replacement is the new turn s2/k2; work has moved on since it was taken. The stale s1/k1 snapshot must not
	// advance the replacement, reset its failure budget or write.
	laterWork := newWork.Add(time.Hour)
	b.mu.Lock()
	cur := b.doc.Turns["todo"]
	cur.JudgeFailures = 2
	b.doc.Turns["todo"] = cur
	b.mu.Unlock()
	oldIdentity := TaskTurn{Machine: "m", Session: "s1", Key: "k1"}
	b.AdvanceWork(ctx, "todo", oldIdentity, laterWork)

	e, ok, _ := b.Lookup(ctx, "todo")
	if !ok {
		t.Fatal("turn missing")
	}
	if !e.Work.Equal(newWork) {
		t.Fatalf("replacement work changed: work=%v want %v", e.Work, newWork)
	}
	if e.Session != "s2" || e.Key != "k2" {
		t.Fatalf("turn identity changed: %s/%s", e.Session, e.Key)
	}
	if e.JudgeFailures != 2 {
		t.Fatalf("judge failures changed: %d want 2", e.JudgeFailures)
	}
	if st.puts != beforePuts {
		t.Fatalf("AdvanceWork wrote %d times on a replaced turn", st.puts-beforePuts)
	}
}

// TestReplayQueuesBeforeReplacement proves the registration happens inside the ledger lock and a concurrent replacement
// cannot overtake it; queued notices keep their order after the lock is released.
func TestReplayQueuesBeforeReplacement(t *testing.T) {
	ctx := context.Background()
	st := newMemStore()
	work := time.Unix(5000, 0).UTC()
	sig := &TurnSignal{Kind: supervisequeue.SigReview, Key: "k"}
	seedTurns(t, st, TaskTurnsDoc{Turns: map[string]TaskTurn{"todo": {
		Machine: "m", Session: "s", Key: "k", State: Done, Work: work, Signal: sig,
		Judged: &TurnJudged{Deferred: &assistantwire.DeferredTaskAction{ResultID: "r1"}},
	}}})
	b := newTestLedger(st)
	expected, ok, _ := b.Lookup(ctx, "todo")
	if !ok {
		t.Fatal("seed turn missing")
	}

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var mu sync.Mutex
	var queued []string
	enqueue := func(n TurnSignal, _, _ string, _ []UnlinkedPane) {
		entered <- struct{}{}
		<-release
		mu.Lock()
		queued = append(queued, n.Key)
		mu.Unlock()
	}

	replayDone := make(chan struct{})
	go func() {
		defer close(replayDone)
		b.Replay("todo", expected, nil, enqueue)
	}()
	<-entered
	// The registration runs while the ledger mutex is held: TryLock must fail.
	if b.mu.TryLock() {
		b.mu.Unlock()
		t.Fatal("replay enqueue did not hold the ledger lock")
	}

	replaced := make(chan struct{})
	go func() {
		defer close(replaced)
		d := assistantwire.DeferredTaskAction{ResultID: "r2"}
		if _, err := b.ReplaceDeferred(ctx, "todo", expected, d, false); err != nil {
			t.Errorf("replacement while replay holds the lock failed: %v", err)
		}
	}()
	// Give the replacement goroutine a chance to block on the held lock; it cannot complete before release.
	select {
	case <-replaced:
		t.Fatal("replacement completed before the queued registration finished")
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	<-replayDone
	<-replaced

	mu.Lock()
	got := append([]string(nil), queued...)
	mu.Unlock()
	if len(got) != 1 || got[0] != "k" {
		t.Fatalf("queued order = %v, want [k]", got)
	}
}

// TestPruneClosedRemovesAgentDirectives ensures the per-agent directive table is deleted with its task.
func TestPruneClosedRemovesAgentDirectives(t *testing.T) {
	ctx := context.Background()
	st := newMemStore()
	seedTurns(t, st, TaskTurnsDoc{
		Turns:           map[string]TaskTurn{"todo": {Machine: "m", Session: "s", Key: "k", State: Done}},
		Directives:      map[string]time.Time{"todo": time.Unix(1, 0).UTC()},
		AgentDirectives: map[string]supervisequeue.TurnDirectives{"todo": mustDirectives(t)},
	})
	b := newTestLedger(st)
	if _, ok, _ := b.Lookup(ctx, "todo"); !ok {
		t.Fatal("seed load failed")
	}
	b.PruneClosed(ctx, time.Now(), []string{"todo"}, nil)
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.doc.AgentDirectives["todo"]; ok {
		t.Fatal("AgentDirectives survived task deletion")
	}
	if _, ok := b.doc.Directives["todo"]; ok {
		t.Fatal("whole-task Directives survived task deletion")
	}
	if _, ok := b.doc.Turns["todo"]; ok {
		t.Fatal("Turn survived task deletion")
	}
}

// TestAgentDirectivesStoredBytesStable checks the agent_directives document round-trips through a store without
// changing its JSON spelling (field order and omitzero are fixed by the production tags).
func TestAgentDirectivesStoredBytesStable(t *testing.T) {
	ctx := context.Background()
	st := newMemStore()
	directives := mustDirectives(t)
	doc := TaskTurnsDoc{
		Since:           time.Unix(1000, 0).UTC(),
		Turns:           map[string]TaskTurn{},
		AgentDirectives: map[string]supervisequeue.TurnDirectives{"todo": directives},
	}
	baseline, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(baseline), `"agent_directives":{`) {
		t.Fatalf("baseline JSON lacks agent_directives: %s", baseline)
	}
	st.putRaw(Key, baseline)
	b := newTestLedger(st)
	if _, ok, _ := b.Lookup(ctx, "todo"); ok {
		t.Fatal("empty turns map should not contain todo")
	}
	if err := b.saveLocked(ctx); err != nil {
		t.Fatal(err)
	}
	again := st.getRaw(Key)
	if string(again) != string(baseline) {
		t.Fatalf("document bytes changed:\nold: %s\nnew: %s", baseline, again)
	}
}

func mustDirectives(t *testing.T) supervisequeue.TurnDirectives {
	t.Helper()
	d, changed := supervisequeue.TurnDirectives{}.Noted(supervisequeue.NewTurnAgent("box", "s1"), time.Unix(2000, 0).UTC())
	if !changed {
		t.Fatal("directive not noted")
	}
	return d
}
