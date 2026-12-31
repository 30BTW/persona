package kbtools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbrel"
	"pgregory.net/rapid"
)

type fakeSearchTodoStore struct {
	rows map[string]db.TodoStateRow
	err  error
}

func (f fakeSearchTodoStore) ReadTodoState(_ context.Context, id string) (db.TodoStateRow, error) {
	if f.err != nil {
		return db.TodoStateRow{}, f.err
	}
	row, ok := f.rows[id]
	if !ok {
		return db.TodoStateRow{}, db.ErrTodoNotFound
	}
	return row, nil
}

func TestKBSearchTodoCheckToggleAndFailClosed(t *testing.T) {
	h := newHost(t)
	if _, err := h.e.ApplyUser(kb.KindProject, "warehouse", kb.UserUpdate{}); err != nil {
		t.Fatal(err)
	}
	reader := semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{
			{
				ID:        "todo-bound-closed",
				Text:      "Warehouse task note bound to a to-do.",
				SourceRef: "project:warehouse",
				Status:    "active",
				When: &wire.MemoryWhen{
					Mode: "limited",
					End:  &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-1"},
				},
			},
			{
				ID:        "plain-note",
				Text:      "Warehouse evergreen summary.",
				SourceRef: "project:warehouse",
				Status:    "active",
			},
		}}}
	})
	ctx := WithMemoryPersonal(kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true}), true)

	// Switch off (default / WithTodoStoreIf(false, ...)) follows the one-step rollback contract.
	for _, tc := range []struct {
		name string
		opts []Option
	}{
		{"default off", nil},
		{"WithTodoStoreIf false", []Option{WithTodoStoreIf(false, nil)}},
		{"WithTodoStateIf false", []Option{WithTodoStateIf(false, func(context.Context, string) int { return memoryapp.TodoStateClosed })}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := NewWithSync(h, reader, tc.opts...).Tool(ctx, "kb_search", []byte(`{"query":"warehouse"}`))
			if err != nil {
				t.Fatal(err)
			}
			matches := semanticResults(t, out)
			if len(matches) != 2 {
				t.Fatalf("%s filtered todo-bound entry while switch is off: %+v", tc.name, matches)
			}
		})
	}

	// Switch on with nil lookup or nil store fails closed on todo-bound entries while keeping plain entries.
	for _, tc := range []struct {
		name string
		opts []Option
	}{
		{"WithTodoState nil", []Option{WithTodoState(nil)}},
		{"WithTodoStore nil", []Option{WithTodoStore(nil)}},
		{"WithTodoStoreIf true nil", []Option{WithTodoStoreIf(true, nil)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := NewWithSync(h, reader, tc.opts...).Tool(ctx, "kb_search", []byte(`{"query":"warehouse"}`))
			if err != nil {
				t.Fatal(err)
			}
			matches := semanticResults(t, out)
			if len(matches) != 1 || matches[0].Text != "Warehouse evergreen summary." {
				t.Fatalf("%s leaked todo-bound entry: %+v", tc.name, matches)
			}
		})
	}
}

