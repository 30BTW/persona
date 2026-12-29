package memoryapp

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func todoClosedWhen(ref string) *proto.AssistantEntryWhen {
	return qaWhen("limited", "", &proto.AssistantEntryWhenEnd{Event: "todo_closed", Ref: ref})
}

func TestTodoStateOfCompletionFlag(t *testing.T) {
	if got := TodoStateOf(false); got != TodoStateOpen {
		t.Fatalf("TodoStateOf(false) = %d, want TodoStateOpen", got)
	}
	if got := TodoStateOf(true); got != TodoStateClosed {
		t.Fatalf("TodoStateOf(true) = %d, want TodoStateClosed", got)
	}
	if TodoStateUnknown != 0 {
		t.Fatalf("TodoStateUnknown = %d, want zero value", TodoStateUnknown)
	}
	if TodoStateUnknown == TodoStateOpen || TodoStateUnknown == TodoStateClosed || TodoStateOpen == TodoStateClosed {
		t.Fatalf("todo states must be distinct: unknown=%d open=%d closed=%d", TodoStateUnknown, TodoStateOpen, TodoStateClosed)
	}
}

func TestWhenAllowsTodoStateTriState(t *testing.T) {
	place := CurrentPlace(SystemPersona, "", "qa-project", "qa-session")
	lookup := func(err error) func(string) int {
		return func(string) int {
			if err != nil {
				return TodoStateUnknown
			}
			return TodoStateOpen
		}
	}
	var seenRefs []string
	openLookup := func(ref string) int {
		seenRefs = append(seenRefs, ref)
		return TodoStateOpen
	}
	closedLookup := func(string) int { return TodoStateClosed }
	cases := []struct {
		name  string
		when  *proto.AssistantEntryWhen
		state func(string) int
		want  bool
	}{
		{"open keeps", todoClosedWhen(" qa-todo "), openLookup, true},
		{"closed hides", todoClosedWhen("qa-todo"), closedLookup, false},
		{"unknown hides", todoClosedWhen("qa-todo"), func(string) int { return TodoStateUnknown }, false},
		{"lookup error hides", todoClosedWhen("qa-todo"), lookup(errors.New("store unavailable")), false},
		{"nil callback hides", todoClosedWhen("qa-todo"), nil, false},
		{"empty ref hides", todoClosedWhen(""), openLookup, false},
		{"blank ref hides", todoClosedWhen(" \t "), openLookup, false},
		{"unexpected state hides", todoClosedWhen("qa-todo"), func(string) int { return 7 }, false},
		{"date end ignores closed todo", qaWhen("limited", "", &proto.AssistantEntryWhenEnd{Date: "2026-12"}), closedLookup, true},
		{"other event ignores closed todo", qaWhen("limited", "", &proto.AssistantEntryWhenEnd{Event: "other_event", Ref: "qa-todo"}), closedLookup, true},
		{"nil end ignores closed todo", qaWhen("limited", "", nil), closedLookup, true},
		{"elapsed date hides without todo", qaWhen("limited", "", &proto.AssistantEntryWhenEnd{Date: "2026-11"}), lookup(nil), false},
		{"future start hides open todo", qaWhen("limited", "2027", &proto.AssistantEntryWhenEnd{Event: "todo_closed", Ref: "qa-todo"}), lookup(nil), false},
		{"any mode keeps open todo", qaWhen("any", "", &proto.AssistantEntryWhenEnd{Event: "todo_closed", Ref: "qa-todo"}), lookup(nil), true},
		{"any mode hides closed todo", qaWhen("any", "", &proto.AssistantEntryWhenEnd{Event: "todo_closed", Ref: "qa-todo"}), closedLookup, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Allows(nil, nil, tc.when, place, false, "worker", qaNow, tc.state); got != tc.want {
				t.Fatalf("Allows = %v, want %v", got, tc.want)
			}
		})
	}
	if !slices.Equal(seenRefs, []string{"qa-todo"}) {
		t.Fatalf("callback refs = %q, want trimmed qa-todo only", seenRefs)
	}
}

