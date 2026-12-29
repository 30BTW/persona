package taskapp_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/topology"
	"github.com/nwverse/persona/server/internal/db"
)

// prerequisites is a database of what pieces wait for; it counts the reads of several pieces and of one.
type prerequisites struct {
	rows         []db.TodoBlockerRow
	several, one int
	fail         error
}

func (p *prerequisites) of(ids ...string) (rows []db.TodoBlockerRow) {
	for _, row := range p.rows {
		if slices.Contains(ids, row.TodoID) {
			rows = append(rows, row)
		}
	}
	return rows
}

func (p *prerequisites) ListTodoReadinessBlockers(_ context.Context, ids []string) ([]db.TodoBlockerRow, error) {
	p.several++
	return p.of(ids...), p.fail
}

func (p *prerequisites) ListTodoBlockersByTodo(_ context.Context, id string) ([]db.TodoBlockerRow, error) {
	p.one++
	return p.of(id), nil
}

func TestPrerequisitesOfAListsPieces(t *testing.T) {
	todos := []string{"a", "no piece", "b", "waits for nothing"}
	at := func(i int) (string, bool) { return todos[i], todos[i] != "no piece" }
	for _, tc := range []struct {
		name         string
		fail         error
		n            int
		several, one int
	}{{"read together", nil, len(todos), 1, 1}, {"the read of all fails", errors.New("unavailable"), len(todos), 1, 4}, {"no pieces", nil, 0, 0, 4}} {
		t.Run(tc.name, func(t *testing.T) {
			st := &prerequisites{fail: tc.fail, rows: []db.TodoBlockerRow{{ID: "1", TodoID: "a"}, {ID: "2", TodoID: "b"}, {ID: "3", TodoID: "a"}, {ID: "4", TodoID: "added later"}}}
			saved := taskapp.ReadPrerequisites(t.Context(), st, tc.n, at)
			for _, id := range []string{"a", "b", "waits for nothing", "added later"} { // the last became a piece after the read
				if got, err := saved.Of(t.Context(), st, id); err != nil || !reflect.DeepEqual(got, st.of(id)) {
					t.Errorf("%s waits for %v, %v; want %v", id, got, err, st.of(id))
				}
			}
			if st.several != tc.several || st.one != tc.one {
				t.Errorf("%d reads of several pieces and %d of one, want %d and %d", st.several, st.one, tc.several, tc.one)
			}
		})
	}
	if saved := taskapp.ReadPrerequisites(t.Context(), nil, len(todos), at); saved != nil {
		t.Errorf("read %v without a database", saved)
	}
}

func TestReviewedPrerequisites(t *testing.T) {
	rows := []db.TodoBlockerRow{{TargetRef: "x", LegacyAfter: true, State: db.TodoBlockerStateActive}, {TargetRef: "newer kind", State: db.TodoBlockerStateActive},
		{TargetRef: "gone", LegacyAfter: true, State: db.TodoBlockerStateCancelled}, {TargetRef: "y", LegacyAfter: true}}
	for _, tc := range []struct{ after, changed []string }{
		{nil, nil}, {[]string{"y", "x"}, nil}, {[]string{"x", "gone", "z"}, []string{"gone"}}, {[]string{"newer kind"}, []string{"newer kind"}}, {[]string{""}, []string{""}},
	} {
		ids, changed := taskapp.ReviewedPrerequisites(tc.after, rows)
		if !slices.Equal(ids, []string{"x", "y"}) || !reflect.DeepEqual(changed, tc.changed) {
			t.Errorf("after %q: %q, changed %q, want %q", tc.after, ids, changed, tc.changed)
		}
	}
}

// SetAfter must not attempt any mutation when given the planning list it would replace.
type unchangedEdges []db.TodoBlockerRow

func (rows unchangedEdges) Blockers(context.Context, string) ([]db.TodoBlockerRow, error) {
	return rows, nil
}

func (unchangedEdges) Bind(context.Context, db.TodoBlockerRow) (*db.TodoBlockerRow, error) {
	return nil, errors.New("unexpected dependency bind")
}

func (unchangedEdges) Remove(context.Context, db.TodoBlockerRow, bool) (*db.TodoBlockerRow, error) {
	return nil, errors.New("unexpected dependency removal")
}

func TestPlanningAfterRoundTrip(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var batch []db.TodoBlockerRow
		var own unchangedEdges
		var want []string
		states := rapid.SampledFrom([]string{db.TodoBlockerStateActive, db.TodoBlockerStateSatisfied, db.TodoBlockerStateCancelled})
		for i := range rapid.IntRange(0, 40).Draw(t, "edges") {
			row := db.TodoBlockerRow{
				TodoID: rapid.SampledFrom([]string{"piece", "other"}).Draw(t, "owner"),
				Kind:   topology.TodoDone, TargetRef: fmt.Sprintf("todo_%d", 40-i),
				LegacyAfter: rapid.Bool().Draw(t, "legacy"), State: states.Draw(t, "state"),
			}
			batch = append(batch, row)
			if row.TodoID == "piece" {
				own = append(own, row)
				if row.LegacyAfter && row.State != db.TodoBlockerStateCancelled {
					want = append(want, row.TargetRef)
				}
			}
		}
		_, after := taskapp.IndexPrerequisites(batch)
		got := after["piece"]
		if !slices.Equal(got, want) {
			t.Fatalf("planning.after = %v, want %v in read order", got, want)
		}
		if err := topology.SetAfter(context.Background(), own, "piece", got, func() string { return "new" }); err != nil {
			t.Fatalf("writing back %v: %v", got, err)
		}
	})
}
