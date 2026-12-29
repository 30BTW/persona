package memoryapp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestPrepareQueuedDispatchReceiptIndependentOfTodoStateAndRecheck(t *testing.T) {
	ctx := t.Context()
	todoEntry := proto.AssistantEntry{ID: ExtensionEntryIDPrefix + "todo-1", Text: "todo bound fact", When: todoClosedWhen("t-1")}
	plainEntry := proto.AssistantEntry{ID: ExtensionEntryIDPrefix + "plain-1", Text: "plain static fact"}
	personalEntry := proto.AssistantEntry{ID: ExtensionEntryIDPrefix + "personal-1", Text: "personal candidate fact"}

	todoCalls := 0
	recheckCalls := 0
	todoState := func(context.Context, string) int {
		todoCalls++
		return TodoStateOpen
	}
	recheck := func(context.Context) bool {
		recheckCalls++
		return true
	}

	d1 := NewDispatch([]proto.AssistantEntry{personalEntry, todoEntry, plainEntry}, []proto.AssistantEntry{todoEntry, plainEntry}, "English", recheck).WithTodoState(todoState)
	d2 := NewDispatch([]proto.AssistantEntry{todoEntry, plainEntry}, nil, "English", nil).WithTodoState(todoState)
	dPlain := NewDispatch([]proto.AssistantEntry{plainEntry}, nil, "English", nil).WithTodoState(todoState)

	receiptOf := func(d *Dispatch, prefix string) string {
		t.Helper()
		params := map[string]any{"text": prefix + "\n\n" + d.Slot()}
		out, qd := PrepareQueuedDispatch(d.Bind(ctx), params, true)
		if qd != nil {
			t.Fatalf("forReceipt=true must not return QueuedDispatch: %+v", qd)
		}
		got, _ := out["text"].(string)
		return got
	}

	r1 := receiptOf(d1, "same task")
	r2 := receiptOf(d2, "same task")
	rPlain := receiptOf(dPlain, "same task")
	if todoCalls != 0 || recheckCalls != 0 {
		t.Fatalf("receipt preparation must not evaluate dynamic state: todoCalls=%d recheckCalls=%d", todoCalls, recheckCalls)
	}
	if r1 != r2 || r2 != rPlain {
		t.Fatalf("receipt text drifted across dispatch shapes:\n r1=%q\n r2=%q\n rPlain=%q", r1, r2, rPlain)
	}
	if strings.Contains(r1, d1.Slot()) || strings.Contains(r1, "todo bound fact") || strings.Contains(r1, "personal candidate fact") {
		t.Fatalf("receipt leaked slot or dynamic entry: %q", r1)
	}
	if !strings.Contains(r1, "plain static fact") {
		t.Fatalf("receipt dropped static non-todo entry: %q", r1)
	}
	if rOther := receiptOf(d2, "other task"); rOther == r2 {
		t.Fatalf("distinct user text collapsed to the same receipt: %q", rOther)
	}
}