func TestKBSearchTodoTriStateWithStore(t *testing.T) {
	h := newHost(t)
	if _, err := h.e.ApplyUser(kb.KindProject, "warehouse", kb.UserUpdate{}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	store := fakeSearchTodoStore{rows: map[string]db.TodoStateRow{
		"todo-open":    {State: db.TodoStateRecord{Lifecycle: "open", ExecutionState: "idle"}},
		"todo-someday": {State: db.TodoStateRecord{Lifecycle: "someday", ExecutionState: "idle"}},
		"todo-closed":  {State: db.TodoStateRecord{Lifecycle: "closed", CloseReason: "user_done", ExecutionState: "idle"}},
		"todo-legacy-cancelled": {
			Legacy:            db.TodoStateLegacy{DoneAt: &now, StartError: "launch failed", UpdatedAt: now},
			SupervisionState:  "cancelled",
			SupervisionReview: json.RawMessage(`{"verdict":"cancelled","at":"2026-12-07T10:01:00Z"}`),
		},
		"todo-corrupt": {State: db.TodoStateRecord{Lifecycle: "bogus", ExecutionState: "idle"}},
	}}
	entries := []wire.MemoryEntry{
		{
			ID: "open-todo", Text: "Warehouse open to-do note.", SourceRef: "project:warehouse", Status: "active",
			When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: " todo-open "}},
		},
		{
			ID: "someday-todo", Text: "Warehouse someday to-do note.", SourceRef: "project:warehouse", Status: "active",
			When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-someday"}},
		},
		{
			ID: "closed-todo", Text: "Warehouse closed to-do note.", SourceRef: "project:warehouse", Status: "active",
			When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-closed"}},
		},
		{
			ID: "legacy-cancel-todo", Text: "Warehouse legacy cancelled note.", SourceRef: "project:warehouse", Status: "active",
			When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-legacy-cancelled"}},
		},
		{
			ID: "missing-todo", Text: "Warehouse missing to-do note.", SourceRef: "project:warehouse", Status: "active",
			When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-missing"}},
		},
		{
			ID: "corrupt-todo", Text: "Warehouse corrupt to-do note.", SourceRef: "project:warehouse", Status: "active",
			When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-corrupt"}},
		},
		{
			ID: "empty-ref-todo", Text: "Warehouse empty ref note.", SourceRef: "project:warehouse", Status: "active",
			When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "   "}},
		},
		{
			ID: "malformed-todo", Text: "Warehouse malformed window note.", SourceRef: "project:warehouse", Status: "active",
			When: &wire.MemoryWhen{Mode: "forever", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-open"}},
		},
		{
			ID: "date-only", Text: "Warehouse date-only note.", SourceRef: "project:warehouse", Status: "active",
			When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Date: "2026-12"}},
		},
		{
			ID: "plain", Text: "Warehouse plain note.", SourceRef: "project:warehouse", Status: "active",
		},
	}
	reader := semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: entries}}
	})
	ctx := WithMemoryPersonal(kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true}), true)

	run := func(opts ...Option) []string {
		t.Helper()
		out, err := NewWithSync(h, reader, opts...).Tool(ctx, "kb_search", []byte(`{"query":"warehouse"}`))
		if err != nil {
			t.Fatal(err)
		}
		matches := semanticResults(t, out)
		got := make([]string, 0, len(matches))
		for _, m := range matches {
			got = append(got, m.Text)
		}
		return got
	}

	got := run(WithTodoStoreIf(true, store))
	want := []string{
		"Warehouse open to-do note.",
		"Warehouse someday to-do note.",
		"Warehouse date-only note.",
		"Warehouse plain note.",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("with live store got %q, want %q", got, want)
	}
	if gotOff := run(WithTodoStoreIf(false, store)); len(gotOff) != len(entries) {
		t.Fatalf("WithTodoStoreIf(false) got %d matches, want all %d", len(gotOff), len(entries))
	}

	nonTodoOnly := []string{"Warehouse date-only note.", "Warehouse plain note."}
	for _, tc := range []struct {
		name string
		opts []Option
	}{
		{"store query error", []Option{WithTodoStore(fakeSearchTodoStore{err: errors.New("store unavailable")})}},
		{"nil store", []Option{WithTodoStore(nil)}},
		{"unsupported store", []Option{WithTodoStore(struct{}{})}},
		{"nil lookup with check on", []Option{WithTodoState(nil)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := run(tc.opts...); strings.Join(got, "|") != strings.Join(nonTodoOnly, "|") {
				t.Fatalf("%s got %q, want %q", tc.name, got, nonTodoOnly)
			}
		})
	}
}

func TestKBSearchTodoLookupMemoizesWithinCall(t *testing.T) {
	h := newHost(t)
	if _, err := h.e.ApplyUser(kb.KindProject, "warehouse", kb.UserUpdate{}); err != nil {
		t.Fatal(err)
	}
	reader := semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{
			{
				ID: "a", Text: "Warehouse first note.", SourceRef: "project:warehouse", Status: "active",
				When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-shared"}},
			},
			{
				ID: "b", Text: "Warehouse second note.", SourceRef: "project:warehouse", Status: "active",
				When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-shared"}},
			},
		}}}
	})
	lookups := 0
	ctx := WithMemoryPersonal(kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true}), true)
	out, err := NewWithSync(h, reader, WithTodoState(func(_ context.Context, ref string) int {
		lookups++
		if ref == "todo-shared" {
			return memoryapp.TodoStateOpen
		}
		return memoryapp.TodoStateUnknown
	})).Tool(ctx, "kb_search", []byte(`{"query":"warehouse"}`))
	if err != nil {
		t.Fatal(err)
	}
	if matches := semanticResults(t, out); len(matches) != 2 {
		t.Fatalf("matches = %+v, want 2", matches)
	}
	if lookups != 1 {
		t.Fatalf("lookups = %d, want 1 memoized lookup per search call", lookups)
	}
}

