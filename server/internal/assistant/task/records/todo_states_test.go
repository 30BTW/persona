package records

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
)

// stateTable is a database of to-dos' states, each with the version it was last written at.
type stateTable struct {
	versions map[string]string
	sent     []string // the ids whose state the last read sent
	fail     error
	plain    int // reads that send every state
}

func (s *stateTable) row(id string) db.TodoStateRow {
	return db.TodoStateRow{SupervisionState: s.versions[id], SupervisionReview: json.RawMessage(strings.Repeat("r", map[bool]int{true: briefHistoryBytes, false: 1}[id == "big"]))}
}

func (s *stateTable) ListTodoStates(_ context.Context, ids []string) (map[string]db.TodoStateRow, error) {
	s.plain++
	out := map[string]db.TodoStateRow{}
	for _, id := range ids {
		if _, there := s.versions[id]; there {
			out[id] = s.row(id)
		}
	}
	return out, s.fail
}

func (s *stateTable) ListTodoStateChanges(_ context.Context, ids []string, known map[string]string) (map[string]db.TodoStateRow, map[string]string, error) {
	s.sent = nil
	changed, versions := map[string]db.TodoStateRow{}, map[string]string{}
	for _, id := range ids {
		v, there := s.versions[id]
		if !there {
			continue
		}
		if at, kept := known[id]; !kept || at != v {
			changed[id], s.sent = s.row(id), append(s.sent, id)
		}
		if v == "deciding" { // it waits for the owner: not to be kept
			v = ""
		}
		versions[id] = v
	}
	slices.Sort(s.sent)
	return changed, versions, s.fail
}

func TestStatesReadsWhatChanged(t *testing.T) {
	table := &stateTable{versions: map[string]string{"a": "1", "b": "1", "c": "deciding"}}
	h, mu := &TodoHistory[int]{states: historyCache[todoState]{limit: briefHistoryBytes}}, &sync.RWMutex{}
	read := func(when string, sent string, ids ...string) {
		t.Helper()
		got, err := States(t.Context(), mu, &h, table, ids)
		if err != nil {
			t.Fatal(err)
		}
		states := map[string]string{}
		for id, row := range got {
			states[id] = row.SupervisionState
		}
		want := maps.Clone(table.versions)
		maps.DeleteFunc(want, func(id, _ string) bool { return !slices.Contains(ids, id) })
		if !maps.Equal(states, want) || strings.Join(table.sent, " ") != sent {
			t.Errorf("%s: %v, want %v; %v was read, want %q", when, states, want, table.sent, sent)
		}
	}
	read("first", "a b c", "a", "b", "c", "none")
	read("again", "c", "a", "b", "c", "none")
	table.versions["a"] = "2"
	read("one changed", "a c", "a", "b", "c")
	delete(table.versions, "b")
	read("one deleted", "c", "a", "b", "c")
	table.versions["b"] = "1" // made again, as it was: nothing was kept of the one before
	read("made again", "b", "a", "b")
	read("one alone", "", "a")
	table.versions["c"] = "3"
	read("decided", "c", "a", "b", "c")
	read("decided, again", "", "a", "b", "c")

	table.versions["big"] = "1" // more than fits: read each time, and nothing else is let go for it
	read("one too large", "big", "a", "big")
	read("one too large, again", "big", "a", "big")

	table.fail = errors.New("unavailable")
	if _, err := States(t.Context(), mu, &h, table, []string{"a"}); err == nil {
		t.Error("a failed read answered from what was kept")
	}
	if table.plain != 0 {
		t.Errorf("%d reads of every state", table.plain)
	}
}

// A store that cannot compare versions, and a book without a history, read every state each time.
func TestStatesWithoutVersions(t *testing.T) {
	table := &stateTable{versions: map[string]string{"a": "1"}}
	var none *TodoHistory[int]
	h := &TodoHistory[int]{states: historyCache[todoState]{limit: briefHistoryBytes}}
	for _, tc := range []struct {
		h  **TodoHistory[int]
		st TodoStateReader
	}{{&none, table}, {&h, struct{ TodoStateReader }{table}}} {
		table.plain = 0
		for range 2 {
			if got, err := States(t.Context(), &sync.RWMutex{}, tc.h, tc.st, []string{"a"}); err != nil || len(got) != 1 {
				t.Fatal(got, err)
			}
		}
		if table.plain != 2 {
			t.Errorf("%d reads, want 2", table.plain)
		}
	}
}

// Lists read at the same time while tasks change, and there is not room for all of them: each list is what the table held
// when it was asked, whatever another one keeps meanwhile.
func TestStatesOfListsAtTheSameTime(t *testing.T) {
	ids := make([]string, 40)
	table := &stateTable{versions: map[string]string{}}
	for i := range ids {
		ids[i] = fmt.Sprint("todo_", i)
		table.versions[ids[i]] = "0"
	}
	room := 10 * (&todoState{version: "0", row: table.row(ids[0])}).size() // for a quarter of them
	h, mu := &TodoHistory[int]{states: historyCache[todoState]{limit: room}}, &sync.RWMutex{}
	reader := &busyTable{table: table}
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for n := range 60 {
				reader.write(ids[(g*7+n)%len(ids)], fmt.Sprint(g, "-", n))
				var asked map[string]string
				got, err := States(context.WithValue(t.Context(), askedKey{}, &asked), mu, &h, reader, ids)
				if err != nil || len(got) != len(ids) {
					t.Errorf("%d states, %v", len(got), err)
					return
				}
				for id, row := range got {
					if row.SupervisionState != asked[id] {
						t.Errorf("%s is %q, the table held %q", id, row.SupervisionState, asked[id])
						return
					}
				}
			}
		})
	}
	wg.Wait()
	if h.states.bytes > room {
		t.Errorf("%d bytes are kept, more than the %d there is room for", h.states.bytes, room)
	}
}

type askedKey struct{}

// busyTable is a table that is written while it is read; it tells each read what it held then.
type busyTable struct {
	mu    sync.Mutex
	table *stateTable
}

func (b *busyTable) write(id, version string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.table.versions[id] = version
}

func (b *busyTable) ListTodoStates(context.Context, []string) (map[string]db.TodoStateRow, error) {
	return nil, errors.New("every state was read")
}

func (b *busyTable) ListTodoStateChanges(ctx context.Context, ids []string, known map[string]string) (map[string]db.TodoStateRow, map[string]string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	*ctx.Value(askedKey{}).(*map[string]string) = maps.Clone(b.table.versions)
	return b.table.ListTodoStateChanges(ctx, ids, known)
}