func TestPrepareQueuedDispatchReceiptStableWhenAllMemoryDisappears(t *testing.T) {
	ctx := t.Context()
	todoEntry := proto.AssistantEntry{ID: ExtensionEntryIDPrefix + "todo-only-1", Text: "only todo bound fact", When: todoClosedWhen("t-only")}
	personalOnly := proto.AssistantEntry{ID: ExtensionEntryIDPrefix + "personal-only-1", Text: "only personal candidate fact"}

	todoOpen := func(context.Context, string) int { return TodoStateOpen }
	todoClosed := func(context.Context, string) int { return TodoStateClosed }
	recheckTrue := func(context.Context) bool { return true }

	cases := []struct {
		name      string
		makeText  func(slot string) string
		wantEmpty string
	}{
		{
			name:      "trailing_slot_from_tasks_placement",
			makeText:  func(slot string) string { return "deliver task prompt\n\n" + slot },
			wantEmpty: "deliver task prompt",
		},
		{
			name:      "middle_slot_before_rules_section",
			makeText:  func(slot string) string { return "deliver task prompt\n\n" + slot + "\n\nframework rules" },
			wantEmpty: "deliver task prompt\n\nframework rules",
		},
		{
			name:      "trailing_slot_after_background",
			makeText:  func(slot string) string { return "deliver task prompt\n\nproject background\n\n" + slot },
			wantEmpty: "deliver task prompt\n\nproject background",
		},
		{
			name:      "leading_slot_before_suffix",
			makeText:  func(slot string) string { return slot + "\n\nframework rules" },
			wantEmpty: "framework rules",
		},
		{
			name:      "slot_only_prompt",
			makeText:  func(slot string) string { return slot },
			wantEmpty: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dTodo := NewDispatch([]proto.AssistantEntry{todoEntry}, nil, "English", nil).WithTodoState(todoOpen)
			dTodoClosed := NewDispatch([]proto.AssistantEntry{todoEntry}, nil, "English", nil).WithTodoState(todoClosed)
			dPersonalOnly := NewDispatch([]proto.AssistantEntry{personalOnly}, nil, "English", recheckTrue)

			noDispatchReceipt, qdNil := PrepareQueuedDispatch(ctx, map[string]any{"prompt": tc.wantEmpty}, true)
			if qdNil != nil {
				t.Fatalf("no-dispatch receipt returned QueuedDispatch: %+v", qdNil)
			}
			wantReceipt := noDispatchReceipt["prompt"].(string)

			for label, d := range map[string]*Dispatch{
				"todo_only_open":   dTodo,
				"todo_only_closed": dTodoClosed,
				"personal_only":    dPersonalOnly,
			} {
				receiptParams, qd := PrepareQueuedDispatch(d.Bind(ctx), map[string]any{"prompt": tc.makeText(d.Slot())}, true)
				if qd != nil {
					t.Fatalf("%s: forReceipt=true returned QueuedDispatch: %+v", label, qd)
				}
				gotReceipt := receiptParams["prompt"].(string)
				if gotReceipt != wantReceipt {
					t.Fatalf("%s: receipt text = %q, want %q (must match when dispatch disappears)", label, gotReceipt, wantReceipt)
				}
			}

			// Durable preview and closed-todo delivery must also strip the empty block cleanly without dangling "\n\n".
			queuedParams, qd := PrepareQueuedDispatch(dTodo.Bind(ctx), map[string]any{"prompt": tc.makeText(dTodo.Slot())}, false)
			if qd == nil {
				t.Fatal("expected QueuedDispatch for todo-only dispatch")
			}
			if gotPreview := queuedParams["prompt"].(string); gotPreview != tc.wantEmpty {
				t.Fatalf("queued preview = %q, want %q", gotPreview, tc.wantEmpty)
			}

			// Restore + closed at replay strips separator cleanly.
			closedParams := map[string]any{"prompt": queuedParams["prompt"]}
			closedCtx := qd.Restore(ctx, closedParams, todoClosed)
			closedResolved := ResolveDispatch(closedCtx, closedParams).(map[string]any)["prompt"].(string)
			if closedResolved != tc.wantEmpty {
				t.Fatalf("closed replay delivery = %q, want %q", closedResolved, tc.wantEmpty)
			}

			// Restore + open at replay still renders the todo entry cleanly with original separators.
			openParams := map[string]any{"prompt": queuedParams["prompt"]}
			openCtx := qd.Restore(ctx, openParams, todoOpen)
			openResolved := ResolveDispatch(openCtx, openParams).(map[string]any)["prompt"].(string)
			if !strings.Contains(openResolved, "only todo bound fact") || strings.Contains(openResolved, dTodo.Slot()) {
				t.Fatalf("open replay delivery did not render todo entry cleanly: %q", openResolved)
			}
		})
	}
}

