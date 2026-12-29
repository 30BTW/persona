package memoryapp

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"pgregory.net/rapid"
)

func mustEntry(t *testing.T, source string, w wire.MemoryEntry) Entry {
	t.Helper()
	e, ok, _ := FromWire(w)
	if !ok {
		t.Fatalf("FromWire(%+v) failed", w)
	}
	return e.AtSource(source, true, true)
}

func TestRecallTodoAllowsTriStateAndSourceIsolation(t *testing.T) {
	entries := []Entry{
		mustEntry(t, "ext-a", wire.MemoryEntry{
			ID: "open-item", Text: "open todo", Status: "active",
			When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: " todo-open "}},
		}),
		mustEntry(t, "ext-a", wire.MemoryEntry{
			ID: "closed-item", Text: "closed todo", Status: "active",
			When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-closed"}},
		}),
		mustEntry(t, "ext-a", wire.MemoryEntry{
			ID: "unknown-item", Text: "unknown todo", Status: "active",
			When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-missing"}},
		}),
		mustEntry(t, "ext-a", wire.MemoryEntry{
			ID: "malformed-item", Text: "malformed todo", Status: "active",
			When: &wire.MemoryWhen{Mode: "forever", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-open"}},
		}),
		mustEntry(t, "ext-a", wire.MemoryEntry{
			ID: "shared-id", Text: "ext-a closed", Status: "active",
			When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-closed"}},
		}),
		mustEntry(t, "ext-b", wire.MemoryEntry{
			ID: "shared-id", Text: "ext-b plain", Status: "active",
		}),
		mustEntry(t, "ext-a", wire.MemoryEntry{
			ID: "date-only", Text: "date only", Status: "active",
			When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Date: "2026-12"}},
		}),
		mustEntry(t, "ext-a", wire.MemoryEntry{
			ID: "plain-item", Text: "plain", Status: "active",
		}),
	}

	state := func(ref string) int {
		switch ref {
		case "todo-open":
			return TodoStateOpen
		case "todo-closed":
			return TodoStateClosed
		default:
			return TodoStateUnknown
		}
	}

	cases := []struct {
		name   string
		source string
		itemID wire.MemoryRecallItemID
		state  func(string) int
		want   bool
	}{
		{"open allowed", "ext-a", "open-item", state, true},
		{"open with prefix allowed", "ext-a", ExtensionEntryIDPrefix + "open-item", state, true},
		{"closed hidden", "ext-a", "closed-item", state, false},
		{"closed with prefix hidden", "ext-a", ExtensionEntryIDPrefix + "closed-item", state, false},
		{"unknown hidden", "ext-a", "unknown-item", state, false},
		{"nil state hides todo bound", "ext-a", "open-item", nil, false},
		{"malformed todo_closed hidden even with open lookup", "ext-a", "malformed-item", state, false},
		{"cross-source closed hides ext-a", "ext-a", "shared-id", state, false},
		{"cross-source plain allows ext-b", "ext-b", "shared-id", state, true},
		{"empty source fails closed across colliding sources", "", "shared-id", state, false},
		{"date-only unaffected even without todo state", "ext-a", "date-only", nil, true},
		{"plain unaffected even without todo state", "ext-a", "plain-item", nil, true},
		{"dynamic non-catalog id unaffected", "ext-a", "dynamic-only", nil, true},
		{"empty item id fails closed", "ext-a", "", state, false},
		{"blank item id fails closed", "ext-a", "   ", state, false},
		{"bare prefix item id fails closed", "ext-a", ExtensionEntryIDPrefix, state, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := RecallTodoAllows(entries, tc.source, tc.itemID, tc.state); got != tc.want {
				t.Fatalf("RecallTodoAllows(%q, %q) = %v, want %v", tc.source, tc.itemID, got, tc.want)
			}
		})
	}
}

