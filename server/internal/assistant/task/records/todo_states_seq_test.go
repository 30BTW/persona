package records

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
)

type seqStateTable struct {
	mu        sync.Mutex
	table     stateTable
	seq       string
	seqErr    error
	diffErr   error
	seqCalls  atomic.Int64
	diffCalls atomic.Int64
}

func (s *seqStateTable) TodoListSourceVersion(context.Context) (string, error) {
	s.seqCalls.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seqErr != nil {
		return "", s.seqErr
	}
	return s.seq, nil
}

func (s *seqStateTable) ListTodoStates(ctx context.Context, ids []string) (map[string]db.TodoStateRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.table.ListTodoStates(ctx, ids)
}

func (s *seqStateTable) ListTodoStateChanges(ctx context.Context, ids []string, known map[string]string) (map[string]db.TodoStateRow, map[string]string, error) {
	s.diffCalls.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.diffErr != nil {
		return nil, nil, s.diffErr
	}
	return s.table.ListTodoStateChanges(ctx, ids, known)
}

func TestStatesSourceVersionFastPathAndInvalidation(t *testing.T) {
	st := &seqStateTable{
		table: stateTable{versions: map[string]string{"a": "1", "b": "1", "c": "deciding"}},
		seq:   "10",
	}
	h, mu := &TodoHistory[int]{states: historyCache[todoState]{limit: briefHistoryBytes}}, &sync.RWMutex{}
	check := func(label string, wantDiffs int64, ids ...string) {
		t.Helper()
		got, err := States(t.Context(), mu, &h, st, ids)
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		gotStates := map[string]string{}
		for id, row := range got {
			gotStates[id] = row.SupervisionState
		}
		want := maps.Clone(st.table.versions)
		maps.DeleteFunc(want, func(id, _ string) bool { return !slices.Contains(ids, id) })
		if !maps.Equal(gotStates, want) {
			t.Fatalf("%s: got %v, want %v", label, gotStates, want)
		}
		if diffs := st.diffCalls.Load(); diffs != wantDiffs {
			t.Fatalf("%s: ListTodoStateChanges calls=%d, want %d", label, diffs, wantDiffs)
		}
	}

	// Cold call queries ListTodoStateChanges once.
	check("cold", 1, "a", "b", "c", "missing")
	// Steady-state calls with unchanged seq (including volatile "deciding" and absent "missing") skip ListTodoStateChanges.
	check("steady-1", 1, "a", "b", "c", "missing")
	check("steady-subset", 1, "a", "c")

	// Requesting an uncovered ID at the same seq queries once, then caches it too.
	st.table.versions["d"] = "1"
	check("uncovered-id", 2, "a", "d")
	check("steady-after-uncovered", 2, "a", "b", "c", "d", "missing")

	// Advancing seq invalidates normal, volatile ("deciding"), and absent entries.
	st.mu.Lock()
	st.table.versions["a"] = "2"
	st.table.versions["c"] = "accepted"
	delete(st.table.versions, "b")
	st.seq = "11"
	st.mu.Unlock()
	check("after-bump", 3, "a", "b", "c", "d")
	check("steady-at-11", 3, "a", "b", "c", "d")

	// Oversized row does not fit in cache -> falls through cleanly.
	st.mu.Lock()
	st.table.versions["big"] = "1"
	st.seq = "12"
	st.mu.Unlock()
	check("oversized-1", 4, "a", "big")
	check("oversized-2", 5, "a", "big")

	// Zero seq disables fast path safely.
	st.mu.Lock()
	st.seq = "0"
	st.mu.Unlock()
	check("zero-seq-1", 6, "a")
	check("zero-seq-2", 7, "a")

	// Version read error fails closed (never serves stale cache).
	st.mu.Lock()
	st.seq = "12"
	st.seqErr = errors.New("db unavailable")
	st.mu.Unlock()
	if _, err := States(t.Context(), mu, &h, st, []string{"a"}); err == nil {
		t.Fatal("expected error when TodoListSourceVersion fails")
	}
}