func TestKBSearchTodoTriStateProperties(t *testing.T) {
	h := newHost(t)
	if _, err := h.e.ApplyUser(kb.KindProject, "warehouse", kb.UserUpdate{}); err != nil {
		t.Fatal(err)
	}
	ctx := WithMemoryPersonal(kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true}), true)

	rapid.Check(t, func(rt *rapid.T) {
		todoCheck := rapid.Bool().Draw(rt, "todoCheck")
		hasWhen := rapid.Bool().Draw(rt, "hasWhen")
		event := rapid.SampledFrom([]string{"", "todo_closed"}).Draw(rt, "event")
		ref := rapid.SampledFrom([]string{"", " ", "todo-a", " todo-a ", "todo-b"}).Draw(rt, "ref")
		badMode := rapid.Bool().Draw(rt, "badMode")
		hasLookup := rapid.Bool().Draw(rt, "hasLookup")
		state := rapid.SampledFrom([]int{
			memoryapp.TodoStateUnknown,
			memoryapp.TodoStateOpen,
			memoryapp.TodoStateClosed,
			-1, 3, 42,
		}).Draw(rt, "state")

		entry := wire.MemoryEntry{
			ID:        "prop-entry",
			Text:      "Warehouse property note.",
			SourceRef: "project:warehouse",
			Status:    "active",
		}
		if hasWhen {
			mode := "limited"
			if badMode {
				mode = "invalid_mode"
			}
			end := &wire.MemoryWhenEnd{Event: event, Ref: ref}
			if event == "" {
				end = &wire.MemoryWhenEnd{Date: "2026-12"}
			}
			entry.When = &wire.MemoryWhen{Mode: mode, End: end}
		}

		reader := semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
			return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{entry}}}
		})
		var opts []Option
		if todoCheck {
			var lookup func(context.Context, string) int
			if hasLookup {
				lookup = func(context.Context, string) int { return state }
			}
			opts = append(opts, WithTodoState(lookup))
		}
		matches, _ := NewWithSync(h, reader, opts...).searchRecall(ctx, h.e, "warehouse", "", true)

		want := true
		if todoCheck && hasWhen && event == "todo_closed" {
			want = !badMode && hasLookup && strings.TrimSpace(ref) != "" && state == memoryapp.TodoStateOpen
		}
		if got := len(matches) == 1; got != want {
			rt.Fatalf("searchRecall(todoCheck=%v hasWhen=%v event=%q ref=%q badMode=%v hasLookup=%v state=%d) = %v, want %v",
				todoCheck, hasWhen, event, ref, badMode, hasLookup, state, got, want)
		}
	})
}

type fakeSceneTrustedProvider struct {
	configured bool
	gen        uint64
	bumpOnRead bool
	reads      []extmgr.MemorySourceRead
	delayCtx   bool
}

func (p *fakeSceneTrustedProvider) MemorySceneConfigured() bool     { return p.configured }
func (p *fakeSceneTrustedProvider) MemorySourcesGeneration() uint64 { return p.gen }
func (p *fakeSceneTrustedProvider) MemorySceneReads(ctx context.Context, _ extmgr.MemoryReadBounds, _ wire.MemoryEntriesParams) []extmgr.MemorySourceRead {
	if p.delayCtx {
		<-ctx.Done()
		return nil
	}
	if p.bumpOnRead {
		p.gen++
	}
	return p.reads
}