func TestRecallTodoGuardMemoizationAndFailClosedErrors(t *testing.T) {
	entries := []Entry{
		mustEntry(t, "ext-a", wire.MemoryEntry{
			ID: "a", Text: "first", Status: "active",
			When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-1"}},
		}),
		mustEntry(t, "ext-a", wire.MemoryEntry{
			ID: "b", Text: "second", Status: "active",
			When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-1"}},
		}),
		mustEntry(t, "ext-a", wire.MemoryEntry{ID: "plain", Text: "plain", Status: "active"}),
	}

	loads, todoCalls := 0, 0
	guard := RecallTodoGuard(
		func(context.Context) ([]Entry, bool) {
			loads++
			return entries, true
		},
		func(_ context.Context, ref string) int {
			todoCalls++
			if ref == "todo-1" {
				return TodoStateOpen
			}
			return TodoStateUnknown
		},
	)
	if !guard(t.Context(), "ext-a", "a") || !guard(t.Context(), "ext-a", "b") || !guard(t.Context(), "ext-a", "plain") {
		t.Fatal("expected open and plain items to pass")
	}
	if loads != 1 || todoCalls != 1 {
		t.Fatalf("loads=%d todoCalls=%d, want 1 and 1", loads, todoCalls)
	}

	// Failed trusted-entry load fails closed on every item (including plain items).
	failGuard := RecallTodoGuard(func(context.Context) ([]Entry, bool) { return nil, false }, func(context.Context, string) int { return TodoStateOpen })
	if failGuard(t.Context(), "ext-a", "plain") || failGuard(t.Context(), "ext-a", "a") {
		t.Fatal("failed trusted-entry load must fail closed")
	}
	nilLoaderGuard := RecallTodoGuard(nil, func(context.Context, string) int { return TodoStateOpen })
	if nilLoaderGuard(t.Context(), "ext-a", "plain") {
		t.Fatal("nil entry loader must fail closed")
	}

	// Cancelled context fails closed immediately.
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if guard(cancelled, "ext-a", "plain") {
		t.Fatal("cancelled context must fail closed")
	}
}

type fakeUnifiedProviderCaller struct {
	extID string
	items []wire.MemoryRecallItem
}

func (f fakeUnifiedProviderCaller) MemoryRecall(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
	return wire.MemoryRecallResult{Items: f.items, TotalBytes: 256}, nil
}

func (f fakeUnifiedProviderCaller) MemoryRecallWithProvider(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, string, error) {
	return wire.MemoryRecallResult{Items: f.items, TotalBytes: 256}, f.extID, nil
}

