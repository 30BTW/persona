package dispatchwait

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newTestService(t *testing.T, r Reader) (*Service, *MemoryStore, *clock) {
	t.Helper()
	cl := &clock{t: time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)}
	st := NewMemoryStore()
	s, err := New(st, WithReader(r), WithClock(cl.now))
	if err != nil {
		t.Fatal(err)
	}
	return s, st, cl
}

func baseRequest() RegisterRequest {
	return RegisterRequest{
		TodoID: "todo-1", Revision: "rev-1", ActionKey: "act-1", AttemptID: "att-1", Generation: 1,
		Condition: Condition{Kind: KindPR, Reference: "4242", Trigger: TriggerMatch, Target: "merged"},
		Deadline:  time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC),
	}
}

// fakeReader is a scripted trusted condition source. Every Read records the cursor it was asked for.
type fakeReader struct {
	mu       sync.Mutex
	reads    []string
	obs      Observation
	err      error
	readCnt  int
	readHook func()
}

func (f *fakeReader) Read(_ context.Context, _ Condition, cursor string) (Observation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads = append(f.reads, cursor)
	f.readCnt++
	if f.readHook != nil {
		f.readHook()
	}
	if f.err != nil {
		return Observation{}, f.err
	}
	return f.obs, nil
}

func (f *fakeReader) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.readCnt
}

