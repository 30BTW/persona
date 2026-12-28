package acceptance

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
)

// fakeSettings keeps the settings as JSON, as Postgres does. A nonempty failPut or failGet refuses that key.
type fakeSettings struct {
	mu               sync.Mutex
	rows             map[string]json.RawMessage
	failPut, failGet string
	puts             int
}

func (f *fakeSettings) Setting(_ context.Context, key string, out any) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if key == f.failGet {
		return false, errors.New("read refused")
	}
	raw, ok := f.rows[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (f *fakeSettings) PutSetting(_ context.Context, key string, value any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if key == f.failPut {
		return errors.New("write refused")
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if f.rows == nil {
		f.rows = map[string]json.RawMessage{}
	}
	f.rows[key] = raw
	f.puts++
	return nil
}

func (f *fakeSettings) book() *Dismissals {
	return NewDismissals(func() roundbind.RoundStore { return f }, new(roundbind.Judging), func(string, ...any) {})
}

func TestTurnsAreTakenOneAtATimePerTask(t *testing.T) {
	var turns turns
	first := turns.Begin("task")
	if _, ok := turns.TryBegin("task"); ok {
		t.Fatal("a second turn on the same task")
	}
	turns.Begin("other").End()
	in, out := make(chan string), make(chan struct{})
	for _, name := range []string{"a", "b"} {
		go func() {
			turn := turns.Begin("task")
			in <- name
			<-out
			turn.End()
		}()
	}
	for waiting := 0; waiting < 3; runtime.Gosched() { // first and both callers
		turns.mu.Lock()
		waiting = turns.byTask["task"].n
		turns.mu.Unlock()
	}
	none := func(when string) {
		t.Helper()
		select {
		case name := <-in:
			t.Fatalf("%s had the turn %s", name, when)
		case <-time.After(20 * time.Millisecond):
		}
	}
	none("while the first caller had it")
	first.End()
	first.End() // ending twice must not let two in at once
	<-in
	none("together with another")
	out <- struct{}{}
	<-in
	out <- struct{}{}
	turns.Begin("task").End()
	if len(turns.byTask) != 0 {
		t.Fatalf("%d lines left behind", len(turns.byTask))
	}
}

func TestDismissalFailuresKeepWhatIsStored(t *testing.T) {
	ctx, turns := t.Context(), new(turns)
	turn := turns.Begin("task")
	defer turn.End()
	st := &fakeSettings{failGet: dismissalsKey}
	review := projection.DecisionReview{ReviewAt: time.Now().UTC()}
	first, err := (&fakeSettings{}).book().Dismiss(ctx, turn, review)
	if err != nil {
		t.Fatal(err)
	}
	st.rows = map[string]json.RawMessage{dismissalsKey: mustJSON(map[string]dismissal{"task": {DecisionReview: *first}})}
	b := st.book()
	hidden := func(want bool) {
		t.Helper()
		if got, err := b.Dismissed(ctx, "task", &review); err != nil || got != want {
			t.Fatalf("hidden = %v, %v; want %v", got, err, want)
		}
	}
	if _, err := b.Dismissed(ctx, "task", &review); !errors.Is(err, ErrStore) {
		t.Fatalf("an unreadable book said %v", err)
	}
	st.failGet = ""
	hidden(true) // the failed read did not count as an empty book

	st.failPut = dismissalsKey
	if _, err := b.Undo(ctx, turn, review, first.DismissalID); !errors.Is(err, ErrStore) {
		t.Fatalf("a refused undo said %v", err)
	}
	hidden(true)
	if _, err := b.Answering(ctx, "task", &review); !errors.Is(err, ErrStore) {
		t.Fatalf("an answer went ahead without storage: %v", err)
	}
	newer := projection.DecisionReview{ReviewAt: review.ReviewAt.Add(time.Minute)}
	if _, err := b.Dismiss(ctx, turn, newer); !errors.Is(err, ErrStore) {
		t.Fatalf("a refused dismissal said %v", err)
	}
	hidden(true)

	st.failPut = ""
	answered, err := b.Answering(ctx, "task", &review)
	if err != nil {
		t.Fatal(err)
	}
	st.failPut = dismissalsKey
	answered()
	hidden(true) // the answer went out; the record says what is stored
	st.failPut = ""
	answered()
	hidden(false)
	b = st.book()
	hidden(false)
}

func TestAnswerLeavesANewerDismissalAlone(t *testing.T) {
	ctx, turns, st := t.Context(), new(turns), &fakeSettings{}
	turn := turns.Begin("task")
	defer turn.End()
	b := st.book()
	review := projection.DecisionReview{ReviewAt: time.Now().UTC()}
	if _, err := b.Dismiss(ctx, turn, review); err != nil {
		t.Fatal(err)
	}
	answered, err := b.Answering(ctx, "task", &review)
	if err != nil {
		t.Fatal(err)
	}
	newer := projection.DecisionReview{ReviewAt: review.ReviewAt.Add(time.Minute)}
	if _, err := b.Dismiss(ctx, turn, newer); err != nil {
		t.Fatal(err)
	}
	answered()
	if hidden, err := b.Dismissed(ctx, "task", &newer); err != nil || !hidden {
		t.Fatalf("the answer to an older review took a newer dismissal back: %v %v", hidden, err)
	}
}

func TestLaterFollowsItsRoundAndStorage(t *testing.T) {
	ctx, turns, st := t.Context(), new(turns), &fakeSettings{}
	turn := turns.Begin("task")
	defer turn.End()
	b, now := st.book(), time.Now().UTC()
	review := &projection.DecisionReview{ReviewAt: now.Add(-time.Hour)}
	asked := now.Add(-time.Minute)
	w := NewWaiting("task", review, asked)
	if _, _, err := b.PutOff(ctx, turn, w, review.ReviewAt, now); !errors.Is(err, ErrReviewChanged) {
		t.Fatalf("put off a round behind the open ask: %v", err)
	}
	st.failPut = latersKey
	if _, _, err := b.PutOff(ctx, turn, w, asked, now); !errors.Is(err, ErrStore) {
		t.Fatalf("a refused Later said %v", err)
	}
	st.failPut = ""
	first, changed, err := b.PutOff(ctx, turn, w, asked, now)
	if err != nil || !changed {
		t.Fatalf("the refused Later was published: %v %v", changed, err)
	}
	if again, changed, err := b.PutOff(ctx, turn, w, asked, now); err != nil || changed || again != first {
		t.Fatalf("a repeated Later: %+v %v %v", again, changed, err)
	}
	if _, err := b.BringBack(ctx, turn, w, asked, "another", now); !errors.Is(err, ErrReviewChanged) {
		t.Fatalf("another receipt took it back: %v", err)
	}
	if _, err := b.Dismiss(ctx, turn, *review); err != nil {
		t.Fatal(err)
	}
	if _, err := b.BringBack(ctx, turn, w, asked, first.Receipt, now); !errors.Is(err, ErrReviewChanged) {
		t.Fatalf("a hidden round was brought back: %v", err)
	}
}

func mustJSON(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return raw
}