func TestUnifiedRecallFiltersTodoTriStateBeforeAccounting(t *testing.T) {
	entries := []Entry{
		mustEntry(t, "ext-a", wire.MemoryEntry{
			ID: "m-open", Text: "open todo rule", Status: "active",
			When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-open"}},
		}),
		mustEntry(t, "ext-a", wire.MemoryEntry{
			ID: "m-closed", Text: "closed todo rule", Status: "active",
			When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-closed"}},
		}),
		mustEntry(t, "ext-a", wire.MemoryEntry{
			ID: "m-unknown", Text: "unknown todo rule", Status: "active",
			When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-missing"}},
		}),
		mustEntry(t, "ext-a", wire.MemoryEntry{ID: "m-plain", Text: "plain rule", Status: "active"}),
	}
	caller := fakeUnifiedProviderCaller{
		extID: "ext-a",
		items: []wire.MemoryRecallItem{
			{ID: "m-open", Text: "open todo rule", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork},
			{ID: "m-closed", Text: "closed todo rule", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork},
			{ID: "m-unknown", Text: "unknown todo rule", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork},
			{ID: "m-plain", Text: "plain rule", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork},
		},
	}
	ledger := memrecall.NewTurnRecallLedger(8)
	dedup := memrecall.NewTurnDedup()
	own := memrecall.NewSpaceOwnership("", "general").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main")
	idx := NewRecallTodoIndex(entries)
	out := UnifiedRecall(
		t.Context(), true, caller, ledger, dedup,
		NewScene("", "general", nil, ""), "sess-u1", "check deployment plan", "", own,
		func(string, string) bool { return true },
		true,
		func(_ context.Context, sc Scene) (*RecallTodoIndex, bool) {
			if sc.Request(false).Query != "check deployment plan" {
				t.Fatalf("scene query = %q, want check deployment plan", sc.Request(false).Query)
			}
			return idx, true
		},
		func(_ context.Context, ref string) int {
			switch ref {
			case "todo-open":
				return TodoStateOpen
			case "todo-closed":
				return TodoStateClosed
			default:
				return TodoStateUnknown
			}
		},
		nil, nil,
	)
	wantLines := []string{"open todo rule", "plain rule"}
	wantIDs := []wire.MemoryRecallItemID{"m-open", "m-plain"}
	if !slices.Equal(out.Lines(), wantLines) || !slices.Equal(out.ItemIDs(), wantIDs) {
		t.Fatalf("out lines=%q ids=%q, want %q %q", out.Lines(), out.ItemIDs(), wantLines, wantIDs)
	}
	if dedup.Has("m-closed", "") || dedup.Has("m-unknown", "") {
		t.Fatal("closed or unknown to-do item leaked into dedup")
	}
	_, exclude := ledger.PlanUnifiedRecall("sess-u1")
	if !slices.Equal(exclude, wantIDs) {
		t.Fatalf("ledger exclude=%q, want %q", exclude, wantIDs)
	}

	// Verify check=false skips trusted metadata loading and preserves rollback behavior.
	offLoads := 0
	offOut := UnifiedRecall(
		t.Context(), true, caller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(),
		NewScene("", "general", nil, ""), "sess-u-off", "check deployment plan", "", own,
		func(string, string) bool { return true },
		false,
		func(context.Context, Scene) (*RecallTodoIndex, bool) {
			offLoads++
			return nil, false
		},
		nil, nil, nil,
	)
	if offLoads != 0 || !slices.Equal(offOut.ItemIDs(), []wire.MemoryRecallItemID{"m-open", "m-closed", "m-unknown", "m-plain"}) {
		t.Fatalf("check=false unified recall loads=%d ids=%q", offLoads, offOut.ItemIDs())
	}

	// Verify active recall and tool_error recall apply the same server-side tri-state filter.
	todoFn := func(_ context.Context, ref string) int {
		switch ref {
		case "todo-open":
			return TodoStateOpen
		case "todo-closed":
			return TodoStateClosed
		default:
			return TodoStateUnknown
		}
	}
	q, _ := memrecall.ParseQuery("", "", false, false)
	q = q.WithQuery("deployment plan")
	activeEntries, omitted := RecallByQueryWithTodo(
		t.Context(), true, caller, memrecall.NewTurnRecallLedger(8),
		NewScene("", "general", nil, ""), "sess-a1", "", q, own,
		true,
		func(_ context.Context, sc Scene) (*RecallTodoIndex, bool) {
			if sc.Request(false).Query != "deployment plan" {
				t.Fatalf("active scene query = %q", sc.Request(false).Query)
			}
			return idx, true
		},
		todoFn, nil, nil,
	)
	if omitted != "" || !slices.Equal(EntryIDs(activeEntries), []string{ExtensionEntryIDPrefix + "m-open", ExtensionEntryIDPrefix + "m-plain"}) {
		t.Fatalf("RecallByQueryWithTodo = (%v, %q)", EntryIDs(activeEntries), omitted)
	}

	offActive, _ := RecallByQueryWithTodo(
		t.Context(), true, caller, memrecall.NewTurnRecallLedger(8),
		NewScene("", "general", nil, ""), "sess-a-off", "", q, own,
		false,
		func(context.Context, Scene) (*RecallTodoIndex, bool) {
			offLoads++
			return nil, false
		},
		nil, nil, nil,
	)
	wantOffActive := []string{ExtensionEntryIDPrefix + "m-open", ExtensionEntryIDPrefix + "m-closed", ExtensionEntryIDPrefix + "m-unknown"}
	if offLoads != 0 || !slices.Equal(EntryIDs(offActive), wantOffActive) {
		t.Fatalf("check=false active recall loads=%d entries=%v, want %v", offLoads, EntryIDs(offActive), wantOffActive)
	}

	errCaller := fakeUnifiedProviderCaller{
		extID: "ext-a",
		items: []wire.MemoryRecallItem{
			{ID: "m-closed", DoInstead: "closed fix", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork},
			{ID: "m-unknown", DoInstead: "unknown fix", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork},
			{ID: "m-open", DoInstead: "open fix", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork},
		},
	}
	errReply := ToolErrorRecall(
		t.Context(), errCaller, memrecall.NewTurnRecallLedger(8),
		NewScene("", "general", nil, ""), "sess-e1", "go_test", "exit_1", own,
		true,
		func(_ context.Context, sc Scene) (*RecallTodoIndex, bool) {
			if sc.Request(false).Query != "go_test exit_1" {
				t.Fatalf("tool_error scene query = %q", sc.Request(false).Query)
			}
			return idx, true
		},
		todoFn,
	)
	if errReply.ItemID != "m-open" || errReply.Antidote != "open fix" {
		t.Fatalf("ToolErrorRecall = %+v, want m-open / open fix", errReply)
	}

	offErrReply := ToolErrorRecall(
		t.Context(), errCaller, memrecall.NewTurnRecallLedger(8),
		NewScene("", "general", nil, ""), "sess-e-off", "go_test", "exit_1", own,
		false,
		func(context.Context, Scene) (*RecallTodoIndex, bool) {
			offLoads++
			return nil, false
		},
		nil,
	)
	if offLoads != 0 || offErrReply.ItemID != "m-closed" {
		t.Fatalf("check=false tool_error recall loads=%d reply=%+v", offLoads, offErrReply)
	}
}

