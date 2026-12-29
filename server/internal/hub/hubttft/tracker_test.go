package hubttft

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestHubTTFTFallbackAndNodePassthrough(t *testing.T) {
	var tr Tracker
	t0 := time.Date(2026, 11, 21, 14, 0, 0, 0, time.UTC)

	// Historical replay without live send/delta stays omitted.
	hist := []proto.Item{{ID: "h1#0", Seq: 1, TS: t0, Role: "assistant", Kind: proto.KindText, Text: "historical"}}
	if tr.Annotate("m1", "s1", hist, false) || hist[0].TTFTMS != nil {
		t.Fatalf("historical replay must omit ttft_ms: %v", hist[0].TTFTMS)
	}

	// Hub fallback path: send armed -> first delta -> session.items without node ttft_ms.
	tr.Arm("m1", "s1", t0)
	ms, ok := tr.FirstToken("m1", "s1", t0.Add(310*time.Millisecond))
	if !ok || ms != 310 {
		t.Fatalf("hub firstToken = %d (%v), want 310 (true)", ms, ok)
	}
	live := []proto.Item{
		{ID: "u1#0", Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "hello"},
		{ID: "a1#0", Seq: 2, TS: t0.Add(320 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "world"},
	}
	if !tr.Annotate("m1", "s1", live, true) || live[1].TTFTMS == nil || *live[1].TTFTMS != 310 {
		t.Fatalf("hub fallback failed to attach ttft_ms: %+v", live[1].TTFTMS)
	}

	// Node-provided TTFTMS takes precedence and is never overwritten by Hub fallback.
	tr.Arm("m1", "s2", t0)
	tr.FirstToken("m1", "s2", t0.Add(500*time.Millisecond))
	fromNode := []proto.Item{
		{ID: "a2#0", Seq: 1, TS: t0.Add(510 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "fast", TTFTMS: proto.Int64(190)},
		{ID: "a2#1", Seq: 2, TS: t0.Add(700 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "tail"},
	}
	tr.Annotate("m1", "s2", fromNode, true)
	if fromNode[0].TTFTMS == nil || *fromNode[0].TTFTMS != 190 {
		t.Fatalf("node-provided ttft_ms overwritten: %v", fromNode[0].TTFTMS)
	}
	if fromNode[1].TTFTMS != nil {
		t.Fatalf("second item should stay nil after node ttft_ms consumed turn: %v", *fromNode[1].TTFTMS)
	}
}

func TestHubTTFTItemBeforeDeltaAndLatestPageBind(t *testing.T) {
	var tr Tracker
	t0 := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)

	// Item-before-delta ordering: session.items arrives first while armed, then session.delta arrives.
	tr.Arm("m1", "s-order", t0)
	pushed := []proto.Item{
		{ID: "old#0", Seq: 1, TS: t0.Add(-30 * time.Second), Role: "assistant", Kind: proto.KindText, Text: "prior"},
		{ID: "a1#0", Seq: 2, TS: t0.Add(200 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "reply"},
	}
	tr.Annotate("m1", "s-order", pushed, true)
	ms, ok := tr.FirstToken("m1", "s-order", t0.Add(240*time.Millisecond))
	if !ok || ms != 240 {
		t.Fatalf("firstToken = %d (%v), want 240 (true)", ms, ok)
	}
	// Follow-up read of a1#0 (even with allowBind=false) returns 240ms; second item stays nil.
	reread := []proto.Item{
		{ID: "a1#0", Seq: 2, TS: t0.Add(200 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "reply"},
		{ID: "a1#1", Seq: 3, TS: t0.Add(500 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "extra"},
	}
	if !tr.Annotate("m1", "s-order", reread, false) || reread[0].TTFTMS == nil || *reread[0].TTFTMS != 240 {
		t.Fatalf("item-before-delta lost ttft_ms on reread: %+v", reread[0].TTFTMS)
	}
	if reread[1].TTFTMS != nil {
		t.Fatalf("second item must stay nil after awaiting item bound: %v", *reread[1].TTFTMS)
	}

	// Native node ttft_ms arriving while armed consumes the turn so a late delta is ignored.
	tr.Arm("m1", "s-native", t0)
	nativeItems := []proto.Item{
		{ID: "n1#0", Seq: 1, TS: t0.Add(150 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "ok", TTFTMS: proto.Int64(145)},
	}
	tr.Annotate("m1", "s-native", nativeItems, true)
	if _, late := tr.FirstToken("m1", "s-native", t0.Add(400*time.Millisecond)); late {
		t.Fatal("late delta should be ignored after native ttft_ms consumed armed turn")
	}
}

func TestHubTTFTDisarmClearsBoundFallbackAndNativeOverwritesFallback(t *testing.T) {
	t0 := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

	t.Run("disarm clears fallback bound via delta-then-item", func(t *testing.T) {
		var tr Tracker
		tr.Arm("m1", "s-q1", t0)
		if _, ok := tr.FirstToken("m1", "s-q1", t0.Add(80*time.Millisecond)); !ok {
			t.Fatal("expected FirstToken to record pending fallback")
		}
		live := []proto.Item{{ID: "prev#0", Seq: 1, TS: t0.Add(90 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "prior turn"}}
		if !tr.Annotate("m1", "s-q1", live, true) || live[0].TTFTMS == nil || *live[0].TTFTMS != 80 {
			t.Fatalf("expected temporary fallback bind before disarm, got %+v", live[0].TTFTMS)
		}
		// Queued/refused send disarms t0: the bogus fallback binding must be rolled back.
		tr.Disarm("m1", "s-q1", t0)
		reread := []proto.Item{{ID: "prev#0", Seq: 1, TS: t0.Add(90 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "prior turn"}}
		if tr.Annotate("m1", "s-q1", reread, false) || reread[0].TTFTMS != nil {
			t.Fatalf("Disarm leaked bound fallback ttft_ms after delta-then-item: %v", reread[0].TTFTMS)
		}
	})

	t.Run("disarm clears fallback bound via item-then-delta", func(t *testing.T) {
		var tr Tracker
		tr.Arm("m1", "s-q2", t0)
		pushed := []proto.Item{{ID: "prev#1", Seq: 1, TS: t0.Add(50 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "prior turn"}}
		tr.Annotate("m1", "s-q2", pushed, true)
		if _, ok := tr.FirstToken("m1", "s-q2", t0.Add(75*time.Millisecond)); !ok {
			t.Fatal("expected FirstToken to bind awaiting item")
		}
		tr.Disarm("m1", "s-q2", t0)
		reread := []proto.Item{{ID: "prev#1", Seq: 1, TS: t0.Add(50 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "prior turn"}}
		if tr.Annotate("m1", "s-q2", reread, false) || reread[0].TTFTMS != nil {
			t.Fatalf("Disarm leaked bound fallback ttft_ms after item-then-delta: %v", reread[0].TTFTMS)
		}
	})

	t.Run("disarm with different timestamp preserves prior turn binding", func(t *testing.T) {
		var tr Tracker
		tr.Arm("m1", "s-keep", t0)
		tr.FirstToken("m1", "s-keep", t0.Add(300*time.Millisecond))
		turn1 := []proto.Item{{ID: "t1#0", Seq: 1, TS: t0.Add(310 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "turn 1"}}
		tr.Annotate("m1", "s-keep", turn1, true)
		t1 := t0.Add(2 * time.Second)
		tr.Arm("m1", "s-keep", t1)
		tr.Disarm("m1", "s-keep", t1)
		reread := []proto.Item{{ID: "t1#0", Seq: 1, TS: t0.Add(310 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "turn 1"}}
		if !tr.Annotate("m1", "s-keep", reread, false) || reread[0].TTFTMS == nil || *reread[0].TTFTMS != 300 {
			t.Fatalf("Disarm of newer send erased prior turn binding: %+v", reread[0].TTFTMS)
		}
	})

	t.Run("native ttft_ms overwrites cached fallback and survives disarm", func(t *testing.T) {
		var tr Tracker
		tr.Arm("m1", "s-nat", t0)
		tr.FirstToken("m1", "s-nat", t0.Add(260*time.Millisecond))
		first := []proto.Item{{ID: "m1#0", Seq: 1, TS: t0.Add(270 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "reply"}}
		tr.Annotate("m1", "s-nat", first, true)
		if first[0].TTFTMS == nil || *first[0].TTFTMS != 260 {
			t.Fatalf("expected initial fallback 260, got %+v", first[0].TTFTMS)
		}
		native := []proto.Item{{ID: "m1#0", Seq: 1, TS: t0.Add(270 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "reply", TTFTMS: proto.Int64(185)}}
		tr.Annotate("m1", "s-nat", native, true)
		tr.Disarm("m1", "s-nat", t0)
		reread := []proto.Item{{ID: "m1#0", Seq: 1, TS: t0.Add(270 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "reply"}}
		if !tr.Annotate("m1", "s-nat", reread, false) || reread[0].TTFTMS == nil || *reread[0].TTFTMS != 185 {
			t.Fatalf("expected native ttft_ms 185 to overwrite fallback and survive disarm, got %+v", reread[0].TTFTMS)
		}
	})
}

// Dispatch marks the send's dispatch and arms the session; Returned marks the node's return; a delta with text is the
// first token, marked on the send (first_token) and measured once; a disarmed turn, one with no session and an empty
// delta mark and measure nothing.
func TestDispatchFollowsTheTurnToItsFirstToken(t *testing.T) {
	var out bytes.Buffer
	send := NewTiming(log.New(&out, "", 0), "a1b2", time.Now())
	ctx := WithTiming(context.Background(), send)
	var tr Tracker
	turn := tr.Dispatch(ctx, "m1", "s1")
	turn.Returned(true)
	tr.Delta("m1", "s1", "", time.Now())
	tr.Delta("m1", "s1", "Hello", time.Now())
	tr.Delta("m1", "s1", " world", time.Now())
	tr.Dispatch(ctx, "m1", "s2").Disarm()
	tr.Delta("m1", "s2", "Hello", time.Now())
	tr.Dispatch(ctx, "m1", "").Disarm()
	var phases []string
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		phases = append(phases, strings.TrimPrefix(strings.Fields(line)[2], "phase="))
	}
	want := []string{"dispatch_started", "node_returned", "first_token", "dispatch_started", "first_token_missing", "dispatch_started"}
	if !slices.Equal(phases, want) {
		t.Errorf("marked %v, want %v", phases, want)
	}
	if _, ok := tr.FirstToken("m1", "s2", time.Now()); ok {
		t.Error("a disarmed turn measured its first token")
	}
}

func TestSendTimingOutcomes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		var tr Tracker
		ctx, end := causaltrace.StartSpan(t.Context(), causaltrace.NewRing(1), causaltrace.ProcessHub, "hub", "http", "send", "", "")
		defer end(nil, "")
		_, req := Received(httptest.NewRequestWithContext(ctx, "POST", "/", nil), log.New(&out, "", 0), "client-id", time.Now())
		dispatch := func() Turn { return tr.Dispatch(req.Context(), "m", "s") }
		dispatch().Queued()
		dispatch().Disarm()
		dispatch()
		tr.Completed("m", "s")
		dispatch()
		tr.Delta("m", "s", "private body", time.Now())
		dispatch()
		tr.Annotate("m", "s", []proto.Item{{Role: "assistant", Kind: proto.KindText, TTFTMS: proto.Int64(42)}}, true)
		dispatch()
		<-time.After(time.Millisecond) // the bubble's clock
		dispatch()
		<-time.After(10 * time.Minute) // the bubble's clock
		synctest.Wait()
		dispatch()
		for i := range MaxSessions {
			tr.Arm("m", fmt.Sprint(i), time.Now().Add(time.Second))
		}
		logs := out.String()
		for _, detail := range []string{"reason=queued", "reason=canceled", "reason=completed_without_stream", "reason=superseded", "reason=timeout", "reason=evicted", "source=native", "source=streaming"} {
			if strings.Count(logs, detail) != 1 {
				t.Errorf("expected one %s in %s", detail, logs)
			}
		}
		for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
			if !strings.Contains(line, "trace="+proto.SendTraceID("client-id")+" ") || !strings.Contains(line, "trace_id="+causaltrace.TraceIDOf(ctx)) || strings.Contains(line, "private body") {
				t.Errorf("unexpected line %q", line)
			}
		}
	})
}

func TestConcurrentFirstTokenOutcome(t *testing.T) {
	var tr Tracker
	var out bytes.Buffer
	ctx := WithTiming(t.Context(), NewTiming(log.New(&out, "", 0), "key", time.Now()))
	for range 64 {
		turn := tr.Dispatch(ctx, "m", "s")
		var wg sync.WaitGroup
		wg.Go(turn.Disarm)
		wg.Go(func() { tr.Completed("m", "s") })
		wg.Go(func() { tr.Delta("m", "s", "text", time.Now()) })
		wg.Wait()
	}
	if n := strings.Count(out.String(), "phase=first_token"); n != 64 {
		t.Fatalf("got %d outcomes", n)
	}
}

func TestTrackerNilReceiverCompletedAndDeterministicEviction(t *testing.T) {
	var nilTracker *Tracker
	nilTracker.Completed("m1", "s1")

	t0 := time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)
	for iter := range 16 {
		var tr Tracker
		for i := range MaxSessions {
			tr.Arm("m1", fmt.Sprintf("s-%03d", i), t0)
		}
		// All MaxSessions entries share identical touchedAt=t0; inserting one more must
		// deterministically evict the lexicographically smallest key ("m1", "s-000").
		tr.Arm("m1", "s-extra", t0)
		if _, ok := tr.FirstToken("m1", "s-000", t0.Add(time.Millisecond)); ok {
			t.Fatalf("iter %d: expected lexicographically smallest tied session s-000 to be evicted", iter)
		}
		if _, ok := tr.FirstToken("m1", "s-001", t0.Add(time.Millisecond)); !ok {
			t.Fatalf("iter %d: expected non-smallest tied session s-001 to remain armed", iter)
		}
	}
}

func TestHubTTFTPriorTurnItemsDoNotDisarmOrStealNewTurn(t *testing.T) {
	t0 := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	t.Run("prior_bound_native_item_does_not_disarm_armed_turn", func(t *testing.T) {
		var tr Tracker
		// Turn 1 finishes with native TTFT=120ms.
		tr.Arm("m1", "s1", t0)
		turn1 := []proto.Item{
			{ID: "u1#0", Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "turn 1"},
			{ID: "a1#0", Seq: 2, TS: t0.Add(120 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "ok", TTFTMS: proto.Int64(120)},
		}
		tr.Annotate("m1", "s1", turn1, true)

		// Turn 2 is dispatched 2s later (within timestampSlack=5s).
		t1 := t0.Add(2 * time.Second)
		var out bytes.Buffer
		ctx := WithTiming(context.Background(), NewTiming(log.New(&out, "", 0), "turn2", t1))
		tr.arm("m1", "s1", t1, TimingOf(ctx))

		// Latest-page read arrives before Turn 2 emits any assistant token; it still carries Turn 1's native a1#0.
		page := []proto.Item{
			{ID: "u1#0", Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "turn 1"},
			{ID: "a1#0", Seq: 2, TS: t0.Add(120 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "ok", TTFTMS: proto.Int64(120)},
			{ID: "u2#0", Seq: 3, TS: t1, Role: "user", Kind: proto.KindText, Text: "turn 2"},
		}
		tr.Annotate("m1", "s1", page, true)

		if strings.Contains(out.String(), "source=native") {
			t.Fatalf("prior turn native item prematurely disarmed Turn 2: %s", out.String())
		}
		ms, ok := tr.FirstToken("m1", "s1", t1.Add(340*time.Millisecond))
		if !ok || ms != 340 {
			t.Fatalf("Turn 2 FirstToken = (%d, %v), want (340, true)", ms, ok)
		}
		if !strings.Contains(out.String(), "source=streaming") {
			t.Fatalf("expected streaming first_token for Turn 2, got logs: %s", out.String())
		}
	})

	t.Run("prior_bound_native_item_does_not_drop_pending_ttft", func(t *testing.T) {
		var tr Tracker
		tr.Arm("m1", "s2", t0)
		tr.Annotate("m1", "s2", []proto.Item{
			{ID: "u1#0", Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "turn 1"},
			{ID: "a1#0", Seq: 2, TS: t0.Add(120 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "ok", TTFTMS: proto.Int64(120)},
		}, true)

		t1 := t0.Add(2 * time.Second)
		tr.Arm("m1", "s2", t1)
		if ms, ok := tr.FirstToken("m1", "s2", t1.Add(250*time.Millisecond)); !ok || ms != 250 {
			t.Fatalf("Turn 2 FirstToken = (%d, %v), want (250, true)", ms, ok)
		}

		page := []proto.Item{
			{ID: "u1#0", Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "turn 1"},
			{ID: "a1#0", Seq: 2, TS: t0.Add(120 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "ok", TTFTMS: proto.Int64(120)},
			{ID: "u2#0", Seq: 3, TS: t1, Role: "user", Kind: proto.KindText, Text: "turn 2"},
			{ID: "a2#0", Seq: 4, TS: t1.Add(260 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "reply 2"},
		}
		if !tr.Annotate("m1", "s2", page, true) {
			t.Fatal("expected Annotate to attach Turn 2 pending TTFT")
		}
		if page[3].TTFTMS == nil || *page[3].TTFTMS != 250 {
			t.Fatalf("Turn 2 a2#0 TTFTMS = %v, want 250", page[3].TTFTMS)
		}
	})

	t.Run("prior_turn_tail_block_does_not_steal_new_turn_before_or_after_user_prompt", func(t *testing.T) {
		var tr Tracker
		tr.Arm("m1", "s3", t0)
		if ms, ok := tr.FirstToken("m1", "s3", t0.Add(110*time.Millisecond)); !ok || ms != 110 {
			t.Fatalf("Turn 1 FirstToken = (%d, %v), want (110, true)", ms, ok)
		}
		turn1 := []proto.Item{
			{ID: "u1#0", Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "turn 1"},
			{ID: "a1#0", Seq: 2, TS: t0.Add(120 * time.Millisecond), Role: "assistant", Kind: proto.KindToolUse, Text: "tool"},
			{ID: "tr1#0", Seq: 3, TS: t0.Add(200 * time.Millisecond), Role: "user", Kind: proto.KindToolResult, ToolUseID: "call-1"},
			{ID: "a1#1", Seq: 4, TS: t0.Add(400 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "done"},
		}
		tr.Annotate("m1", "s3", turn1, true)
		if turn1[1].TTFTMS == nil || *turn1[1].TTFTMS != 110 || turn1[3].TTFTMS != nil {
			t.Fatalf("Turn 1 unexpected bindings: a1#0=%v a1#1=%v", turn1[1].TTFTMS, turn1[3].TTFTMS)
		}

		// Turn 2 armed 2s later and gets its first token at +310ms.
		t1 := t0.Add(2 * time.Second)
		tr.Arm("m1", "s3", t1)
		if ms, ok := tr.FirstToken("m1", "s3", t1.Add(310*time.Millisecond)); !ok || ms != 310 {
			t.Fatalf("Turn 2 FirstToken = (%d, %v), want (310, true)", ms, ok)
		}

		// Latest-page read BEFORE u2 has been persisted: still only Turn 1's items.
		beforeU2 := []proto.Item{
			{ID: "u1#0", Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "turn 1"},
			{ID: "a1#0", Seq: 2, TS: t0.Add(120 * time.Millisecond), Role: "assistant", Kind: proto.KindToolUse, Text: "tool"},
			{ID: "tr1#0", Seq: 3, TS: t0.Add(200 * time.Millisecond), Role: "user", Kind: proto.KindToolResult, ToolUseID: "call-1"},
			{ID: "a1#1", Seq: 4, TS: t0.Add(400 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "done"},
		}
		tr.Annotate("m1", "s3", beforeU2, true)
		if beforeU2[1].TTFTMS == nil || *beforeU2[1].TTFTMS != 110 {
			t.Fatalf("Turn 1 a1#0 lost cached TTFT: %v", beforeU2[1].TTFTMS)
		}
		if beforeU2[3].TTFTMS != nil {
			t.Fatalf("Turn 1 tail block a1#1 stole Turn 2 TTFT before u2 arrived: %d", *beforeU2[3].TTFTMS)
		}

		// Latest-page read once u2 and a2#0 materialize: a2#0 must receive 310ms.
		withTurn2 := append(append([]proto.Item(nil), beforeU2...),
			proto.Item{ID: "u2#0", Seq: 5, TS: t1, Role: "user", Kind: proto.KindText, Text: "turn 2"},
			proto.Item{ID: "a2#0", Seq: 6, TS: t1.Add(320 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "reply 2"},
		)
		withTurn2[1].TTFTMS = nil
		withTurn2[3].TTFTMS = nil
		tr.Annotate("m1", "s3", withTurn2, true)
		if withTurn2[3].TTFTMS != nil {
			t.Fatalf("Turn 1 tail block a1#1 must stay nil, got %d", *withTurn2[3].TTFTMS)
		}
		if withTurn2[5].TTFTMS == nil || *withTurn2[5].TTFTMS != 310 {
			t.Fatalf("Turn 2 a2#0 TTFTMS = %v, want 310", withTurn2[5].TTFTMS)
		}
	})

	t.Run("prior_unbound_turn_before_new_user_prompt_does_not_steal_turn", func(t *testing.T) {
		var tr Tracker
		t1 := t0.Add(2 * time.Second)
		tr.Arm("m1", "s4", t1)

		// Turn 1 was never tracked by Hub (e.g. pre-restart), and u2 is already present.
		pageBeforeReply := []proto.Item{
			{ID: "u1#0", Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "turn 1"},
			{ID: "a1#0", Seq: 2, TS: t0.Add(150 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "prior"},
			{ID: "u2#0", Seq: 3, TS: t1, Role: "user", Kind: proto.KindText, Text: "turn 2"},
		}
		tr.Annotate("m1", "s4", pageBeforeReply, true)

		if ms, ok := tr.FirstToken("m1", "s4", t1.Add(280*time.Millisecond)); !ok || ms != 280 {
			t.Fatalf("Turn 2 FirstToken = (%d, %v), want (280, true)", ms, ok)
		}
		pageWithReply := []proto.Item{
			{ID: "u1#0", Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "turn 1"},
			{ID: "a1#0", Seq: 2, TS: t0.Add(150 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "prior"},
			{ID: "u2#0", Seq: 3, TS: t1, Role: "user", Kind: proto.KindText, Text: "turn 2"},
			{ID: "a2#0", Seq: 4, TS: t1.Add(300 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "reply 2"},
		}
		tr.Annotate("m1", "s4", pageWithReply, true)
		if pageWithReply[1].TTFTMS != nil {
			t.Fatalf("prior unbound item a1#0 stole Turn 2 TTFT: %d", *pageWithReply[1].TTFTMS)
		}
		if pageWithReply[3].TTFTMS == nil || *pageWithReply[3].TTFTMS != 280 {
			t.Fatalf("Turn 2 a2#0 TTFTMS = %v, want 280", pageWithReply[3].TTFTMS)
		}
	})

	t.Run("stale_awaiting_item_before_user_prompt_is_superseded", func(t *testing.T) {
		var tr Tracker
		t1 := t0.Add(2 * time.Second)
		tr.Arm("m1", "s5", t1)

		// Poll 1: u2 not materialized yet, a1#0 was never bound so it transiently became awaiting.
		tr.Annotate("m1", "s5", []proto.Item{
			{ID: "u1#0", Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "turn 1"},
			{ID: "a1#0", Seq: 2, TS: t0.Add(150 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "prior"},
		}, true)

		// Poll 2 (still before delta): u2 and a2#0 appear; a1#0 is now proven to precede u2.
		tr.Annotate("m1", "s5", []proto.Item{
			{ID: "u1#0", Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "turn 1"},
			{ID: "a1#0", Seq: 2, TS: t0.Add(150 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "prior"},
			{ID: "u2#0", Seq: 3, TS: t1, Role: "user", Kind: proto.KindText, Text: "turn 2"},
			{ID: "a2#0", Seq: 4, TS: t1.Add(200 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "reply 2"},
		}, true)

		if ms, ok := tr.FirstToken("m1", "s5", t1.Add(240*time.Millisecond)); !ok || ms != 240 {
			t.Fatalf("Turn 2 FirstToken = (%d, %v), want (240, true)", ms, ok)
		}
		reread := []proto.Item{
			{ID: "a1#0", Seq: 2, TS: t0.Add(150 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "prior"},
			{ID: "a2#0", Seq: 4, TS: t1.Add(200 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "reply 2"},
		}
		tr.Annotate("m1", "s5", reread, false)
		if reread[0].TTFTMS != nil {
			t.Fatalf("stale prior item a1#0 bound Turn 2 TTFT: %d", *reread[0].TTFTMS)
		}
		if reread[1].TTFTMS == nil || *reread[1].TTFTMS != 240 {
			t.Fatalf("Turn 2 a2#0 TTFTMS = %v, want 240", reread[1].TTFTMS)
		}
	})
}

func TestHubTTFTMultiTurnIsolationRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var tr Tracker
		now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
		numTurns := rapid.IntRange(2, 6).Draw(rt, "numTurns")

		var transcript []proto.Item
		wantTTFT := map[string]int64{}
		tailIDs := map[string]bool{}
		seq := 0

		cloneTranscript := func() []proto.Item {
			out := make([]proto.Item, len(transcript))
			for i, it := range transcript {
				if it.TTFTMS != nil {
					v := *it.TTFTMS
					it.TTFTMS = &v
				}
				out[i] = it
			}
			return out
		}

		for turn := 1; turn <= numTurns; turn++ {
			// Advance within timestampSlack (5s) so prior-turn timestamps overlap the slack window.
			gapMS := rapid.IntRange(100, 3500).Draw(rt, fmt.Sprintf("gap_%d", turn))
			now = now.Add(time.Duration(gapMS) * time.Millisecond)
			turnStart := now

			useNative := rapid.Bool().Draw(rt, fmt.Sprintf("native_%d", turn))
			itemBeforeDelta := rapid.Bool().Draw(rt, fmt.Sprintf("itemBeforeDelta_%d", turn))
			pollBeforeUser := rapid.Bool().Draw(rt, fmt.Sprintf("pollBeforeUser_%d", turn))
			pollAfterUser := rapid.Bool().Draw(rt, fmt.Sprintf("pollAfterUser_%d", turn))
			hasTail := rapid.Bool().Draw(rt, fmt.Sprintf("hasTail_%d", turn))
			hasToolResult := hasTail && rapid.Bool().Draw(rt, fmt.Sprintf("hasTool_%d", turn))
			ttftMS := int64(rapid.IntRange(10, 900).Draw(rt, fmt.Sprintf("ttft_%d", turn)))

			tr.Arm("m1", "s-rapid", turnStart)

			if pollBeforeUser && len(transcript) > 0 {
				page := cloneTranscript()
				tr.Annotate("m1", "s-rapid", page, true)
			}

			seq++
			transcript = append(transcript, proto.Item{
				ID:   fmt.Sprintf("u%d#0", turn),
				Seq:  seq,
				TS:   turnStart,
				Role: "user",
				Kind: proto.KindText,
				Text: "prompt",
			})

			if pollAfterUser {
				page := cloneTranscript()
				tr.Annotate("m1", "s-rapid", page, true)
			}

			now = now.Add(time.Duration(ttftMS) * time.Millisecond)
			firstID := fmt.Sprintf("a%d#0", turn)
			seq++
			firstItem := proto.Item{
				ID:   firstID,
				Seq:  seq,
				TS:   now,
				Role: "assistant",
				Kind: proto.KindText,
				Text: "reply",
			}
			if useNative {
				firstItem.TTFTMS = proto.Int64(ttftMS)
			}

			if !useNative && !itemBeforeDelta {
				gotMS, ok := tr.FirstToken("m1", "s-rapid", now)
				if !ok || gotMS != ttftMS {
					rt.Fatalf("turn %d delta-before-item: FirstToken=(%d,%v), want (%d,true)", turn, gotMS, ok, ttftMS)
				}
			}

			transcript = append(transcript, firstItem)
			if hasToolResult {
				seq++
				transcript = append(transcript, proto.Item{
					ID:        fmt.Sprintf("tr%d#0", turn),
					Seq:       seq,
					TS:        now.Add(5 * time.Millisecond),
					Role:      "user",
					Kind:      proto.KindToolResult,
					ToolUseID: fmt.Sprintf("call-%d", turn),
				})
			}
			if hasTail {
				tailID := fmt.Sprintf("a%d#1", turn)
				tailIDs[tailID] = true
				seq++
				transcript = append(transcript, proto.Item{
					ID:   tailID,
					Seq:  seq,
					TS:   now.Add(10 * time.Millisecond),
					Role: "assistant",
					Kind: proto.KindText,
					Text: "tail",
				})
			}

			page := cloneTranscript()
			tr.Annotate("m1", "s-rapid", page, true)

			if !useNative && itemBeforeDelta {
				gotMS, ok := tr.FirstToken("m1", "s-rapid", now)
				if !ok || gotMS != ttftMS {
					rt.Fatalf("turn %d item-before-delta: FirstToken=(%d,%v), want (%d,true)", turn, gotMS, ok, ttftMS)
				}
			}

			wantTTFT[firstID] = ttftMS

			// Historical read (allowBind=false) must reproduce every turn's exact TTFT and leave every tail item nil.
			check := cloneTranscript()
			for i := range check {
				check[i].TTFTMS = nil
			}
			tr.Annotate("m1", "s-rapid", check, false)
			for _, it := range check {
				if want, ok := wantTTFT[it.ID]; ok {
					if it.TTFTMS == nil || *it.TTFTMS != want {
						rt.Fatalf("turn %d: item %s TTFTMS = %v, want %d", turn, it.ID, it.TTFTMS, want)
					}
				}
				if tailIDs[it.ID] && it.TTFTMS != nil {
					rt.Fatalf("turn %d: tail item %s received spurious TTFTMS %d", turn, it.ID, *it.TTFTMS)
				}
			}
		}
	})
}