func TestPrepareQueuedDispatchReplayLifecycle(t *testing.T) {
	ctx := t.Context()
	todoEntry := proto.AssistantEntry{ID: ExtensionEntryIDPrefix + "todo-life", Text: "todo lifecycle note", When: todoClosedWhen("t-life")}
	plainEntry := proto.AssistantEntry{ID: ExtensionEntryIDPrefix + "plain-life", Text: "plain lifecycle note"}
	candidateOnly := proto.AssistantEntry{ID: ExtensionEntryIDPrefix + "cand-life", Text: "candidate personal note"}

	t.Run("todo_recheck_across_enqueue_and_replay", func(t *testing.T) {
		cases := []struct {
			name        string
			enqueue     int
			replay      int
			wantTodo    bool
			withHandoff bool
		}{
			{"unknown_to_open", TodoStateUnknown, TodoStateOpen, true, false},
			{"open_to_closed", TodoStateOpen, TodoStateClosed, false, false},
			{"open_to_unknown", TodoStateOpen, TodoStateUnknown, false, false},
			{"open_to_closed_with_handoff", TodoStateOpen, TodoStateClosed, false, true},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				state := tc.enqueue
				todoLookupsAtEnqueue := 0
				d := NewDispatch([]proto.AssistantEntry{todoEntry, plainEntry}, nil, "English", nil).WithTodoState(func(context.Context, string) int {
					todoLookupsAtEnqueue++
					return state
				})
				slot := d.Slot()
				params := map[string]any{"text": "task body\n\n" + slot}
				queuedParams, qd := PrepareQueuedDispatch(d.Bind(ctx), params, false)
				if todoLookupsAtEnqueue != 0 {
					t.Fatalf("enqueue evaluated to-do state %d times, want 0", todoLookupsAtEnqueue)
				}
				if qd == nil {
					t.Fatal("expected QueuedDispatch for to-do-bound memory")
				}
				if preview := queuedParams["text"].(string); strings.Contains(preview, slot) || strings.Contains(preview, "todo lifecycle note") || !strings.Contains(preview, "plain lifecycle note") {
					t.Fatalf("unexpected persisted preview: %q", preview)
				}

				raw, err := json.Marshal(qd)
				if err != nil {
					t.Fatalf("marshal QueuedDispatch: %v", err)
				}
				var restoredQD QueuedDispatch
				if err := json.Unmarshal(raw, &restoredQD); err != nil {
					t.Fatalf("unmarshal QueuedDispatch: %v", err)
				}

				state = tc.replay
				replayCtx := restoredQD.Restore(ctx, queuedParams, func(_ context.Context, ref string) int {
					if ref != "t-life" {
						return TodoStateUnknown
					}
					return state
				})
				if tc.withHandoff {
					queuedParams["text"] = "handoff prefix\n\n" + queuedParams["text"].(string)
				}

				// Simulate deferred device-boundary resolution after a switching wait.
				deferredCtx := DeferDispatch(replayCtx)
				wireRaw, err := json.Marshal(queuedParams)
				if err != nil {
					t.Fatalf("marshal replay params: %v", err)
				}
				resolvedRaw, err := devicewire.ResolveNodeParams(deferredCtx, "session.send", wireRaw)
				if err != nil {
					t.Fatalf("ResolveNodeParams: %v", err)
				}
				var delivered map[string]any
				if err := json.Unmarshal(resolvedRaw, &delivered); err != nil {
					t.Fatalf("unmarshal delivered params: %v", err)
				}
				gotText, _ := delivered["text"].(string)
				if strings.Contains(gotText, slot) {
					t.Fatalf("delivered text leaked slot %q: %q", slot, gotText)
				}
				if !strings.Contains(gotText, "plain lifecycle note") {
					t.Fatalf("delivered text lost non-todo entry: %q", gotText)
				}
				if gotTodo := strings.Contains(gotText, "todo lifecycle note"); gotTodo != tc.wantTodo {
					t.Fatalf("delivered todo entry present=%v, want %v; text=%q", gotTodo, tc.wantTodo, gotText)
				}
				if tc.withHandoff && !strings.Contains(gotText, "handoff prefix") {
					t.Fatalf("delivered text lost handoff prefix: %q", gotText)
				}
			})
		}
	})

	t.Run("recheck_denied_uses_fallback_without_freezing_todo", func(t *testing.T) {
		d := NewDispatch(
			[]proto.AssistantEntry{candidateOnly, todoEntry, plainEntry},
			[]proto.AssistantEntry{todoEntry, plainEntry},
			"English",
			func(context.Context) bool { return false },
		).WithTodoState(func(context.Context, string) int { return TodoStateOpen })

		params := map[string]any{"prompt": "work\n\n" + d.Slot()}
		queuedParams, qd := PrepareQueuedDispatch(d.Bind(ctx), params, false)
		if qd == nil {
			t.Fatal("expected QueuedDispatch for fallback to-do entry")
		}
		raw, err := json.Marshal(qd)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if strings.Contains(string(raw), "candidate personal note") {
			t.Fatalf("denied candidate entry leaked into QueuedDispatch JSON: %s", raw)
		}
		replayCtx := qd.Restore(ctx, queuedParams, func(context.Context, string) int { return TodoStateClosed })
		resolved := ResolveDispatch(replayCtx, queuedParams).(map[string]any)["prompt"].(string)
		if strings.Contains(resolved, "candidate personal note") || strings.Contains(resolved, "todo lifecycle note") || !strings.Contains(resolved, "plain lifecycle note") {
			t.Fatalf("unexpected fallback replay text: %q", resolved)
		}
	})

	t.Run("recheck_only_without_todo_returns_nil_queued_dispatch", func(t *testing.T) {
		d := NewDispatch([]proto.AssistantEntry{candidateOnly, plainEntry}, []proto.AssistantEntry{plainEntry}, "English", func(context.Context) bool { return true })
		params := map[string]any{"text": "work\n\n" + d.Slot()}
		queuedParams, qd := PrepareQueuedDispatch(d.Bind(ctx), params, false)
		if qd != nil {
			t.Fatalf("expected nil QueuedDispatch when no todo_closed entries exist, got %+v", qd)
		}
		if got := queuedParams["text"].(string); !strings.Contains(got, "candidate personal note") || !strings.Contains(got, "plain lifecycle note") {
			t.Fatalf("expected rendered entries without QueuedDispatch, got %q", got)
		}
	})

	t.Run("nil_and_invalid_restore_are_noops", func(t *testing.T) {
		var nilQD *QueuedDispatch
		if got := nilQD.Restore(ctx, map[string]any{"text": "keep"}, nil); got != ctx {
			t.Fatal("nil QueuedDispatch.Restore mutated context")
		}
		bad := &QueuedDispatch{slot: "missing-slot", templates: map[string]string{"text": "no slot here"}}
		params := map[string]any{"text": "keep"}
		if got := bad.Restore(ctx, params, nil); got != ctx || params["text"] != "keep" {
			t.Fatalf("mismatched QueuedDispatch.Restore modified state: %+v", params)
		}
	})
}

