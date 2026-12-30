package book

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
)

// The row is filled by reflection, so a field added later is covered without a line here.
func TestCopyTodoSharesNothing(t *testing.T) {
	filled := func() *Todo {
		row := &Todo{}
		populateJSONValue(reflect.ValueOf(row).Elem(), time.Now(), map[reflect.Type]int{})
		return row
	}
	row, parked := filled(), filled()
	parked.DoneAt, parked.Supervision.State = nil, ReviewParked
	parked.Supervision.Reviews[0].Verdict = ReviewParked
	for name, r := range map[string]*Todo{"done": row, "parked": parked} {
		got := CopyTodo(r)
		if shared := sharedPaths("Todo", reflect.ValueOf(*r), reflect.ValueOf(got)); len(shared) != 0 {
			t.Errorf("%s: the copy shares with the row:\n%s", name, strings.Join(shared, "\n"))
		}
	}
	if CopyTodo(parked).Supervision.Parked == nil {
		t.Fatal("the parked row did not exercise the parking view")
	}
}

// sharedPaths lists where a and b point at the same memory.
func sharedPaths(path string, a, b reflect.Value) []string {
	if a.Type() == reflect.TypeFor[time.Time]() || a.Type() == reflect.TypeFor[*briefs.Entry]() {
		return nil // no caller can change either
	}
	var out []string
	switch a.Kind() {
	case reflect.Pointer:
		if a.IsNil() || b.IsNil() {
			return nil
		}
		if a.Pointer() == b.Pointer() {
			return []string{path}
		}
		return sharedPaths(path, a.Elem(), b.Elem())
	case reflect.Struct:
		for i := range a.NumField() {
			out = append(out, sharedPaths(path+"."+a.Type().Field(i).Name, a.Field(i), b.Field(i))...)
		}
	case reflect.Slice:
		if a.Len() != 0 && b.Len() != 0 && a.Pointer() == b.Pointer() {
			return []string{path}
		}
		for i := range min(a.Len(), b.Len()) {
			out = append(out, sharedPaths(path+"[]", a.Index(i), b.Index(i))...)
		}
	case reflect.Map:
		if a.IsNil() || b.IsNil() {
			return nil
		}
		if a.Pointer() == b.Pointer() {
			return []string{path}
		}
		for _, key := range a.MapKeys() {
			if other := b.MapIndex(key); other.IsValid() {
				out = append(out, sharedPaths(path+"[]", a.MapIndex(key), other)...)
			}
		}
	}
	return out
}

func TestQueryResultsDoNotReachTheRow(t *testing.T) {
	const pr = "https://github.com/example/app/pull/7"
	released := time.Now()
	rows := map[string]*Todo{"t": {ID: "t", PRStatus: &stages.TodoPRStatus{URL: pr, State: "open"},
		OtherPRs: []stages.TodoPRStatus{{URL: pr + "1", State: "open"}}, ToolEnv: map[string]string{"BIN": "a"},
		Agents: []TodoAgent{{MachineID: "box", SessionID: "s1", ReleasedAt: &released}}}}
	got := MergeTrainRows(rows)[0]
	got.PRStatus.State, got.OtherPRs[0].State, got.ToolEnv["BIN"] = "merged", "merged", "b"
	*got.Agents[0].ReleasedAt = time.Time{}
	for key, fact := range LocalBlockerFacts(rows) {
		if fact.IsMerged() {
			t.Errorf("a changed copy merged %s in the book", key)
		}
	}
	if snap, _ := RowSnapshot(rows, "t"); snap.ToolEnv["BIN"] != "a" || snap.Agents[0].ReleasedAt.IsZero() {
		t.Errorf("a changed copy reached the row: %+v", snap)
	}
}