func TestEntryApplicableTodoStateTriState(t *testing.T) {
	place := CurrentPlace(SystemPersona, "", "qa-project", "qa-session")
	when := todoClosedWhen("qa-todo")
	ext := proto.AssistantEntry{ID: proto.AssistantEntryID(ExtensionEntryIDPrefix + "qa-rule"), When: when}
	ledger := proto.AssistantEntry{ID: "entry-qa-ledger", When: when}
	dateOnly := proto.AssistantEntry{ID: proto.AssistantEntryID(ExtensionEntryIDPrefix + "qa-date"),
		When: qaWhen("limited", "", &proto.AssistantEntryWhenEnd{Date: "2026-12"})}
	open := func(string) int { return TodoStateOpen }
	closed := func(string) int { return TodoStateClosed }
	unknown := func(string) int { return TodoStateUnknown }
	cases := []struct {
		name  string
		entry proto.AssistantEntry
		check bool
		state func(string) int
		want  bool
	}{
		{"extension open keeps", ext, true, open, true},
		{"extension closed hides", ext, true, closed, false},
		{"extension unknown hides", ext, true, unknown, false},
		{"extension nil callback hides", ext, true, nil, false},
		{"switch off keeps closed extension", ext, false, closed, true},
		{"ledger entry ignores closed todo", ledger, true, closed, true},
		{"date only extension ignores closed todo", dateOnly, true, closed, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := EntryApplicable(tc.entry, tc.check, place, false, "worker", qaNow, tc.state); got != tc.want {
				t.Fatalf("EntryApplicable = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSceneApplicableTodoStateTriState(t *testing.T) {
	place := CurrentPlace(SystemPersona, "qa-space", "qa-project", "qa-session")
	ext := proto.AssistantEntry{ID: proto.AssistantEntryID(ExtensionEntryIDPrefix + "qa-rule"), When: todoClosedWhen("qa-todo")}
	dateOnly := proto.AssistantEntry{ID: proto.AssistantEntryID(ExtensionEntryIDPrefix + "qa-date"),
		When: qaWhen("limited", "", &proto.AssistantEntryWhenEnd{Date: "2026-12"})}
	open := func(string) int { return TodoStateOpen }
	closed := func(string) int { return TodoStateClosed }
	unknown := func(string) int { return TodoStateUnknown }
	for _, scene := range []struct {
		name  string
		scene Scene
	}{
		{"scoped scene", NewScene("qa-space", "work", nil, "")},
		{"unscoped scene", Scene{}},
	} {
		t.Run(scene.name, func(t *testing.T) {
			for _, tc := range []struct {
				name  string
				entry proto.AssistantEntry
				state func(string) int
				want  bool
			}{
				{"open keeps", ext, open, true},
				{"closed hides", ext, closed, false},
				{"unknown hides", ext, unknown, false},
				{"nil callback hides", ext, nil, false},
				{"date only entry ignores closed todo", dateOnly, closed, true},
			} {
				if got := scene.scene.Applicable(tc.entry, false, true, place, false, "worker", qaNow, tc.state); got != tc.want {
					t.Fatalf("%s: Applicable = %v, want %v", tc.name, got, tc.want)
				}
			}
		})
	}
}

func TestSelectEntriesTodoStateTriState(t *testing.T) {
	todoExt := proto.AssistantEntry{ID: ExtensionEntryIDPrefix + "qa-todo", Text: "qa todo bound",
		When: todoClosedWhen("qa-todo"), Scope: proto.AssistantEntryScope{Personal: true}}
	dateExt := proto.AssistantEntry{ID: ExtensionEntryIDPrefix + "qa-date", Text: "qa date bound",
		When: qaWhen("limited", "", &proto.AssistantEntryWhenEnd{Date: "2026-12"}), Scope: proto.AssistantEntryScope{Personal: true}}
	plainExt := proto.AssistantEntry{ID: ExtensionEntryIDPrefix + "qa-plain", Text: "qa plain",
		Scope: proto.AssistantEntryScope{Personal: true}}
	todoLedger := proto.AssistantEntry{ID: "entry-qa-todo", Text: "qa ledger", When: todoClosedWhen("qa-todo")}
	entries := []proto.AssistantEntry{todoExt, dateExt, plainExt, todoLedger}
	open := func(string) int { return TodoStateOpen }
	closed := func(string) int { return TodoStateClosed }
	unknown := func(string) int { return TodoStateUnknown }
	for _, tc := range []struct {
		name  string
		state func(string) int
		want  []string
	}{
		{"open keeps todo bound extension", open, EntryIDs(entries)},
		{"closed hides todo bound extension", closed, EntryIDs(entries[1:])},
		{"unknown hides todo bound extension", unknown, EntryIDs(entries[1:])},
		{"nil callback hides todo bound extension", nil, EntryIDs(entries[1:])},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := NewAssembly(Scene{}, RoleRecall, "qa").WithSource("", true, nil, false).
				WithMemory(true, CurrentPlace(SystemPersona, "", "qa-project", "qa-session"), false, "worker", qaNow, "en", tc.state).
				WithBudget(4096, false)
			selected, _ := SelectEntries(entries, f, knownGeneral, testUsage)
			if got := EntryIDs(selected); !slices.Equal(got, tc.want) {
				t.Fatalf("selected ids = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSelectEntitiesTodoStateTriState(t *testing.T) {
	todoEntry := Entry{record: wire.MemoryEntry{ID: "qa-todo", Layer: "interaction_rule", Text: "qa todo bound"}, when: todoClosedWhen("qa-todo")}
	plainEntry := Entry{record: wire.MemoryEntry{ID: "qa-plain", Layer: "interaction_rule", Text: "qa plain"}}
	entries := []Entry{todoEntry, plainEntry}
	open := func(string) int { return TodoStateOpen }
	closed := func(string) int { return TodoStateClosed }
	unknown := func(string) int { return TodoStateUnknown }
	for _, tc := range []struct {
		name  string
		state func(string) int
		want  []string
	}{
		{"open keeps todo bound entry", open, []string{"qa-todo", "qa-plain"}},
		{"closed hides todo bound entry", closed, []string{"qa-plain"}},
		{"unknown hides todo bound entry", unknown, []string{"qa-plain"}},
		{"nil callback hides todo bound entry", nil, []string{"qa-plain"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scene := NewScene("", "", nil, "")
			f := NewAssembly(scene, RoleRecall, "").WithSource("", true, nil, false).
				WithMemory(true, CurrentPlace(SystemPersona, "", "qa-project", "qa-session"), false, "worker", qaNow, "en", tc.state).
				WithBudget(4096, false)
			got := SelectEntities(entries, f, knownGeneral, testUsage)
			ids := make([]string, 0, len(got))
			for _, e := range got {
				ids = append(ids, e.ID())
			}
			if !slices.Equal(ids, tc.want) {
				t.Fatalf("selected entity ids = %v, want %v", ids, tc.want)
			}
		})
	}
}

func TestTodoStateApplicabilityProperties(t *testing.T) {
	place := CurrentPlace(SystemPersona, "", "qa-project", "qa-session")
	rapid.Check(t, func(rt *rapid.T) {
		done := rapid.Bool().Draw(rt, "done")
		state := TodoStateOf(done)
		if (state == TodoStateClosed) != done || state == TodoStateUnknown {
			rt.Fatalf("TodoStateOf(%v) = %d", done, state)
		}

		start := rapid.SampledFrom([]string{"", "2026", "2026-12", "2026-12-07", "2026-12-08", "2027", "2026-1"}).Draw(rt, "start")
		endDate := rapid.SampledFrom([]string{"", "2025", "2026-11", "2026-12-06", "2026-12-07", "2026-12-31", "2027"}).Draw(rt, "end date")
		event := rapid.SampledFrom([]string{"", "todo_closed", "other_event"}).Draw(rt, "end event")
		ref := rapid.SampledFrom([]string{"", " ", "qa-todo", " qa-todo ", "qa-other"}).Draw(rt, "ref")
		callbackState := rapid.SampledFrom([]int{TodoStateUnknown, TodoStateOpen, TodoStateClosed, -1, 2, 99}).Draw(rt, "callback state")
		hasCallback := rapid.Bool().Draw(rt, "has callback")
		mode := rapid.SampledFrom([]string{"limited", "any", "unstated"}).Draw(rt, "mode")

		w := &proto.AssistantEntryWhen{Mode: proto.AssistantEntryApplicabilityMode(mode), Start: start,
			End: &proto.AssistantEntryWhenEnd{Date: endDate, Event: event, Ref: ref}}
		var callback func(string) int
		if hasCallback {
			callback = func(string) int { return callbackState }
		}
		got := Allows(nil, nil, w, place, false, "worker", qaNow, callback)

		day := qaNow.Format("2006-01-02")
		want := true
		if start != "" && dateShapeOK(start) && day[:len(start)] < start {
			want = false
		}
		if endDate != "" && dateShapeOK(endDate) && day[:len(endDate)] > endDate {
			want = false
		}
		if event == "todo_closed" {
			trimmed := strings.TrimSpace(ref)
			if trimmed == "" || !hasCallback || callbackState != TodoStateOpen {
				want = false
			}
		}
		if got != want {
			rt.Fatalf("Allows(start=%q, endDate=%q, event=%q, ref=%q, hasCallback=%v, state=%d) = %v, want %v",
				start, endDate, event, ref, hasCallback, callbackState, got, want)
		}

		if event != "todo_closed" {
			noTodo := *w
			noTodo.End = &proto.AssistantEntryWhenEnd{Date: endDate, Event: event, Ref: ref}
			withOpen := Allows(nil, nil, &noTodo, place, false, "worker", qaNow, func(string) int { return TodoStateOpen })
			withClosed := Allows(nil, nil, &noTodo, place, false, "worker", qaNow, func(string) int { return TodoStateClosed })
			if withOpen != want || withClosed != want {
				rt.Fatalf("entry without todo_closed changed with callback: open=%v closed=%v want=%v", withOpen, withClosed, want)
			}
		}
	})
}

func TestTodoClosedReferenceProperties(t *testing.T) {
	place := CurrentPlace(SystemPersona, "", "qa-project", "qa-session")
	rapid.Check(t, func(rt *rapid.T) {
		ref := rapid.String().Draw(rt, "ref")
		state := rapid.IntRange(-10, 10).Draw(rt, "state")
		hasCallback := rapid.Bool().Draw(rt, "has callback")
		var callback func(string) int
		if hasCallback {
			callback = func(string) int { return state }
		}
		got := Allows(nil, nil, todoClosedWhen(ref), place, false, "worker", qaNow, callback)
		want := hasCallback && strings.TrimSpace(ref) != "" && state == TodoStateOpen
		if got != want {
			rt.Fatalf("Allows(todo_closed ref=%q, hasCallback=%v, state=%d) = %v, want %v",
				ref, hasCallback, state, got, want)
		}
	})
}

func TestWhenAllowsZeroTimeChecksTodoState(t *testing.T) {
	place := CurrentPlace(SystemPersona, "", "qa-project", "qa-session")
	open := func(string) int { return TodoStateOpen }
	closed := func(string) int { return TodoStateClosed }
	unknown := func(string) int { return TodoStateUnknown }
	cases := []struct {
		name  string
		when  *proto.AssistantEntryWhen
		state func(string) int
		want  bool
	}{
		{"zero time closed todo hides", todoClosedWhen("qa-todo"), closed, false},
		{"zero time unknown todo hides", todoClosedWhen("qa-todo"), unknown, false},
		{"zero time nil callback hides", todoClosedWhen("qa-todo"), nil, false},
		{"zero time empty ref hides", todoClosedWhen(""), open, false},
		{"zero time open todo keeps", todoClosedWhen("qa-todo"), open, true},
		{"zero time skips dates only", qaWhen("limited", "2027", &proto.AssistantEntryWhenEnd{Date: "2025"}), nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Allows(nil, nil, tc.when, place, false, "worker", time.Time{}, tc.state); got != tc.want {
				t.Fatalf("Allows with zero time = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestTodoClosedMalformedWindowStaysFailClosed(t *testing.T) {
	place := CurrentPlace(SystemPersona, "", "qa-project", "qa-session")
	open := func(string) int { return TodoStateOpen }
	cases := []struct {
		name string
		when *wire.MemoryWhen
	}{
		{"overlong ref", &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: strings.Repeat("r", whenEndRefMost+1)}}},
		{"overlong label", &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "qa-todo", Label: strings.Repeat("l", whenEndLabelMost+1)}}},
		{"bad start", &wire.MemoryWhen{Mode: "limited", Start: "2026/12/06", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "qa-todo"}}},
		{"bad end date", &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Date: "2026-13-01", Event: "todo_closed", Ref: "qa-todo"}}},
		{"bad mode", &wire.MemoryWhen{Mode: "forever", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "qa-todo"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entry := wire.MemoryEntry{ID: "qa-todo", Text: "qa: todo bound", Status: "active", When: tc.when}
			_, _, when, ok, drops := ValidateReported(entry)
			if !ok {
				t.Fatal("a malformed window must not drop the whole entry")
			}
			if len(drops) != 1 {
				t.Fatalf("drops = %v, want one when reason", drops)
			}
			if when == nil || when.End == nil || when.End.Event != "todo_closed" || strings.TrimSpace(when.End.Ref) != "" {
				t.Fatalf("explicit todo_closed window was not preserved fail-closed: %+v", when)
			}
			if Allows(nil, nil, when, place, false, "worker", qaNow, open) {
				t.Fatal("fail-closed todo_closed window must hide even with an open lookup")
			}
			ext := proto.AssistantEntry{ID: ExtensionEntryIDPrefix + "qa-todo", When: when}
			if EntryApplicable(ext, true, place, false, "worker", qaNow, open) {
				t.Fatal("applicability check must hide fail-closed todo_closed entry")
			}
			if !EntryApplicable(ext, false, place, false, "worker", qaNow, open) {
				t.Fatal("applicability switch off must keep the entry")
			}
		})
	}
	_, _, when, ok, _ := ValidateReported(wire.MemoryEntry{ID: "qa-bad-date", Text: "qa: bad date", Status: "active",
		When: &wire.MemoryWhen{Mode: "limited", Start: "2026/12/06"}})
	if !ok || when != nil {
		t.Fatalf("ordinary malformed date block changed compatibility behavior: ok=%v when=%+v", ok, when)
	}
}

type fakeTodoStateStore struct {
	rows map[string]db.TodoStateRow
	err  error
}

func (f fakeTodoStateStore) ReadTodoState(_ context.Context, id string) (db.TodoStateRow, error) {
	if f.err != nil {
		return db.TodoStateRow{}, f.err
	}
	row, ok := f.rows[id]
	if !ok {
		return db.TodoStateRow{}, db.ErrTodoNotFound
	}
	return row, nil
}

func TestTodoStateMapsStoreRowStates(t *testing.T) {
	doneAt := qaNow
	store := fakeTodoStateStore{rows: map[string]db.TodoStateRow{
		"open":   {State: db.TodoStateRecord{Lifecycle: "open", ExecutionState: "idle"}},
		"closed": {State: db.TodoStateRecord{Lifecycle: "closed", CloseReason: "user_done", ExecutionState: "idle"}},
		"start-failed": {State: db.TodoStateRecord{Lifecycle: "open", ExecutionState: "start_failed"},
			Legacy: db.TodoStateLegacy{DoneAt: &doneAt, StartError: "launch failed", UpdatedAt: qaNow}},
		"legacy-start-failed-cancelled": {Legacy: db.TodoStateLegacy{DoneAt: &doneAt, StartError: "launch failed", UpdatedAt: qaNow},
			SupervisionState: "cancelled", SupervisionReview: json.RawMessage(`{"verdict":"cancelled","at":"2026-12-07T10:01:00Z"}`)},
		"legacy-start-failed-open": {Legacy: db.TodoStateLegacy{DoneAt: &doneAt, StartError: "launch failed", UpdatedAt: qaNow},
			SupervisionState: "pending_review", SupervisionReview: json.RawMessage(`{"verdict":"pending_review","at":"2026-12-07T10:01:00Z"}`)},
		"legacy-start-failed-old-cancel": {Legacy: db.TodoStateLegacy{DoneAt: &doneAt, StartError: "launch failed", UpdatedAt: qaNow},
			SupervisionState: "cancelled", SupervisionReview: json.RawMessage(`{"verdict":"cancelled","at":"2026-12-07T09:59:00Z"}`)},
		"legacy-open":   {Legacy: db.TodoStateLegacy{UpdatedAt: qaNow}},
		"legacy-closed": {Legacy: db.TodoStateLegacy{DoneAt: &doneAt, DoneBy: "user", UpdatedAt: qaNow}},
		"someday":       {State: db.TodoStateRecord{Lifecycle: "someday", ExecutionState: "idle"}},
		"restore-error": {State: db.TodoStateRecord{Lifecycle: "bogus", ExecutionState: "idle"}},
		"zero-row":      {},
	}}
	queryErr := fakeTodoStateStore{err: errors.New("store unavailable")}
	cases := []struct {
		name  string
		store any
		ref   string
		want  int
	}{
		{"open", store, "open", TodoStateOpen},
		{"closed", store, "closed", TodoStateClosed},
		{"start failed stays open", store, "start-failed", TodoStateOpen},
		{"legacy start failed cancelled", store, "legacy-start-failed-cancelled", TodoStateClosed},
		{"legacy start failed still open", store, "legacy-start-failed-open", TodoStateOpen},
		{"legacy start failed older cancel stays open", store, "legacy-start-failed-old-cancel", TodoStateOpen},
		{"legacy open", store, "legacy-open", TodoStateOpen},
		{"legacy closed", store, "legacy-closed", TodoStateClosed},
		{"someday open", store, "someday", TodoStateOpen},
		{"restore error unknown", store, "restore-error", TodoStateUnknown},
		{"missing row unknown", store, "missing", TodoStateUnknown},
		{"zero row unknown", store, "zero-row", TodoStateUnknown},
		{"empty ref unknown", store, "", TodoStateUnknown},
		{"blank ref unknown", store, " \t ", TodoStateUnknown},
		{"query error unknown", queryErr, "open", TodoStateUnknown},
		{"nil store unknown", nil, "open", TodoStateUnknown},
		{"unsupported store unknown", struct{}{}, "open", TodoStateUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := TodoState(t.Context(), tc.store, tc.ref, qaNow); got != tc.want {
				t.Fatalf("TodoState = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestDispatchRechecksTodoBeforeDelivery(t *testing.T) {
	ctx := t.Context()
	candidateTodo := proto.AssistantEntry{ID: ExtensionEntryIDPrefix + "qa-candidate-todo", Text: "qa candidate todo", When: todoClosedWhen("qa-todo")}
	candidatePlain := proto.AssistantEntry{ID: ExtensionEntryIDPrefix + "qa-candidate-plain", Text: "qa candidate plain"}
	fallbackTodo := proto.AssistantEntry{ID: ExtensionEntryIDPrefix + "qa-fallback-todo", Text: "qa fallback todo", When: todoClosedWhen("qa-todo")}
	fallbackPlain := proto.AssistantEntry{ID: ExtensionEntryIDPrefix + "qa-fallback-plain", Text: "qa fallback plain"}
	state, allow := TodoStateOpen, true
	todoState := func(_ context.Context, ref string) int {
		if ref != "qa-todo" {
			return TodoStateUnknown
		}
		return state
	}
	d := NewDispatch([]proto.AssistantEntry{candidateTodo, candidatePlain}, []proto.AssistantEntry{fallbackTodo, fallbackPlain}, "English",
		func(context.Context) bool { return allow }).WithTodoState(todoState)
	deliver := func() string {
		template := "qa task\n" + d.Slot() + "\nqa end"
		params := map[string]any{"prompt": template}
		out := ResolveDispatch(d.Bind(ctx), params).(map[string]any)["prompt"].(string)
		if strings.Contains(out, d.Slot()) {
			t.Fatalf("slot remained in delivery: %q", out)
		}
		return out
	}
	check := func(name, text string, present, absent, ids []string) {
		t.Helper()
		for _, want := range present {
			if !strings.Contains(text, want) {
				t.Fatalf("%s: delivery lacks %q: %q", name, want, text)
			}
		}
		for _, want := range absent {
			if strings.Contains(text, want) {
				t.Fatalf("%s: delivery still carries %q: %q", name, want, text)
			}
		}
		if got := EntryIDs(d.Delivered()); !slices.Equal(got, ids) {
			t.Fatalf("%s: delivered ids = %v, want %v", name, got, ids)
		}
	}
	check("open candidate", deliver(),
		[]string{"qa candidate todo", "qa candidate plain"},
		[]string{"qa fallback todo", "qa fallback plain"},
		[]string{string(candidateTodo.ID), string(candidatePlain.ID)})
	state = TodoStateClosed
	check("closed candidate", deliver(),
		[]string{"qa candidate plain"},
		[]string{"qa candidate todo", "qa fallback todo", "qa fallback plain"},
		[]string{string(candidatePlain.ID)})
	state, allow = TodoStateOpen, false
	check("open fallback", deliver(),
		[]string{"qa fallback todo", "qa fallback plain"},
		[]string{"qa candidate todo", "qa candidate plain"},
		[]string{string(fallbackTodo.ID), string(fallbackPlain.ID)})
	state = TodoStateClosed
	check("closed fallback", deliver(),
		[]string{"qa fallback plain"},
		[]string{"qa fallback todo", "qa candidate todo", "qa candidate plain"},
		[]string{string(fallbackPlain.ID)})
}

func TestDispatchRechecksTodoWithoutGrantSwitch(t *testing.T) {
	ctx := t.Context()
	todoEntry := proto.AssistantEntry{ID: ExtensionEntryIDPrefix + "qa-todo", Text: "qa todo only", When: todoClosedWhen("qa-todo")}
	plainEntry := proto.AssistantEntry{ID: ExtensionEntryIDPrefix + "qa-plain", Text: "qa plain only"}
	state := TodoStateOpen
	d := NewDispatch([]proto.AssistantEntry{todoEntry, plainEntry}, nil, "English", nil).WithTodoState(func(_ context.Context, ref string) int {
		if ref != "qa-todo" {
			return TodoStateUnknown
		}
		return state
	})
	deliver := func() string {
		template := "qa task\n" + d.Slot() + "\nqa end"
		if strings.Contains(template, "qa todo only") {
			t.Fatalf("todo-bound entry was rendered before delivery: %q", template)
		}
		out := ResolveDispatch(d.Bind(ctx), map[string]any{"prompt": template}).(map[string]any)["prompt"].(string)
		if strings.Contains(out, d.Slot()) {
			t.Fatalf("slot remained in delivery: %q", out)
		}
		return out
	}
	out := deliver()
	if !strings.Contains(out, "qa todo only") || !strings.Contains(out, "qa plain only") {
		t.Fatalf("open delivery lacks entries: %q", out)
	}
	state = TodoStateClosed
	out = deliver()
	if strings.Contains(out, "qa todo only") || !strings.Contains(out, "qa plain only") {
		t.Fatalf("closed delivery kept todo-bound entry or lost plain entry: %q", out)
	}
	if got := EntryIDs(d.Delivered()); !slices.Equal(got, []string{string(plainEntry.ID)}) {
		t.Fatalf("delivered ids = %v, want plain only", got)
	}
}

func TestDeferredDispatchKeepsTemplateUntilSend(t *testing.T) {
	ctx := t.Context()
	todoEntry := proto.AssistantEntry{ID: ExtensionEntryIDPrefix + "qa-deferred-todo", Text: "qa deferred todo", When: todoClosedWhen("qa-todo")}
	plainEntry := proto.AssistantEntry{ID: ExtensionEntryIDPrefix + "qa-deferred-plain", Text: "qa deferred plain"}
	state := TodoStateOpen
	d := NewDispatch([]proto.AssistantEntry{todoEntry, plainEntry}, nil, "English", nil).WithTodoState(func(_ context.Context, ref string) int {
		if ref != "qa-todo" {
			return TodoStateUnknown
		}
		return state
	})
	callCtx := DeferDispatch(d.Bind(ctx))
	template := "qa task\n" + d.Slot() + "\nqa end"
	params := map[string]any{"prompt": template}
	if got := SyncDispatch(callCtx, params).(map[string]any)["prompt"].(string); got != template {
		t.Fatalf("unresolved sync changed the template: %q", got)
	}
	state = TodoStateClosed
	receipt, qd := PrepareQueuedDispatch(callCtx, params, true)
	if qd != nil {
		t.Fatalf("receipt preparation unexpectedly returned queued dispatch: %+v", qd)
	}
	if receiptText := receipt["prompt"].(string); strings.Contains(receiptText, "qa deferred todo") || !strings.Contains(receiptText, "qa deferred plain") {
		t.Fatalf("receipt did not keep plain-only static text: %q", receiptText)
	}
	if got := SyncDispatch(callCtx, params).(map[string]any)["prompt"].(string); got != template {
		t.Fatalf("receipt preparation marked a send and changed the template: %q", got)
	}
	wire := ResolveDispatch(callCtx, map[string]any{"prompt": template}).(map[string]any)["prompt"].(string)
	if strings.Contains(wire, "qa deferred todo") || !strings.Contains(wire, "qa deferred plain") {
		t.Fatalf("delivery at send did not hide the closed to-do entry: %q", wire)
	}
	got := SyncDispatch(callCtx, params).(map[string]any)["prompt"].(string)
	if got != wire {
		t.Fatalf("synced params = %q, want sent block %q", got, wire)
	}
	if got := DeferDispatch(callCtx); got != callCtx {
		t.Fatal("deferring an already deferred dispatch replaced its send state")
	}
	state = TodoStateOpen
	if got := SyncDispatch(callCtx, params).(map[string]any)["prompt"].(string); got != wire {
		t.Fatalf("sync after send re-resolved the block: %q, want %q", got, wire)
	}
	plain := NewDispatch([]proto.AssistantEntry{plainEntry}, nil, "English", nil)
	plainParams := map[string]any{"prompt": "before " + plain.Slot() + " after"}
	if got := SyncDispatch(plain.Bind(ctx), plainParams).(map[string]any)["prompt"].(string); got != plainParams["prompt"] {
		t.Fatalf("unbound dispatch changed params: %q", got)
	}
}
