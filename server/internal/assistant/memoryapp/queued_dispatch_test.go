package memoryapp

import (
	"context"
	"encoding/json"
	"fmt"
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

func TestPrepareQueuedDispatchAndReplayRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		ctx := context.Background()
		key := rapid.SampledFrom([]string{"prompt", "text"}).Draw(t, "key")
		userTag := rapid.StringMatching(`[a-z]{6,12}`).Draw(t, "userTag")
		otherTag := userTag + "-diff"
		handoffPrefix := ""
		if rapid.Bool().Draw(t, "withHandoff") {
			handoffPrefix = "handoff-" + rapid.StringMatching(`[a-z]{4,8}`).Draw(t, "handoffTag") + "\n\n"
		}
		withRecheck := rapid.Bool().Draw(t, "withRecheck")
		recheckAllow := rapid.Bool().Draw(t, "recheckAllow")

		plainCount := rapid.IntRange(0, 3).Draw(t, "plainCount")
		plainEntries := make([]proto.AssistantEntry, 0, plainCount)
		for i := range plainCount {
			plainEntries = append(plainEntries, proto.AssistantEntry{
				ID:   proto.AssistantEntryID(fmt.Sprintf("%splain-%d", ExtensionEntryIDPrefix, i)),
				Text: fmt.Sprintf("plain-marker-%d-%s", i, userTag),
			})
		}

		todoCount := rapid.IntRange(1, 3).Draw(t, "todoCount")
		todoEntries := make([]proto.AssistantEntry, 0, todoCount)
		enqueueStates := make(map[string]int, todoCount)
		retryStates := make(map[string]int, todoCount)
		replayStates := make(map[string]int, todoCount)
		states := []int{TodoStateUnknown, TodoStateOpen, TodoStateClosed}
		for i := range todoCount {
			ref := fmt.Sprintf("todo-ref-%d", i)
			todoEntries = append(todoEntries, proto.AssistantEntry{
				ID:   proto.AssistantEntryID(fmt.Sprintf("%stodo-%d", ExtensionEntryIDPrefix, i)),
				Text: fmt.Sprintf("todo-marker-%d-%s", i, userTag),
				When: todoClosedWhen(ref),
			})
			enqueueStates[ref] = rapid.SampledFrom(states).Draw(t, fmt.Sprintf("enqueueState_%d", i))
			retryStates[ref] = rapid.SampledFrom(states).Draw(t, fmt.Sprintf("retryState_%d", i))
			replayStates[ref] = rapid.SampledFrom(states).Draw(t, fmt.Sprintf("replayState_%d", i))
		}

		fallback := append(append([]proto.AssistantEntry(nil), plainEntries...), todoEntries...)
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

		enqueueTodoCalls := 0
		dEnqueue := NewDispatch(candidate, fallback, "English", recheckFn).WithTodoState(func(_ context.Context, ref string) int {
			enqueueTodoCalls++
			return enqueueStates[ref]
		})
		dRetry := NewDispatch(candidate, fallback, "English", func(context.Context) bool { return !recheckAllow }).WithTodoState(func(_ context.Context, ref string) int {
			return retryStates[ref]
		})
		if !withRecheck {
			dRetry = NewDispatch(candidate, fallback, "English", nil).WithTodoState(func(_ context.Context, ref string) int {
				return retryStates[ref]
			})
		}

		// 1. Receipt invariance across random slots, to-do states and recheck decisions.
		receipt1, qd1 := PrepareQueuedDispatch(dEnqueue.Bind(ctx), map[string]any{key: userTag + "\n\n" + dEnqueue.Slot()}, true)
		receipt2, qd2 := PrepareQueuedDispatch(dRetry.Bind(ctx), map[string]any{key: userTag + "\n\n" + dRetry.Slot()}, true)
		receiptOther, _ := PrepareQueuedDispatch(dEnqueue.Bind(ctx), map[string]any{key: otherTag + "\n\n" + dEnqueue.Slot()}, true)
		if qd1 != nil || qd2 != nil {
			t.Fatalf("forReceipt=true returned non-nil QueuedDispatch")
		}
		if enqueueTodoCalls != 0 {
			t.Fatalf("forReceipt=true called todoState %d times", enqueueTodoCalls)
		}
		r1 := receipt1[key].(string)
		r2 := receipt2[key].(string)
		if r1 != r2 {
			t.Fatalf("receipt drifted across state changes: %q != %q", r1, r2)
		}
		if r1 == receiptOther[key].(string) {
			t.Fatalf("different user text produced identical receipt: %q", r1)
		}
		if strings.Contains(r1, dEnqueue.Slot()) || strings.Contains(r1, dRetry.Slot()) {
			t.Fatalf("receipt leaked random slot: %q", r1)
		}
		for _, te := range todoEntries {
			if strings.Contains(r1, te.Text) {
				t.Fatalf("receipt contained dynamic todo entry %q: %q", te.Text, r1)
			}
		}

		// 2. Durable queue preparation does not evaluate to-do state or freeze to-do entries.
		slot := dEnqueue.Slot()
		queuedParams, qd := PrepareQueuedDispatch(dEnqueue.Bind(ctx), map[string]any{key: userTag + "\n\n" + slot}, false)
		if enqueueTodoCalls != 0 {
			t.Fatalf("durable queue preparation evaluated todoState %d times", enqueueTodoCalls)
		}
		if qd == nil {
			t.Fatalf("expected non-nil QueuedDispatch for %d todo entries", todoCount)
		}
		preview := queuedParams[key].(string)
		if strings.Contains(preview, slot) {
			t.Fatalf("persisted preview leaked random slot %q: %q", slot, preview)
		}
		for _, te := range todoEntries {
			if strings.Contains(preview, te.Text) {
				t.Fatalf("persisted preview froze todo entry %q: %q", te.Text, preview)
			}
		}

		// 3. JSON persistence round-trip + replay evaluation at delivery boundary.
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
		if strings.Contains(got, slot) {
			t.Fatalf("delivered text leaked slot %q: %q", slot, got)
		}
		if !strings.Contains(got, userTag) || !strings.Contains(got, handoffPrefix) {
			t.Fatalf("delivered text lost prompt or handoff prefix: %q", got)
		}
		for _, pe := range plainEntries {
			if !strings.Contains(got, pe.Text) {
				t.Fatalf("delivered text lost plain entry %q: %q", pe.Text, got)
			}
		}
		for _, te := range todoEntries {
			want := replayStates[te.When.End.Ref] == TodoStateOpen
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
	})
}