func TestSelectEntriesWithDeferredTodoState(t *testing.T) {
	place := CurrentPlace(SystemPersona, "", "qa-project", "qa-task")
	todoUnknown := proto.AssistantEntry{
		ID: ExtensionEntryIDPrefix + "qa-todo-unknown", Text: "qa alpha beta todo unknown",
		When: todoClosedWhen("ref-unknown"), Scope: proto.AssistantEntryScope{Personal: true},
	}
	todoClosed := proto.AssistantEntry{
		ID: ExtensionEntryIDPrefix + "qa-todo-closed", Text: "qa alpha beta todo closed",
		When: todoClosedWhen("ref-closed"), Scope: proto.AssistantEntryScope{Personal: true},
	}
	todoEmptyRef := proto.AssistantEntry{
		ID: ExtensionEntryIDPrefix + "qa-todo-empty-ref", Text: "qa alpha beta empty ref",
		When: todoClosedWhen("   "), Scope: proto.AssistantEntryScope{Personal: true},
	}
	todoExpiredDate := proto.AssistantEntry{
		ID: ExtensionEntryIDPrefix + "qa-todo-expired", Text: "qa alpha beta expired",
		When:  &proto.AssistantEntryWhen{Mode: proto.AssistantEntryApplicabilityLimited, End: &proto.AssistantEntryWhenEnd{Date: "2020-01-01", Event: "todo_closed", Ref: "ref-open"}},
		Scope: proto.AssistantEntryScope{Personal: true},
	}
	todoWrongRole := proto.AssistantEntry{
		ID: ExtensionEntryIDPrefix + "qa-todo-main-only", Text: "qa alpha beta main only",
		Who:   &proto.AssistantEntryWho{Mode: proto.AssistantEntryApplicabilityLimited, Executors: []string{"main"}},
		When:  todoClosedWhen("ref-open"),
		Scope: proto.AssistantEntryScope{Personal: true},
	}
	plainFact := proto.AssistantEntry{
		ID: ExtensionEntryIDPrefix + "qa-plain-fact", Text: "qa alpha beta plain fact",
		Scope: proto.AssistantEntryScope{Personal: true},
	}
	// Large closed todo entry must not crowd out plainFact from HandoffFactMax.
	bigClosedTodo := proto.AssistantEntry{
		ID: ExtensionEntryIDPrefix + "qa-todo-big", Text: "qa alpha beta " + strings.Repeat("x", HandoffFactMax-20),
		When: todoClosedWhen("ref-big-closed"), Scope: proto.AssistantEntryScope{Personal: true},
	}

	entries := []proto.AssistantEntry{plainFact, todoUnknown, todoClosed, todoEmptyRef, todoExpiredDate, todoWrongRole, bigClosedTodo}
	todoCalls := 0
	base := NewAssembly(Scene{}, RoleHandOff, "qa alpha beta").
		WithSource("", true, nil, false).
		WithMemory(true, place, false, "worker", qaNow, "English", func(string) int {
			todoCalls++
			return TodoStateClosed
		}).
		WithBudget(4096, false)

	// Without deferral, initial assembly drops closed/unknown todo entries immediately.
	immediate, _ := SelectEntries(entries, base, knownGeneral, testUsage)
	if got := EntryIDs(immediate); !slices.Equal(got, []string{string(plainFact.ID)}) {
		t.Fatalf("non-deferred SelectEntries = %v, want plain only", got)
	}

	// With deferral, valid todo_closed entries survive without calling todoState and
	// without crowding plainFact out of HandoffFactMax, while empty ref / expired date /
	// wrong role still fail closed.
	todoCalls = 0
	deferred, _ := SelectEntries(entries, base.WithDeferredTodoState(), knownGeneral, testUsage)
	if todoCalls != 0 {
		t.Fatalf("deferred SelectEntries called todoState %d times, want 0", todoCalls)
	}
	gotIDs := EntryIDs(deferred)
	if !slices.Contains(gotIDs, string(plainFact.ID)) {
		t.Fatalf("deferred SelectEntries allowed todo_closed candidates to crowd out plainFact: %v", gotIDs)
	}
	for _, forbidden := range []proto.AssistantEntry{todoEmptyRef, todoExpiredDate, todoWrongRole} {
		if slices.Contains(gotIDs, string(forbidden.ID)) {
			t.Fatalf("deferred SelectEntries kept invalid candidate %s: %v", forbidden.ID, gotIDs)
		}
	}

	// Small deferred todo entries survive in order and are filtered fail-closed at delivery time.
	smallEntries := []proto.AssistantEntry{plainFact, todoUnknown, todoClosed}
	smallDeferred, _ := SelectEntries(smallEntries, base.WithDeferredTodoState(), knownGeneral, testUsage)
	wantSmall := []string{string(plainFact.ID), string(todoUnknown.ID), string(todoClosed.ID)}
	if got := EntryIDs(smallDeferred); !slices.Equal(got, wantSmall) {
		t.Fatalf("deferred SelectEntries(small) = %v, want %v", got, wantSmall)
	}
}