func TestReadTrustedEntriesSceneConfiguredModes(t *testing.T) {
	scene := memoryapp.NewScene("", "general", nil, "").WithQuery("warehouse rollout")
	entry := wire.MemoryEntry{
		ID: "todo-1", Text: "Warehouse todo note", Status: "active", SourceRef: "project:warehouse",
		When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-closed"}},
	}

	t.Run("scene configured returns validated entries including source-ref rows", func(t *testing.T) {
		prov := &fakeSceneTrustedProvider{
			configured: true,
			gen:        1,
			reads: []extmgr.MemorySourceRead{{
				Extension:    "qa-scene",
				SceneMatched: true,
				Pages:        []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{entry}}},
			}},
		}
		batchCalled := false
		entries, ok := ReadTrustedEntries(t.Context(), prov, scene, func(context.Context) ([]memoryapp.Entry, bool) {
			batchCalled = true
			return nil, false
		})
		if !ok || batchCalled || len(entries) != 1 || entries[0].ID() != "todo-1" {
			t.Fatalf("ReadTrustedEntries = (len=%d ok=%v batchCalled=%v)", len(entries), ok, batchCalled)
		}
	})

	t.Run("scene configured healthy empty page returns ok=true", func(t *testing.T) {
		prov := &fakeSceneTrustedProvider{
			configured: true,
			gen:        1,
			reads:      []extmgr.MemorySourceRead{{Extension: "qa-scene", SceneMatched: true, Pages: []wire.MemoryEntriesResult{{Tagged: true}}}},
		}
		entries, ok := ReadTrustedEntries(t.Context(), prov, scene, nil)
		if !ok || len(entries) != 0 {
			t.Fatalf("empty healthy scene = (len=%d ok=%v), want (0, true)", len(entries), ok)
		}
	})

	t.Run("scene configured errors, drift, timeout, empty reads, or empty query fail closed", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			ctx   func() context.Context
			prov  any
			scene memoryapp.Scene
		}{
			{
				name:  "source error",
				ctx:   func() context.Context { return t.Context() },
				prov:  &fakeSceneTrustedProvider{configured: true, gen: 1, reads: []extmgr.MemorySourceRead{{Extension: "qa-scene", Err: errors.New("boom")}}},
				scene: scene,
			},
			{
				name:  "generation drift",
				ctx:   func() context.Context { return t.Context() },
				prov:  &fakeSceneTrustedProvider{configured: true, gen: 1, bumpOnRead: true, reads: []extmgr.MemorySourceRead{{Extension: "qa-scene", SceneMatched: true}}},
				scene: scene,
			},
			{
				name:  "empty reads",
				ctx:   func() context.Context { return t.Context() },
				prov:  &fakeSceneTrustedProvider{configured: true, gen: 1},
				scene: scene,
			},
			{
				name:  "empty query",
				ctx:   func() context.Context { return t.Context() },
				prov:  &fakeSceneTrustedProvider{configured: true, gen: 1, reads: []extmgr.MemorySourceRead{{Extension: "qa-scene", SceneMatched: true}}},
				scene: memoryapp.NewScene("", "general", nil, ""),
			},
			{
				name: "cancelled context",
				ctx: func() context.Context {
					c, cancel := context.WithCancel(t.Context())
					cancel()
					return c
				},
				prov:  &fakeSceneTrustedProvider{configured: true, gen: 1, delayCtx: true},
				scene: scene,
			},
			{
				name:  "nil provider",
				ctx:   func() context.Context { return t.Context() },
				prov:  nil,
				scene: scene,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if entries, ok := ReadTrustedEntries(tc.ctx(), tc.prov, tc.scene, nil); ok || len(entries) != 0 {
					t.Fatalf("%s = (%v, %v), want (nil, false)", tc.name, entries, ok)
				}
			})
		}
	})

	t.Run("scene configured preserves colliding local IDs across multiple extensions", func(t *testing.T) {
		prov := &fakeSceneTrustedProvider{
			configured: true,
			gen:        1,
			reads: []extmgr.MemorySourceRead{
				{
					Extension:    "ext-a",
					SceneMatched: true,
					Pages: []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{
						{ID: "shared-id", Text: "ext-a plain", Status: "active"},
					}}},
				},
				{
					Extension:    "ext-b",
					SceneMatched: true,
					Pages: []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{
						{
							ID: "shared-id", Text: "ext-b closed todo", Status: "active",
							When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-closed"}},
						},
					}}},
				},
			},
		}
		entries, ok := ReadTrustedEntries(t.Context(), prov, scene, nil)
		if !ok || len(entries) != 2 {
			t.Fatalf("ReadTrustedEntries colliding = (len=%d ok=%v), want (2, true)", len(entries), ok)
		}
		todoFn := func(ref string) int {
			if ref == "todo-closed" {
				return memoryapp.TodoStateClosed
			}
			return memoryapp.TodoStateUnknown
		}
		if !memoryapp.RecallTodoAllows(entries, "ext-a", "shared-id", todoFn) {
			t.Fatal("ext-a plain item unexpectedly blocked")
		}
		if memoryapp.RecallTodoAllows(entries, "ext-b", "shared-id", todoFn) {
			t.Fatal("ext-b closed todo item bypassed scene trusted read collision")
		}
		idx, ok := ReadTrustedIndex(t.Context(), prov, scene, nil)
		if !ok || !idx.Allows("ext-a", "shared-id", todoFn) || idx.Allows("ext-b", "shared-id", todoFn) {
			t.Fatalf("ReadTrustedIndex colliding failed: ok=%v", ok)
		}
	})

	t.Run("non-scene provider delegates to loadBatch", func(t *testing.T) {
		prov := &fakeSceneTrustedProvider{configured: false}
		entries, ok := ReadTrustedEntries(t.Context(), prov, scene, func(context.Context) ([]memoryapp.Entry, bool) {
			e, _, _ := memoryapp.FromWire(entry)
			return []memoryapp.Entry{e.AtSource("qa-batch", true, true)}, true
		})
		if !ok || len(entries) != 1 || entries[0].ID() != "todo-1" {
			t.Fatalf("non-scene batch delegate = (%+v, %v)", entries, ok)
		}
	})
}