func TestMergeSourcesPreservesSourceScopedRecallValidation(t *testing.T) {
	todoFn := func(ref string) int {
		switch ref {
		case "todo-open":
			return TodoStateOpen
		case "todo-closed":
			return TodoStateClosed
		default:
			return TodoStateUnknown
		}
	}

	cases := []struct {
		name         string
		first        wire.MemoryEntry
		second       wire.MemoryEntry
		wantFirstOK  bool
		wantSecondOK bool
	}{
		{
			name:         "plain first then closed todo-bound second",
			first:        wire.MemoryEntry{ID: "shared-id", Text: "ext-a plain", Status: "active"},
			second:       wire.MemoryEntry{ID: "shared-id", Text: "ext-b closed", Status: "active", When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-closed"}}},
			wantFirstOK:  true,
			wantSecondOK: false,
		},
		{
			name:         "plain first then unknown todo-bound second",
			first:        wire.MemoryEntry{ID: "shared-id", Text: "ext-a plain", Status: "active"},
			second:       wire.MemoryEntry{ID: "shared-id", Text: "ext-b unknown", Status: "active", When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-missing"}}},
			wantFirstOK:  true,
			wantSecondOK: false,
		},
		{
			name:         "open todo-bound first then closed todo-bound second",
			first:        wire.MemoryEntry{ID: "shared-id", Text: "ext-a open", Status: "active", When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-open"}}},
			second:       wire.MemoryEntry{ID: "shared-id", Text: "ext-b closed", Status: "active", When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-closed"}}},
			wantFirstOK:  true,
			wantSecondOK: false,
		},
		{
			name:         "closed todo-bound first then open todo-bound second",
			first:        wire.MemoryEntry{ID: "shared-id", Text: "ext-a closed", Status: "active", When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-closed"}}},
			second:       wire.MemoryEntry{ID: "shared-id", Text: "ext-b open", Status: "active", When: &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-open"}}},
			wantFirstOK:  false,
			wantSecondOK: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reads := []SourceRead{
				ReadSource("ext-a", "", "", "Ext A", []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{tc.first}}}, nil, true, false),
				ReadSource("ext-b", "", "", "Ext B", []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{tc.second}}}, nil, true, false),
			}
			merged := MergeSources(reads)
			// Ordinary assembly pool keeps first-wins deduplication by bare entry ID.
			if len(merged.Entries()) != 1 || merged.Entries()[0].source != "ext-a" {
				t.Fatalf("MergeSources.Entries() altered assembly dedup: len=%d", len(merged.Entries()))
			}
			// Trusted path retains both sources for (source, entryID) validation.
			if len(merged.TrustedEntries()) != 2 {
				t.Fatalf("MergeSources.TrustedEntries() len=%d, want 2", len(merged.TrustedEntries()))
			}
			if got := RecallTodoAllows(merged.TrustedEntries(), "ext-a", "shared-id", todoFn); got != tc.wantFirstOK {
				t.Fatalf("TrustedEntries ext-a = %v, want %v", got, tc.wantFirstOK)
			}
			if got := RecallTodoAllows(merged.TrustedEntries(), "ext-b", "shared-id", todoFn); got != tc.wantSecondOK {
				t.Fatalf("TrustedEntries ext-b = %v, want %v", got, tc.wantSecondOK)
			}
			if got := merged.RecallTodoIndex().Allows("ext-a", "shared-id", todoFn); got != tc.wantFirstOK {
				t.Fatalf("RecallTodoIndex ext-a = %v, want %v", got, tc.wantFirstOK)
			}
			if got := merged.RecallTodoIndex().Allows("ext-b", "shared-id", todoFn); got != tc.wantSecondOK {
				t.Fatalf("RecallTodoIndex ext-b = %v, want %v", got, tc.wantSecondOK)
			}
			if got := merged.RecallTodoIndex().Allows("", "shared-id", todoFn); got != (tc.wantFirstOK && tc.wantSecondOK) {
				t.Fatalf("RecallTodoIndex empty source = %v, want %v", got, tc.wantFirstOK && tc.wantSecondOK)
			}
			// MergeTrustedSources and MergeTrustedIndex enforce the identical contract.
			trusted := MergeTrustedSources(reads)
			idx := MergeTrustedIndex(reads)
			if len(trusted) != 2 {
				t.Fatalf("MergeTrustedSources len=%d, want 2", len(trusted))
			}
			if got := RecallTodoAllows(trusted, "ext-b", "shared-id", todoFn); got != tc.wantSecondOK {
				t.Fatalf("MergeTrustedSources ext-b = %v, want %v", got, tc.wantSecondOK)
			}
			if got := idx.Allows("ext-b", "shared-id", todoFn); got != tc.wantSecondOK {
				t.Fatalf("MergeTrustedIndex ext-b = %v, want %v", got, tc.wantSecondOK)
			}
		})
	}
}

func TestRecallTodoSourceCollisionProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		sameID := rapid.Bool().Draw(rt, "sameID")
		firstHasTodo := rapid.Bool().Draw(rt, "firstHasTodo")
		secondHasTodo := rapid.Bool().Draw(rt, "secondHasTodo")
		firstState := rapid.SampledFrom([]int{TodoStateUnknown, TodoStateOpen, TodoStateClosed}).Draw(rt, "firstState")
		secondState := rapid.SampledFrom([]int{TodoStateUnknown, TodoStateOpen, TodoStateClosed}).Draw(rt, "secondState")
		firstObs := rapid.Bool().Draw(rt, "firstObs")
		secondObs := rapid.Bool().Draw(rt, "secondObs")
		firstNS := rapid.SampledFrom([]string{"", "ds-a"}).Draw(rt, "firstNS")
		secondNS := rapid.SampledFrom([]string{"", "ds-b"}).Draw(rt, "secondNS")
		querySource := rapid.SampledFrom([]string{"", "ext-a", "ext-b"}).Draw(rt, "querySource")
		usePrefix := rapid.Bool().Draw(rt, "usePrefix")

		idA := "item-shared"
		idB := "item-shared"
		if !sameID {
			idB = "item-other"
		}
		wA := wire.MemoryEntry{ID: idA, Text: "ext-a entry", Status: "active", Observation: firstObs}
		if firstHasTodo {
			wA.When = &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-a"}}
		}
		wB := wire.MemoryEntry{ID: idB, Text: "ext-b entry", Status: "active", Observation: secondObs}
		if secondHasTodo {
			wB.When = &wire.MemoryWhen{Mode: "limited", End: &wire.MemoryWhenEnd{Event: "todo_closed", Ref: "todo-b"}}
		}

		reads := []SourceRead{
			ReadSource("ext-a", "c1", firstNS, "Ext A", []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{wA}}}, nil, true, false),
			ReadSource("ext-b", "c2", secondNS, "Ext B", []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{wB}}}, nil, true, false),
		}
		merged := MergeSources(reads)
		trusted := MergeTrustedSources(reads)
		directIdx := MergeTrustedIndex(reads)

		todoState := func(ref string) int {
			switch ref {
			case "todo-a":
				return firstState
			case "todo-b":
				return secondState
			default:
				return TodoStateUnknown
			}
		}

		itemID := wire.MemoryRecallItemID(idB)
		if usePrefix {
			itemID = ExtensionEntryIDPrefix + itemID
		}

		wantA := !firstHasTodo || firstState == TodoStateOpen
		wantB := !secondHasTodo || secondState == TodoStateOpen
		var want bool
		switch querySource {
		case "ext-a":
			want = !sameID || wantA
		case "ext-b":
			want = wantB
		default:
			want = (!sameID || wantA) && wantB
		}

		gotMergedIdx := merged.RecallTodoIndex().Allows(querySource, itemID, todoState)
		gotDirectIdx := directIdx.Allows(querySource, itemID, todoState)
		gotLinear := RecallTodoAllows(trusted, querySource, itemID, todoState)
		if gotMergedIdx != want || gotDirectIdx != want || gotLinear != want {
			rt.Fatalf("collision mismatch (sameID=%v src=%q id=%q firstTodo=%v/%d secondTodo=%v/%d obs=%v/%v ns=%q/%q): mergedIdx=%v directIdx=%v linear=%v want=%v",
				sameID, querySource, itemID, firstHasTodo, firstState, secondHasTodo, secondState, firstObs, secondObs, firstNS, secondNS,
				gotMergedIdx, gotDirectIdx, gotLinear, want)
		}
	})
}

func TestRecallTodoTriStateProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		entrySource := rapid.SampledFrom([]string{"ext-a", "ext-b"}).Draw(rt, "entrySource")
		querySource := rapid.SampledFrom([]string{"", "ext-a", "ext-b"}).Draw(rt, "querySource")
		usePrefix := rapid.Bool().Draw(rt, "usePrefix")
		emptyItemID := rapid.Bool().Draw(rt, "emptyItemID")
		hasWhen := rapid.Bool().Draw(rt, "hasWhen")
		event := rapid.SampledFrom([]string{"", "todo_closed"}).Draw(rt, "event")
		ref := rapid.SampledFrom([]string{"", " ", "todo-1", " todo-1 "}).Draw(rt, "ref")
		badMode := rapid.Bool().Draw(rt, "badMode")
		loadOK := rapid.Bool().Draw(rt, "loadOK")
		hasTodoLookup := rapid.Bool().Draw(rt, "hasTodoLookup")
		state := rapid.SampledFrom([]int{TodoStateUnknown, TodoStateOpen, TodoStateClosed, -1, 7}).Draw(rt, "state")

		w := wire.MemoryEntry{ID: "entry-1", Text: "property rule", Status: "active"}
		if hasWhen {
			mode := "limited"
			if badMode {
				mode = "bad_mode"
			}
			end := &wire.MemoryWhenEnd{Event: event, Ref: ref}
			if event == "" {
				end = &wire.MemoryWhenEnd{Date: "2026-12"}
			}
			w.When = &wire.MemoryWhen{Mode: mode, End: end}
		}
		entry, ok, _ := FromWire(w)
		if !ok {
			rt.Fatalf("FromWire failed for %+v", w)
		}
		entry = entry.AtSource(entrySource, true, true)

		var itemID wire.MemoryRecallItemID = "entry-1"
		if usePrefix {
			itemID = ExtensionEntryIDPrefix + itemID
		}
		if emptyItemID {
			itemID = ""
			if usePrefix {
				itemID = ExtensionEntryIDPrefix
			}
		}

		var todoFn func(context.Context, string) int
		if hasTodoLookup {
			todoFn = func(context.Context, string) int { return state }
		}
		guard := RecallTodoGuard(func(context.Context) ([]Entry, bool) {
			if !loadOK {
				return nil, false
			}
			return []Entry{entry}, true
		}, todoFn)

		got := guard(t.Context(), querySource, itemID)
		sourceMatches := querySource == "" || querySource == entrySource
		want := loadOK && !emptyItemID
		if want && sourceMatches && hasWhen && event == "todo_closed" {
			want = !badMode && hasTodoLookup && strings.TrimSpace(ref) != "" && state == TodoStateOpen
		}
		if got != want {
			rt.Fatalf("guard(entrySrc=%q querySrc=%q itemID=%q hasWhen=%v event=%q ref=%q badMode=%v loadOK=%v hasLookup=%v state=%d) = %v, want %v",
				entrySource, querySource, itemID, hasWhen, event, ref, badMode, loadOK, hasTodoLookup, state, got, want)
		}
	})
}