func TestPrepareQueuedDispatchAndReplayRapid(t *testing.T) {
	maxPlain, maxTodo := 3, 3
	if testing.Short() {
		maxPlain, maxTodo = 2, 2
	}
	place := CurrentPlace(SystemPersona, "", "qa-project", "qa-task")
	rapid.Check(t, func(t *rapid.T) {
		ctx := context.Background()
		key := rapid.SampledFrom([]string{"prompt", "text"}).Draw(t, "key")
		layout := rapid.SampledFrom([]string{"trailing", "middle", "with_background", "leading"}).Draw(t, "layout")
		userTag := rapid.StringMatching(`[a-z]{6,12}`).Draw(t, "userTag")
		otherTag := userTag + "-diff"
		handoffPrefix := ""
		if rapid.Bool().Draw(t, "withHandoff") {
			handoffPrefix = "handoff-" + rapid.StringMatching(`[a-z]{4,8}`).Draw(t, "handoffTag") + "\n\n"
		}
		withRecheck := rapid.Bool().Draw(t, "withRecheck")
		recheckAllow := rapid.Bool().Draw(t, "recheckAllow")

		plainCount := rapid.IntRange(0, maxPlain).Draw(t, "plainCount")
		plainEntries := make([]proto.AssistantEntry, 0, plainCount)
		for i := range plainCount {
			plainEntries = append(plainEntries, proto.AssistantEntry{
				ID:    proto.AssistantEntryID(fmt.Sprintf("%splain-%d", ExtensionEntryIDPrefix, i)),
				Text:  fmt.Sprintf("qa alpha beta plain-marker-%d-%s", i, userTag),
				Scope: proto.AssistantEntryScope{Personal: true},
			})
		}

		todoCount := rapid.IntRange(0, maxTodo).Draw(t, "todoCount")
		todoEntries := make([]proto.AssistantEntry, 0, todoCount)
		enqueueStates := make(map[string]int, todoCount)
		retryStates := make(map[string]int, todoCount)
		replayStates := make(map[string]int, todoCount)
		states := []int{TodoStateUnknown, TodoStateOpen, TodoStateClosed}
		for i := range todoCount {
			ref := fmt.Sprintf("todo-ref-%d", i)
			todoEntries = append(todoEntries, proto.AssistantEntry{
				ID:    proto.AssistantEntryID(fmt.Sprintf("%stodo-%d", ExtensionEntryIDPrefix, i)),
				Text:  fmt.Sprintf("qa alpha beta todo-marker-%d-%s", i, userTag),
				When:  todoClosedWhen(ref),
				Scope: proto.AssistantEntryScope{Personal: true},
			})
			enqueueStates[ref] = rapid.SampledFrom(states).Draw(t, fmt.Sprintf("enqueueState_%d", i))
			retryStates[ref] = rapid.SampledFrom(states).Draw(t, fmt.Sprintf("retryState_%d", i))
			replayStates[ref] = rapid.SampledFrom(states).Draw(t, fmt.Sprintf("replayState_%d", i))
		}

		// Select candidates through the real deferred SelectEntries path so initial
		// unknown/closed states never drop candidates prematurely.
		rawLocal := append(append([]proto.AssistantEntry(nil), plainEntries...), todoEntries...)
		asm := NewAssembly(Scene{}, RoleHandOff, "qa alpha beta").
			WithSource("", true, nil, false).
			WithMemory(true, place, false, "worker", qaNow, "English", func(ref string) int {
				return enqueueStates[ref]
			}).
			WithBudget(4096, false).
			WithDeferredTodoState()
		fallback, _ := SelectEntries(rawLocal, asm, knownGeneral, testUsage)
		staticPlain, _ := SelectEntries(plainEntries, asm, knownGeneral, testUsage)
		candidate := append([]proto.AssistantEntry(nil), fallback...)
		var candOnlyMarker string
		var recheckFn func(context.Context) bool
		if withRecheck {
			candOnlyMarker = "cand-only-" + userTag
			candidate = append([]proto.AssistantEntry{{
				ID:   proto.AssistantEntryID(ExtensionEntryIDPrefix + "cand-0"),
				Text: candOnlyMarker,
			}}, candidate...)
			recheckFn = func(context.Context) bool { return recheckAllow }
		}

		assemblePrompt := func(baseTag, mem string) string {
			switch layout {
			case "trailing":
				if mem == "" {
					return baseTag
				}
				return baseTag + "\n\n" + mem
			case "middle":
				if mem == "" {
					return baseTag + "\n\nrules-section"
				}
				return baseTag + "\n\n" + mem + "\n\nrules-section"
			case "with_background":
				bg := "project-bg"
				if mem != "" {
					bg = strings.TrimSpace(bg + "\n\n" + mem)
				}
				return baseTag + "\n\n" + bg
			default: // leading
				if mem == "" {
					return baseTag
				}
				return mem + "\n\n" + baseTag
			}
		}

		enqueueTodoCalls := 0
		dEnqueue := NewDispatch(candidate, fallback, "English", recheckFn).WithTodoState(func(_ context.Context, ref string) int {
			enqueueTodoCalls++
			return enqueueStates[ref]
		})
		var retryRecheck func(context.Context) bool
		if withRecheck {
			retryRecheck = func(context.Context) bool { return !recheckAllow }
		}
		dRetry := NewDispatch(candidate, fallback, "English", retryRecheck).WithTodoState(func(_ context.Context, ref string) int {
			return retryStates[ref]
		})
		// Baseline dispatch representing when all dynamic memory disappears (only plain local entries remain, or nil).
		dStaticOnly := NewDispatch(staticPlain, nil, "English", nil).WithTodoState(func(_ context.Context, ref string) int {
			return retryStates[ref]
		})

		// 1. Receipt invariance across random slots, to-do states, recheck decisions,
		// and complete disappearance of dynamic memory (including dStaticOnly == nil).
		receiptOf := func(d *Dispatch, tag string) (string, [sha256.Size]byte) {
			slotOrBlock := d.Slot()
			out, qd := PrepareQueuedDispatch(d.Bind(ctx), map[string]any{key: assemblePrompt(tag, slotOrBlock)}, true)
			if qd != nil {
				t.Fatalf("forReceipt=true returned non-nil QueuedDispatch")
			}
			got := out[key].(string)
			return got, sha256.Sum256([]byte(got))
		}

		r1, h1 := receiptOf(dEnqueue, userTag)
		r2, h2 := receiptOf(dRetry, userTag)
		rStatic, hStatic := receiptOf(dStaticOnly, userTag)
		rOther, hOther := receiptOf(dEnqueue, otherTag)
		if enqueueTodoCalls != 0 {
			t.Fatalf("forReceipt=true called todoState %d times", enqueueTodoCalls)
		}
		if h1 != h2 || r1 != r2 {
			t.Fatalf("receipt drifted across state changes: %q != %q", r1, r2)
		}
		if h1 != hStatic || r1 != rStatic {
			t.Fatalf("receipt drifted when dynamic/all memory disappeared (plainCount=%d todoCount=%d layout=%s): %q != %q",
				plainCount, todoCount, layout, r1, rStatic)
		}
		if h1 == hOther || r1 == rOther {
			t.Fatalf("different user text produced identical receipt: %q", r1)
		}
		if dEnqueue != nil && dEnqueue.slot != "" && strings.Contains(r1, dEnqueue.slot) {
			t.Fatalf("receipt leaked random slot: %q", r1)
		}
		for _, te := range todoEntries {
			if strings.Contains(r1, te.Text) {
				t.Fatalf("receipt contained dynamic todo entry %q: %q", te.Text, r1)
			}
		}

		// 2. Immediate delivery (non-queued) must strictly fail closed on enqueueStates.
		if dEnqueue != nil {
			immText := ResolveDispatch(dEnqueue.Bind(ctx), map[string]any{key: assemblePrompt(userTag, dEnqueue.Slot())}).(map[string]any)[key].(string)
			if dEnqueue.slot != "" && strings.Contains(immText, dEnqueue.slot) {
				t.Fatalf("immediate delivery leaked slot: %q", immText)
			}
			for _, te := range todoEntries {
				want := enqueueStates[te.When.End.Ref] == TodoStateOpen
				if has := strings.Contains(immText, te.Text); has != want {
					t.Fatalf("immediate delivery todo %q (enqueue=%d): got=%v want=%v; text=%q",
						te.Text, enqueueStates[te.When.End.Ref], has, want, immText)
				}
			}
			// Reset enqueueTodoCalls before testing durable queue preparation.
			enqueueTodoCalls = 0
		}

		// 3. Durable queue preparation does not evaluate to-do state or freeze to-do entries.
		slotOrBlock := dEnqueue.Slot()
		queuedParams, qd := PrepareQueuedDispatch(dEnqueue.Bind(ctx), map[string]any{key: assemblePrompt(userTag, slotOrBlock)}, false)
		if enqueueTodoCalls != 0 {
			t.Fatalf("durable queue preparation evaluated todoState %d times", enqueueTodoCalls)
		}
		if todoCount == 0 {
			if qd != nil {
				t.Fatalf("expected nil QueuedDispatch when todoCount==0, got %+v", qd)
			}
			return
		}
		if qd == nil {
			t.Fatalf("expected non-nil QueuedDispatch for %d todo entries", todoCount)
		}
		preview := queuedParams[key].(string)
		if strings.Contains(preview, dEnqueue.slot) {
			t.Fatalf("persisted preview leaked random slot %q: %q", dEnqueue.slot, preview)
		}
		for _, te := range todoEntries {
			if strings.Contains(preview, te.Text) {
				t.Fatalf("persisted preview froze todo entry %q: %q", te.Text, preview)
			}
		}

		// 4. JSON persistence round-trip + replay evaluation at delivery boundary.
		rawQD, err := json.Marshal(qd)
		if err != nil {
			t.Fatalf("marshal QueuedDispatch: %v", err)
		}
		if withRecheck && !recheckAllow && strings.Contains(string(rawQD), candOnlyMarker) {
			t.Fatalf("denied candidate entry leaked into persisted QueuedDispatch: %s", rawQD)
		}
		var roundTripped QueuedDispatch
		if err := json.Unmarshal(rawQD, &roundTripped); err != nil {
			t.Fatalf("unmarshal QueuedDispatch: %v", err)
		}
		replayCtx := roundTripped.Restore(ctx, queuedParams, func(_ context.Context, ref string) int {
			return replayStates[ref]
		})
		if handoffPrefix != "" {
			queuedParams[key] = handoffPrefix + queuedParams[key].(string)
		}
		wireRaw, err := json.Marshal(queuedParams)
		if err != nil {
			t.Fatalf("marshal queued params: %v", err)
		}
		resolvedRaw, err := devicewire.ResolveNodeParams(DeferDispatch(replayCtx), "session.send", wireRaw)
		if err != nil {
			t.Fatalf("ResolveNodeParams: %v", err)
		}
		var delivered map[string]any
		if err := json.Unmarshal(resolvedRaw, &delivered); err != nil {
			t.Fatalf("unmarshal delivered params: %v", err)
		}
		got := delivered[key].(string)
		if strings.Contains(got, dEnqueue.slot) {
			t.Fatalf("delivered text leaked slot %q: %q", dEnqueue.slot, got)
		}
		if !strings.Contains(got, userTag) || !strings.Contains(got, handoffPrefix) {
			t.Fatalf("delivered text lost prompt or handoff prefix: %q", got)
		}
		anyRendered := plainCount > 0 || (withRecheck && recheckAllow)
		for _, pe := range plainEntries {
			if !strings.Contains(got, pe.Text) {
				t.Fatalf("delivered text lost plain entry %q: %q", pe.Text, got)
			}
		}
		for _, te := range todoEntries {
			want := replayStates[te.When.End.Ref] == TodoStateOpen
			if want {
				anyRendered = true
			}
			if has := strings.Contains(got, te.Text); has != want {
				t.Fatalf("todo entry %q (ref=%s, enqueue=%d, replay=%d): got=%v want=%v; text=%q",
					te.Text, te.When.End.Ref, enqueueStates[te.When.End.Ref], replayStates[te.When.End.Ref], has, want, got)
			}
		}
		if withRecheck {
			if has := strings.Contains(got, candOnlyMarker); has != recheckAllow {
				t.Fatalf("candidate-only entry present=%v, want %v; text=%q", has, recheckAllow, got)
			}
		}
		if !anyRendered {
			wantEmpty := handoffPrefix + assemblePrompt(userTag, "")
			if got != wantEmpty {
				t.Fatalf("all-empty replay delivery left dirty separators: got=%q want=%q", got, wantEmpty)
			}
		}
	})
}