func TestStatesSourceVersionConcurrentWrites(t *testing.T) {
	ids := make([]string, 30)
	versions := make(map[string]string, len(ids))
	for i := range ids {
		ids[i] = fmt.Sprintf("todo_%02d", i)
		versions[ids[i]] = "v0"
	}
	st := &seqStateTable{table: stateTable{versions: versions}, seq: "1"}
	h, mu := &TodoHistory[int]{states: historyCache[todoState]{limit: briefHistoryBytes}}, &sync.RWMutex{}

	var seqCounter atomic.Int64
	seqCounter.Store(1)

	var wg sync.WaitGroup
	for g := range 6 {
		wg.Go(func() {
			for n := range 50 {
				if n%5 == 0 {
					nextSeq := seqCounter.Add(1)
					st.mu.Lock()
					st.table.versions[ids[(g*7+n)%len(ids)]] = fmt.Sprintf("v%d", nextSeq)
					st.seq = fmt.Sprintf("%d", nextSeq)
					st.mu.Unlock()
				}
				got, err := States(t.Context(), mu, &h, st, ids)
				if err != nil || len(got) != len(ids) {
					t.Errorf("States: len=%d err=%v", len(got), err)
					return
				}
			}
		})
	}
	wg.Wait()
}

func TestStatesSourceVersionBackwardSeqInvalidates(t *testing.T) {
	st := &seqStateTable{
		table: stateTable{
			versions: map[string]string{
				"a": "v1",
				"v": "deciding", // volatile row (empty version from stateTable)
			},
		},
		seq: "10",
	}
	h, mu := &TodoHistory[int]{states: historyCache[todoState]{limit: briefHistoryBytes}}, &sync.RWMutex{}

	// Populate seq=10 with a cached row ("a"), a volatile row ("v"), and an absent ID ("restored").
	got, err := States(t.Context(), mu, &h, st, []string{"a", "v", "restored"})
	if err != nil {
		t.Fatalf("initial States: %v", err)
	}
	if got["a"].SupervisionState != "v1" || got["v"].SupervisionState != "deciding" || len(got) != 2 {
		t.Fatalf("unexpected initial states: %+v", got)
	}

	// Simulate Postgres crash losing async commits: sequence drops from 10 to 8,
	// "a" has a new post-crash version, and "restored" now exists.
	st.mu.Lock()
	st.seq = "8"
	st.table.versions["a"] = "v1-post-crash"
	st.table.versions["restored"] = "v-restored"
	st.mu.Unlock()

	got, err = States(t.Context(), mu, &h, st, []string{"a", "v", "restored"})
	if err != nil {
		t.Fatalf("post-crash seq=8 States: %v", err)
	}
	if got["a"].SupervisionState != "v1-post-crash" || got["restored"].SupervisionState != "v-restored" {
		t.Fatalf("seq=8 must return post-crash rows: %+v", got)
	}

	// Sequence climbs back to 10 with further post-crash mutations: must NOT reuse pre-crash seq=10 cache.
	st.mu.Lock()
	st.seq = "10"
	st.table.versions["a"] = "v2-post-crash"
	st.mu.Unlock()

	callsBefore := st.diffCalls.Load()
	got, err = States(t.Context(), mu, &h, st, []string{"a", "v", "restored"})
	if err != nil {
		t.Fatalf("reused seq=10 States: %v", err)
	}
	if st.diffCalls.Load() != callsBefore+1 {
		t.Fatalf("expected DB diff when sequence climbs back to reused seq=10, calls=%d before=%d", st.diffCalls.Load(), callsBefore)
	}
	if got["a"].SupervisionState != "v2-post-crash" || got["restored"].SupervisionState != "v-restored" {
		t.Fatalf("reused seq=10 returned stale pre-crash rows: %+v", got)
	}

	// Even if a backward observation fails before record() runs, it must invalidate the prior generation.
	st.mu.Lock()
	st.seq = "9"
	st.diffErr = errors.New("transient diff failure")
	st.mu.Unlock()
	if _, err := States(t.Context(), mu, &h, st, []string{"a"}); err == nil {
		t.Fatal("expected diff error at seq=9")
	}

	st.mu.Lock()
	st.diffErr = nil
	st.seq = "10"
	st.table.versions["a"] = "v3-after-error"
	st.mu.Unlock()

	callsBefore = st.diffCalls.Load()
	got, err = States(t.Context(), mu, &h, st, []string{"a"})
	if err != nil {
		t.Fatalf("seq=10 after failed backward probe: %v", err)
	}
	if st.diffCalls.Load() != callsBefore+1 || got["a"].SupervisionState != "v3-after-error" {
		t.Fatalf("failed backward probe left stale seq=10 active: calls=%d got=%+v", st.diffCalls.Load(), got)
	}
}