// TestRegisterThenCompletionWakesOnce covers "complete before register" via catch-up read and a normal callback,
// then proves duplicate callbacks replay the same wake and never wake twice.
func TestRegisterCompletionDuplicateCallbackWakesOnce(t *testing.T) {
	// Case A: the condition is already satisfied at register time (completed before registration).
	r := &fakeReader{obs: Observation{Cursor: "c-9", Value: "merged"}}
	s, _, cl := newTestService(t, r)
	req := baseRequest()
	res, err := s.Register(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if res.State != "satisfied" || res.Wake == nil {
		t.Fatalf("register catch-up = %+v, want satisfied with wake", res)
	}
	if res.Wake.EventID == "" {
		t.Fatal("wake event id must be stable and nonempty")
	}
	firstWake := res.Wake

	// A duplicate callback carrying the same fact must not wake again.
	dup := Event{TodoID: "todo-1", Key: res.Key, Generation: 1, SourceEventID: "cb-1",
		Observation: Observation{Value: "merged", Cursor: "c-9"}}
	r1, err := s.Resume(context.Background(), dup)
	if err != nil || r1.Woke {
		t.Fatalf("duplicate callback = %+v err=%v, want no wake", r1, err)
	}
	if !r1.Duplicate {
		t.Fatal("already-hit callback must be marked duplicate")
	}

	// Case B: open registration then a completion callback, repeated twice.
	r2 := &fakeReader{obs: Observation{Cursor: "c-1", Value: "open"}}
	s2, st2, _ := newTestService(t, r2)
	req2 := baseRequest()
	req2.Condition = Condition{Kind: KindCI, Reference: "run-7", Trigger: TriggerMatch, Target: "success"}
	req2.Deadline = cl.t.Add(2 * time.Hour)
	reg, err := s2.Register(context.Background(), req2)
	if err != nil || reg.State != "waiting" {
		t.Fatalf("register = %+v err=%v", reg, err)
	}
	if r2.count() != 1 {
		t.Fatalf("register must perform one catch-up read, got %d", r2.count())
	}
	ev := Event{TodoID: "todo-1", Key: reg.Key, Generation: 1, SourceEventID: "ci-done-1",
		Observation: Observation{Cursor: "c-2", Value: "success"}}
	rr, err := s2.Resume(context.Background(), ev)
	if err != nil || !rr.Woke {
		t.Fatalf("completion resume = %+v err=%v, want wake", rr, err)
	}
	if rr.EventID != "ci-done-1" {
		t.Fatalf("wake event id = %q, want ci-done-1", rr.EventID)
	}
	rr2, err := s2.Resume(context.Background(), ev)
	if err != nil || rr2.Woke || !rr2.Duplicate {
		t.Fatalf("replayed callback = %+v err=%v, want duplicate no-wake", rr2, err)
	}
	rec, _ := st2.Load(context.Background(), reg.Key)
	if rec.WakeEventID != "ci-done-1" {
		t.Fatalf("durable wake event = %q, want first event only", rec.WakeEventID)
	}
	_ = firstWake
}

// TestRestartRecoverWakesOnce proves a restart scan over open records re-reads and wakes exactly once, and a
// second recovery finds nothing open.
func TestRestartRecoverWakesOnce(t *testing.T) {
	r := &fakeReader{obs: Observation{Cursor: "c-1", Value: "pending"}}
	s, st, cl := newTestService(t, r)
	req := baseRequest()
	reg, err := s.Register(context.Background(), req)
	if err != nil || reg.State != "waiting" {
		t.Fatalf("register = %+v err=%v", reg, err)
	}
	// Simulate restart: a new Service over the same durable store, reader now reports merged.
	r.obs = Observation{Cursor: "c-2", Value: "merged"}
	s2, err := New(st, WithReader(r), WithClock(cl.now))
	if err != nil {
		t.Fatal(err)
	}
	wakes, err := s2.Recover(context.Background())
	if err != nil || len(wakes) != 1 {
		t.Fatalf("recover = %d wakes err=%v, want 1", len(wakes), err)
	}
	if wakes[0].Key != reg.Key {
		t.Fatalf("wake key = %q want %q", wakes[0].Key, reg.Key)
	}
	wakes2, err := s2.Recover(context.Background())
	if err != nil || len(wakes2) != 0 {
		t.Fatalf("second recover = %d wakes err=%v, want 0", len(wakes2), err)
	}
}

// TestTimeoutNeverWakes covers deadline expiry and a late callback after timeout.
func TestTimeoutNeverWakes(t *testing.T) {
	r := &fakeReader{obs: Observation{Cursor: "c-1", Value: "pending"}}
	s, st, cl := newTestService(t, r)
	req := baseRequest()
	reg, _ := s.Register(context.Background(), req)
	cl.t = req.Deadline.Add(time.Minute)
	res, err := s.Expire(context.Background(), reg.Key)
	if err != nil || res.Woke || res.Outcome != OutcomeTimeout {
		t.Fatalf("expire = %+v err=%v", res, err)
	}
	late := Event{TodoID: "todo-1", Key: reg.Key, Generation: 1, SourceEventID: "late",
		Observation: Observation{Value: "merged"}}
	rr, err := s.Resume(context.Background(), late)
	if err != nil || rr.Woke || rr.Outcome != OutcomeTimeout {
		t.Fatalf("late callback after timeout = %+v err=%v", rr, err)
	}
	rec, _ := st.Load(context.Background(), reg.Key)
	if rec.Outcome != OutcomeTimeout || !rec.WakeAt.IsZero() {
		t.Fatalf("timeout record = %+v, must have no wake", rec)
	}
}

// TestCancelZeroResumes covers explicit cancellation and a later callback.
func TestCancelZeroResumes(t *testing.T) {
	r := &fakeReader{obs: Observation{Value: "open"}}
	s, st, _ := newTestService(t, r)
	req := baseRequest()
	reg, _ := s.Register(context.Background(), req)
	changed, err := s.Cancel(context.Background(), reg.Key)
	if err != nil || !changed {
		t.Fatalf("cancel changed=%v err=%v", changed, err)
	}
	rr, err := s.Resume(context.Background(), Event{Key: reg.Key, Generation: 1,
		Observation: Observation{Value: "merged"}})
	if err != nil || rr.Woke || rr.Outcome != OutcomeCancelled {
		t.Fatalf("callback after cancel = %+v err=%v", rr, err)
	}
	rec, _ := st.Load(context.Background(), reg.Key)
	if rec.Outcome != OutcomeCancelled {
		t.Fatalf("outcome = %s want cancelled", rec.Outcome)
	}
}

// TestStaleGenerationAndRevisionIgnored fences old generations and revisions.
func TestStaleGenerationAndRevisionIgnored(t *testing.T) {
	r := &fakeReader{obs: Observation{Value: "open"}}
	s, _, _ := newTestService(t, r)
	req := baseRequest()
	reg, _ := s.Register(context.Background(), req)
	old := Event{Key: reg.Key, Generation: 0, SourceEventID: "old", Observation: Observation{Value: "merged"}}
	rr, err := s.Resume(context.Background(), old)
	if err != nil || rr.Woke || !rr.Duplicate {
		t.Fatalf("old generation = %+v err=%v", rr, err)
	}
	staleRev := Event{Key: reg.Key, Generation: 1, Revision: "rev-other", Observation: Observation{Value: "merged"}}
	rr, err = s.Resume(context.Background(), staleRev)
	if err != nil || rr.Woke || !rr.Duplicate {
		t.Fatalf("stale revision = %+v err=%v", rr, err)
	}
	// Current generation still works.
	cur := Event{Key: reg.Key, Generation: 1, Revision: "rev-1", SourceEventID: "cur",
		Observation: Observation{Value: "merged"}}
	rr, err = s.Resume(context.Background(), cur)
	if err != nil || !rr.Woke {
		t.Fatalf("current event = %+v err=%v", rr, err)
	}
}

// TestStopPluginRegisteredStillWakes proves the package is independent of the policy plugin lifecycle: a wait
// registered before the plugin is disabled still resolves through the store/reader path.
func TestStopPluginRegisteredStillWakes(t *testing.T) {
	r := &fakeReader{obs: Observation{Value: "open"}}
	s, st, _ := newTestService(t, r)
	req := baseRequest()
	reg, _ := s.Register(context.Background(), req)
	// The plugin line is gone; the hub's own completion adapter delivers the event.
	ev := BackgroundEvent(BackgroundCompletion{TaskID: "bg-9", TodoID: "todo-1", Generation: 1,
		SourceEventID: "bg-done", State: "merged"}, time.Now())
	ev.Key = reg.Key
	rr, err := s.Resume(context.Background(), ev)
	if err != nil || !rr.Woke {
		t.Fatalf("registered wait must wake after plugin stop: %+v err=%v", rr, err)
	}
	if _, err := st.Load(context.Background(), reg.Key); err != nil {
		t.Fatal(err)
	}
}

// TestBackgroundTaskExactlyOnce is the real-background-task completion scenario: completion registered, then the
// completion registry callback (plus a duplicate) resumes the worker exactly once with no polling.
func TestBackgroundTaskExactlyOnce(t *testing.T) {
	r := &fakeReader{obs: Observation{Value: "running"}}
	s, _, _ := newTestService(t, r)
	req := RegisterRequest{
		TodoID: "todo-bg", Revision: "r", ActionKey: "ak", Generation: 2,
		Condition: Condition{Kind: KindBackground, Reference: "task-77", Trigger: TriggerMatch, Target: "done"},
		Deadline:  time.Now().Add(time.Hour),
	}
	reg, err := s.Register(context.Background(), req)
	if err != nil || reg.State != "waiting" {
		t.Fatalf("register bg wait = %+v err=%v", reg, err)
	}
	completion := BackgroundEvent(BackgroundCompletion{TaskID: "task-77", TodoID: "todo-bg", Generation: 2,
		SourceEventID: "completion-77", State: "done", Cursor: "evt-77"}, time.Now())
	completion.Key = reg.Key
	first, err := s.Resume(context.Background(), completion)
	if err != nil || !first.Woke || first.EventID != "completion-77" {
		t.Fatalf("first completion = %+v err=%v", first, err)
	}
	second, err := s.Resume(context.Background(), completion)
	if err != nil || second.Woke {
		t.Fatalf("duplicate completion woke again: %+v", second)
	}
	// No polling loop exists in this package; the reader was used only for the register catch-up read.
	if got := r.count(); got != 1 {
		t.Fatalf("reader calls = %d, want exactly the one register catch-up read; events must not poll", got)
	}
}

// TestChangedBaselineCatchUp verifies the changed trigger compares against the registration baseline and catches
// the gap replay.
func TestChangedBaselineCatchUp(t *testing.T) {
	r := &fakeReader{obs: Observation{Cursor: "c-5", Value: "new-state"}}
	s, _, _ := newTestService(t, r)
	req := RegisterRequest{
		TodoID: "t", Revision: "r", ActionKey: "k", Generation: 1,
		Condition:      Condition{Kind: KindDeploy, Reference: "slot-b", Trigger: TriggerChanged},
		BaselineCursor: "c-4", BaselineValue: "old-state",
		Deadline: time.Now().Add(time.Hour),
	}
	res, err := s.Register(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if res.State != "satisfied" || res.Wake == nil {
		t.Fatalf("changed catch-up = %+v, want satisfied", res)
	}
}

// TestWhitelistRejectsUnknownObjects proves registration only accepts known/permitted objects.
func TestWhitelistRejectsUnknownObjects(t *testing.T) {
	w := NewWhitelist(nil, nil)
	s, _, _ := newTestService(t, nil)
	s.authorizer = w
	req := baseRequest()
	res, err := s.Register(context.Background(), req)
	if err == nil || !errors.Is(err, ErrRejected) {
		t.Fatalf("unknown condition err=%v want ErrRejected", err)
	}
	if res == nil || res.State != "rejected" {
		t.Fatalf("result = %+v want rejected", res)
	}
	// Allowed entry passes admission.
	w2 := NewWhitelist([]string{"pr:4242"}, nil)
	s2, _, _ := newTestService(t, &fakeReader{obs: Observation{Value: "open"}})
	s2.authorizer = w2
	res2, err := s2.Register(context.Background(), baseRequest())
	if err != nil || res2.State != "waiting" {
		t.Fatalf("whitelisted condition = %+v err=%v", res2, err)
	}
}

// TestDeterministicKeyStableAcrossReplay pins the contract key derivation.
func TestDeterministicKeyStableAcrossReplay(t *testing.T) {
	m := KeyMaterial{TodoID: "t", Revision: "r", ActionKey: "k", Generation: 1,
		Condition: Condition{Kind: KindPR, Reference: "1", Trigger: TriggerMatch, Target: "merged"}}
	k1 := Key(m)
	k2 := Key(m)
	if k1 != k2 || !strings.HasPrefix(k1, "dw1_") {
		t.Fatalf("key not stable: %q %q", k1, k2)
	}
	m2 := m
	m2.Generation = 2
	if Key(m2) == k1 {
		t.Fatal("generation must change the key")
	}
	m3 := m
	m3.Revision = "r2"
	if Key(m3) == k1 {
		t.Fatal("revision must change the key")
	}
}

// TestValidationRejectsBadConditions pins admission rules.
func TestValidationRejectsBadConditions(t *testing.T) {
	bad := []Condition{
		{Kind: "shell", Reference: "rm -rf", Trigger: TriggerChanged},
		{Kind: KindPR, Reference: "", Trigger: TriggerChanged},
		{Kind: KindPR, Reference: "1", Trigger: "weird"},
		{Kind: KindPR, Reference: "1", Trigger: TriggerMatch, Target: ""},
	}
	for i, c := range bad {
		if err := ValidateCondition(c); err == nil {
			t.Fatalf("case %d condition %+v should be rejected", i, c)
		}
	}
}

// hookStore wraps a Store so tests can deterministically inject a concurrent transition between Load and UpdateCAS.
type hookStore struct {
	Store
	mu          sync.Mutex
	onUpdateCAS func(key string)
}

func (h *hookStore) UpdateCAS(ctx context.Context, key string, expect time.Time, mutate func(*Record) (bool, error)) (*Record, bool, error) {
	h.mu.Lock()
	fn := h.onUpdateCAS
	h.onUpdateCAS = nil
	h.mu.Unlock()
	if fn != nil {
		fn(key)
	}
	return h.Store.UpdateCAS(ctx, key, expect, mutate)
}

func TestExpirePreservesTerminalOutcomeAndDuplicateFlag(t *testing.T) {
	ctx := context.Background()

	// Already hit: Expire must report OutcomeHit, preserve WakeEventID, and mark Duplicate.
	rHit := &fakeReader{obs: Observation{Cursor: "c-1", Value: "merged"}}
	sHit, _, clHit := newTestService(t, rHit)
	regHit, err := sHit.Register(ctx, baseRequest())
	if err != nil || regHit.Wake == nil {
		t.Fatalf("register hit = %+v err=%v", regHit, err)
	}
	clHit.t = baseRequest().Deadline.Add(time.Minute)
	expHit, err := sHit.Expire(ctx, regHit.Key)
	if err != nil {
		t.Fatal(err)
	}
	if expHit.Woke || !expHit.Duplicate || expHit.Outcome != OutcomeHit || expHit.EventID != regHit.Wake.EventID {
		t.Fatalf("expire after hit = %+v, want Woke=false Duplicate=true Outcome=%q EventID=%q",
			expHit, OutcomeHit, regHit.Wake.EventID)
	}

	// Already cancelled: Expire must report OutcomeCancelled and mark Duplicate.
	rCancel := &fakeReader{obs: Observation{Cursor: "c-1", Value: "open"}}
	sCancel, _, clCancel := newTestService(t, rCancel)
	regCancel, err := sCancel.Register(ctx, baseRequest())
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := sCancel.Cancel(ctx, regCancel.Key); err != nil || !changed {
		t.Fatalf("cancel changed=%v err=%v", changed, err)
	}
	clCancel.t = baseRequest().Deadline.Add(time.Minute)
	expCancel, err := sCancel.Expire(ctx, regCancel.Key)
	if err != nil {
		t.Fatal(err)
	}
	if expCancel.Woke || !expCancel.Duplicate || expCancel.Outcome != OutcomeCancelled {
		t.Fatalf("expire after cancel = %+v, want Woke=false Duplicate=true Outcome=%q", expCancel, OutcomeCancelled)
	}

	// Already timed out: second Expire must mark Duplicate.
	rTimeout := &fakeReader{obs: Observation{Cursor: "c-1", Value: "open"}}
	sTimeout, _, clTimeout := newTestService(t, rTimeout)
	regTimeout, err := sTimeout.Register(ctx, baseRequest())
	if err != nil {
		t.Fatal(err)
	}
	clTimeout.t = baseRequest().Deadline.Add(time.Minute)
	firstExp, err := sTimeout.Expire(ctx, regTimeout.Key)
	if err != nil || firstExp.Duplicate || firstExp.Outcome != OutcomeTimeout {
		t.Fatalf("first expire = %+v err=%v", firstExp, err)
	}
	secondExp, err := sTimeout.Expire(ctx, regTimeout.Key)
	if err != nil || !secondExp.Duplicate || secondExp.Outcome != OutcomeTimeout {
		t.Fatalf("second expire = %+v err=%v, want Duplicate=true Outcome=%q", secondExp, err, OutcomeTimeout)
	}
}

func TestResumePastDeadlineRacingHitDoesNotDuplicateWake(t *testing.T) {
	ctx := context.Background()
	cl := &clock{t: time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)}
	mem := NewMemoryStore()
	hs := &hookStore{Store: mem}
	s, err := New(hs, WithReader(&fakeReader{obs: Observation{Cursor: "c-1", Value: "open"}}), WithClock(cl.now))
	if err != nil {
		t.Fatal(err)
	}
	req := baseRequest()
	reg, err := s.Register(ctx, req)
	if err != nil {
		t.Fatal(err)
	}

	// Move past deadline. During the unsatisfied Resume's non-terminal UpdateCAS, a concurrent
	// satisfied Resume commits open->hit so the subsequent expire() call loses its CAS.
	cl.t = req.Deadline.Add(time.Minute)
	var winnerRes *ResumeResult
	var winnerErr error
	hs.mu.Lock()
	hs.onUpdateCAS = func(key string) {
		winnerRes, winnerErr = s.Resume(ctx, Event{
			Key: key, Generation: 1, SourceEventID: "cb-hit-wins",
			Observation: Observation{Cursor: "c-hit", Value: "merged"},
		})
	}
	hs.mu.Unlock()

	loserRes, err := s.Resume(ctx, Event{
		Key: reg.Key, Generation: 1, SourceEventID: "cb-open-late",
		Observation: Observation{Cursor: "c-open", Value: "open"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if winnerErr != nil || winnerRes == nil || !winnerRes.Woke {
		t.Fatalf("winning hit = %+v err=%v, want Woke=true", winnerRes, winnerErr)
	}
	if loserRes.Woke {
		t.Fatalf("unsatisfied expired resume returned duplicate Woke=true: %+v", loserRes)
	}
	if loserRes.Outcome != OutcomeHit || loserRes.EventID != "cb-hit-wins" {
		t.Fatalf("loser result = %+v, want Outcome=%q EventID=cb-hit-wins", loserRes, OutcomeHit)
	}
}

func TestExpireSucceedsAcrossConcurrentNonTerminalUpdate(t *testing.T) {
	ctx := context.Background()
	cl := &clock{t: time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)}
	mem := NewMemoryStore()
	hs := &hookStore{Store: mem}
	s, err := New(hs, WithReader(&fakeReader{obs: Observation{Cursor: "c-1", Value: "open"}}), WithClock(cl.now))
	if err != nil {
		t.Fatal(err)
	}
	req := baseRequest()
	reg, err := s.Register(ctx, req)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate a concurrent non-terminal update (such as recordReadFault) bumping UpdatedAt
	// right before Expire commits UpdateCAS. Expire must still transition open->timeout.
	cl.t = req.Deadline.Add(time.Minute)
	hs.mu.Lock()
	hs.onUpdateCAS = func(key string) {
		_, _, _ = mem.UpdateCAS(ctx, key, time.Time{}, func(cur *Record) (bool, error) {
			cur.LastFault = "transient read timeout"
			cur.UpdatedAt = cl.t.Add(time.Millisecond)
			return true, nil
		})
	}
	hs.mu.Unlock()

	res, err := s.Expire(ctx, reg.Key)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != OutcomeTimeout || res.Duplicate {
		t.Fatalf("expire across non-terminal update = %+v, want Outcome=%q Duplicate=false", res, OutcomeTimeout)
	}
	rec, err := mem.Load(ctx, reg.Key)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Outcome != OutcomeTimeout {
		t.Fatalf("stored outcome = %q, want %q", rec.Outcome, OutcomeTimeout)
	}
}

func TestChangedTriggerRecoversBaselineAfterRegisterFault(t *testing.T) {
	ctx := context.Background()

	newChangedReq := func(now time.Time) RegisterRequest {
		return RegisterRequest{
			TodoID: "todo-chg-fault", Revision: "rev-1", ActionKey: "act-1", AttemptID: "att-1", Generation: 1,
			Condition: Condition{Kind: KindBackground, Reference: "task-99", Trigger: TriggerChanged},
			Deadline:  now.Add(2 * time.Hour),
		}
	}

	t.Run("recover establishes baseline then wakes on change", func(t *testing.T) {
		r := &fakeReader{err: errors.New("transient read fault")}
		s, st, cl := newTestService(t, r)
		reg, err := s.Register(ctx, newChangedReq(cl.t))
		if err != nil || reg.State != "waiting" {
			t.Fatalf("register with fault = %+v err=%v, want waiting", reg, err)
		}
		rec, err := st.Load(ctx, reg.Key)
		if err != nil {
			t.Fatal(err)
		}
		if rec.BaselineValue != "" || rec.LastFault == "" {
			t.Fatalf("post-fault record = %+v, want empty BaselineValue and nonempty LastFault", rec)
		}

		// First valid Recover observation establishes BaselineValue without spuriously firing.
		r.err = nil
		r.obs = Observation{Cursor: "c-1", Value: "running"}
		wakes, err := s.Recover(ctx)
		if err != nil || len(wakes) != 0 {
			t.Fatalf("first recover after fault = %d wakes err=%v, want 0", len(wakes), err)
		}
		rec, err = st.Load(ctx, reg.Key)
		if err != nil {
			t.Fatal(err)
		}
		if rec.Outcome != OutcomeOpen || rec.BaselineValue != "running" || rec.Cursor != "c-1" {
			t.Fatalf("record after baseline recovery = %+v, want open BaselineValue=running Cursor=c-1", rec)
		}

		// Repeated unchanged value still does not wake.
		r.obs = Observation{Cursor: "c-2", Value: "running"}
		wakes, err = s.Recover(ctx)
		if err != nil || len(wakes) != 0 {
			t.Fatalf("unchanged recover = %d wakes err=%v, want 0", len(wakes), err)
		}

		// Changed value wakes once.
		r.obs = Observation{Cursor: "c-3", Value: "completed"}
		wakes, err = s.Recover(ctx)
		if err != nil || len(wakes) != 1 || wakes[0].Key != reg.Key {
			t.Fatalf("changed recover = %+v err=%v, want 1 wake for %q", wakes, err, reg.Key)
		}
		rec, err = st.Load(ctx, reg.Key)
		if err != nil {
			t.Fatal(err)
		}
		if rec.Outcome != OutcomeHit {
			t.Fatalf("stored outcome = %q, want %q", rec.Outcome, OutcomeHit)
		}

		// Subsequent Recover finds no open record and never wakes twice.
		wakes, err = s.Recover(ctx)
		if err != nil || len(wakes) != 0 {
			t.Fatalf("post-hit recover = %d wakes err=%v, want 0", len(wakes), err)
		}
	})

	t.Run("resume establishes baseline then wakes on change", func(t *testing.T) {
		r := &fakeReader{err: errors.New("transient read fault")}
		s, st, cl := newTestService(t, r)
		reg, err := s.Register(ctx, newChangedReq(cl.t))
		if err != nil || reg.State != "waiting" {
			t.Fatalf("register with fault = %+v err=%v, want waiting", reg, err)
		}

		// First Resume observation establishes BaselineValue without spuriously waking.
		res1, err := s.Resume(ctx, Event{
			Key: reg.Key, Generation: 1, SourceEventID: "cb-base",
			Observation: Observation{Cursor: "c-1", Value: "running"},
		})
		if err != nil || res1.Woke || res1.Outcome != OutcomeOpen {
			t.Fatalf("first resume after fault = %+v err=%v, want Woke=false Outcome=%q", res1, err, OutcomeOpen)
		}
		rec, err := st.Load(ctx, reg.Key)
		if err != nil {
			t.Fatal(err)
		}
		if rec.BaselineValue != "running" {
			t.Fatalf("BaselineValue = %q, want running", rec.BaselineValue)
		}

		// Unchanged Resume observation stays open.
		res2, err := s.Resume(ctx, Event{
			Key: reg.Key, Generation: 1, SourceEventID: "cb-same",
			Observation: Observation{Cursor: "c-2", Value: "running"},
		})
		if err != nil || res2.Woke || res2.Outcome != OutcomeOpen {
			t.Fatalf("unchanged resume = %+v err=%v, want Woke=false Outcome=%q", res2, err, OutcomeOpen)
		}

		// Changed Resume observation wakes once.
		res3, err := s.Resume(ctx, Event{
			Key: reg.Key, Generation: 1, SourceEventID: "cb-done",
			Observation: Observation{Cursor: "c-3", Value: "completed"},
		})
		if err != nil || !res3.Woke || res3.Outcome != OutcomeHit || res3.EventID != "cb-done" {
			t.Fatalf("changed resume = %+v err=%v, want Woke=true Outcome=%q EventID=cb-done", res3, err, OutcomeHit)
		}

		// Duplicate Resume does not wake again.
		res4, err := s.Resume(ctx, Event{
			Key: reg.Key, Generation: 1, SourceEventID: "cb-done",
			Observation: Observation{Cursor: "c-3", Value: "completed"},
		})
		if err != nil || res4.Woke || !res4.Duplicate {
			t.Fatalf("duplicate resume = %+v err=%v, want Woke=false Duplicate=true", res4, err)
		}
	})

	t.Run("resume rereads reader after register fault", func(t *testing.T) {
		r := &fakeReader{err: errors.New("transient read fault")}
		s, st, cl := newTestService(t, r)
		reg, err := s.Register(ctx, newChangedReq(cl.t))
		if err != nil || reg.State != "waiting" {
			t.Fatalf("register with fault = %+v err=%v, want waiting", reg, err)
		}

		// Callback carries no value, so Resume re-reads the now-healthy reader to establish baseline.
		r.err = nil
		r.obs = Observation{Cursor: "c-1", Value: "running"}
		res1, err := s.Resume(ctx, Event{Key: reg.Key, Generation: 1, SourceEventID: "cb-probe-1"})
		if err != nil || res1.Woke || res1.Outcome != OutcomeOpen {
			t.Fatalf("probe resume = %+v err=%v, want Woke=false Outcome=%q", res1, err, OutcomeOpen)
		}
		rec, err := st.Load(ctx, reg.Key)
		if err != nil {
			t.Fatal(err)
		}
		if rec.BaselineValue != "running" {
			t.Fatalf("BaselineValue = %q, want running", rec.BaselineValue)
		}

		r.obs = Observation{Cursor: "c-2", Value: "completed"}
		res2, err := s.Resume(ctx, Event{Key: reg.Key, Generation: 1, SourceEventID: "cb-probe-2"})
		if err != nil || !res2.Woke || res2.Outcome != OutcomeHit {
			t.Fatalf("changed reread resume = %+v err=%v, want Woke=true Outcome=%q", res2, err, OutcomeHit)
		}
	})

	t.Run("register without reader establishes baseline on first resume", func(t *testing.T) {
		s, st, cl := newTestService(t, nil)
		reg, err := s.Register(ctx, newChangedReq(cl.t))
		if err != nil || reg.State != "waiting" {
			t.Fatalf("register without reader = %+v err=%v, want waiting", reg, err)
		}

		res1, err := s.Resume(ctx, Event{
			Key: reg.Key, Generation: 1, SourceEventID: "cb-1",
			Observation: Observation{Cursor: "c-1", Value: "v1"},
		})
		if err != nil || res1.Woke || res1.Outcome != OutcomeOpen {
			t.Fatalf("first resume without reader = %+v err=%v, want Woke=false Outcome=%q", res1, err, OutcomeOpen)
		}
		rec, err := st.Load(ctx, reg.Key)
		if err != nil {
			t.Fatal(err)
		}
		if rec.BaselineValue != "v1" {
			t.Fatalf("BaselineValue = %q, want v1", rec.BaselineValue)
		}

		res2, err := s.Resume(ctx, Event{
			Key: reg.Key, Generation: 1, SourceEventID: "cb-2",
			Observation: Observation{Cursor: "c-2", Value: "v2"},
		})
		if err != nil || !res2.Woke || res2.Outcome != OutcomeHit {
			t.Fatalf("second resume without reader = %+v err=%v, want Woke=true Outcome=%q", res2, err, OutcomeHit)
		}
	})

	t.Run("explicit changed observation with cursor wakes immediately without prior baseline", func(t *testing.T) {
		r := &fakeReader{err: errors.New("transient read fault")}
		s, _, cl := newTestService(t, r)
		reg, err := s.Register(ctx, newChangedReq(cl.t))
		if err != nil || reg.State != "waiting" {
			t.Fatalf("register with fault = %+v err=%v, want waiting", reg, err)
		}

		r.err = nil
		r.obs = Observation{Cursor: "c-2", Value: "completed", Changed: true}
		wakes, err := s.Recover(ctx)
		if err != nil || len(wakes) != 1 || wakes[0].Key != reg.Key {
			t.Fatalf("explicit changed recover = %+v err=%v, want 1 wake for %q", wakes, err, reg.Key)
		}
	})
}
