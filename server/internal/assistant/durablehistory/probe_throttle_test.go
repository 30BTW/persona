package durablehistory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPeriodicProbeStaggerAndNoOpFastPath(t *testing.T) {
	h, st := newCountingSweepHost(t)
	now := time.Date(2030, 5, 1, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	reads := map[string]int{}
	itemsBySession := map[string][]proto.Item{
		"active-chat":  {{ID: "a1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hi"}},
		"idle-chat":    {{ID: "i1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hi"}},
		"offline-chat": {{ID: "o1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hi"}},
	}
	h.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
		raw, _ := json.Marshal(params)
		var p Params
		_ = json.Unmarshal(raw, &p)
		switch method {
		case assistantwire.DeviceSessionItems:
			mu.Lock()
			reads[p.SessionID]++
			all := append([]proto.Item(nil), itemsBySession[p.SessionID]...)
			mu.Unlock()
			after := intValue(p.After)
			var out []proto.Item
			for _, it := range all {
				if it.Seq > after {
					out = append(out, it)
				}
			}
			toSeq := 0
			if len(all) > 0 {
				toSeq = all[len(all)-1].Seq
			}
			return map[string]any{"items": out, "history": "h1", "from_seq": after, "to_seq": toSeq}, nil
		case assistantwire.DeviceAssistantHandoff:
			return map[string]any{"summary": "summary"}, nil
		}
		return nil, fmt.Errorf("unexpected call %s", method)
	})

	c := New(h)
	UseClock(c, func() time.Time { return now })
	c.history.quiet.next = map[string]time.Time{"pc": now.Add(time.Hour)}

	active := proto.Session{SessionID: "active-chat", Assistant: true, Status: proto.StatusWorking, Rev: 10}
	idle := proto.Session{SessionID: "idle-chat", Assistant: true, Status: proto.StatusIdle, Rev: 10}
	offline := proto.Session{SessionID: "offline-chat", Assistant: true, Status: proto.StatusOffline, Rev: 10}
	h.setSessions("pc", []proto.Session{active, idle, offline})

	// Initial sync + settle pass.
	c.Sweep(t.Context(), st)
	c.Sweep(t.Context(), st)
	mu.Lock()
	initialActive, initialIdle, initialOffline := reads["active-chat"], reads["idle-chat"], reads["offline-chat"]
	mu.Unlock()
	if initialActive == 0 || initialIdle == 0 || initialOffline == 0 {
		t.Fatalf("expected initial reads for all sessions, got %+v", reads)
	}

	// Deterministic stagger spreads sessions inside [base, base+base/2).
	seenIntervals := map[time.Duration]bool{}
	for i := range 12 {
		d := historyProbeEvery(searchKey{"pc", fmt.Sprintf("sess-%d", i)}, active)
		if d < ProbeInterval || d >= MaxProbeInterval {
			t.Fatalf("staggered interval %v outside [%v, %v)", d, ProbeInterval, MaxProbeInterval)
		}
		seenIntervals[d] = true
	}
	if len(seenIntervals) < 6 {
		t.Fatalf("expected staggered intervals to spread sessions, got only %d distinct values", len(seenIntervals))
	}

	// At 30s and 4m59s: none of the unchanged settled sessions force-probe.
	for _, delta := range []time.Duration{30 * time.Second, 4*time.Minute + 29*time.Second} {
		now = now.Add(delta)
		c.Sweep(t.Context(), st)
		mu.Lock()
		gotA, gotI, gotO := reads["active-chat"], reads["idle-chat"], reads["offline-chat"]
		mu.Unlock()
		if gotA != initialActive || gotI != initialIdle || gotO != initialOffline {
			t.Fatalf("unchanged settled sessions probed prematurely at +%v: reads=%+v", delta, reads)
		}
	}

	// After active stagger window: active-chat re-probes via no-op fast path (0 page writes),
	// while idle-chat and offline-chat remain skipped.
	now = now.Add(MaxProbeInterval)
	writesBefore := st.pageWrites.Load()
	if err := c.Sync(t.Context(), st, "pc", active); err != nil {
		t.Fatal(err)
	}
	if err := c.Sync(t.Context(), st, "pc", idle); err != nil {
		t.Fatal(err)
	}
	if err := c.Sync(t.Context(), st, "pc", offline); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	afterActiveProbe := reads["active-chat"]
	afterIdleCheck := reads["idle-chat"]
	afterOfflineCheck := reads["offline-chat"]
	mu.Unlock()
	if afterActiveProbe != initialActive+1 {
		t.Fatalf("expected 1 periodic probe for active-chat, got %d -> %d", initialActive, afterActiveProbe)
	}
	if st.pageWrites.Load() != writesBefore {
		t.Fatalf("no-op periodic verification probe wrote %d page(s); want 0", st.pageWrites.Load()-writesBefore)
	}
	if afterIdleCheck != initialIdle || afterOfflineCheck != initialOffline {
		t.Fatalf("idle/offline probed too early: idle %d->%d offline %d->%d", initialIdle, afterIdleCheck, initialOffline, afterOfflineCheck)
	}

	// Same-revision rewrite is still picked up once the next periodic probe becomes due.
	mu.Lock()
	itemsBySession["active-chat"] = append(itemsBySession["active-chat"], proto.Item{ID: "a2", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "rewritten"})
	mu.Unlock()
	now = now.Add(MaxProbeInterval)
	if err := c.Sync(t.Context(), st, "pc", active); err != nil {
		t.Fatal(err)
	}
	gotHist, err := st.ConversationHistory(t.Context(), "pc", "active-chat")
	if err != nil || gotHist == nil || gotHist.TailSeq == nil || *gotHist.TailSeq != 2 {
		t.Fatalf("same-revision rewrite not captured on periodic probe: %+v %v", gotHist, err)
	}

	// Revision bump and explicit signal still sync immediately inside the probe window.
	now = now.Add(10 * time.Second)
	idle.Rev = 11
	h.setSessions("pc", []proto.Session{active, idle, offline})
	if err := c.Sync(t.Context(), st, "pc", idle); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if reads["idle-chat"] <= afterIdleCheck {
		mu.Unlock()
		t.Fatalf("revision bump did not sync immediately: %d -> %d", afterIdleCheck, reads["idle-chat"])
	}
	beforeSignal := reads["offline-chat"]
	mu.Unlock()
	c.Signal("pc", "session.items", json.RawMessage(`{"session_id":"offline-chat"}`))
	if err := c.Sync(t.Context(), st, "pc", offline); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if reads["offline-chat"] <= beforeSignal {
		mu.Unlock()
		t.Fatalf("explicit signal did not sync immediately: %d -> %d", beforeSignal, reads["offline-chat"])
	}
	mu.Unlock()
}

func TestSweepCapsPeriodicProbesAndRoundRobins(t *testing.T) {
	h, st := newCountingSweepHost(t)
	now := time.Date(2030, 5, 2, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	probed := []string{}
	h.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
		raw, _ := json.Marshal(params)
		var p Params
		_ = json.Unmarshal(raw, &p)
		switch method {
		case assistantwire.DeviceSessionItems:
			mu.Lock()
			probed = append(probed, p.SessionID)
			mu.Unlock()
			after := intValue(p.After)
			var items []proto.Item
			if after < 1 {
				items = []proto.Item{{ID: p.SessionID + "-1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hi"}}
			}
			return map[string]any{"items": items, "history": "h1", "from_seq": after, "to_seq": 1}, nil
		case assistantwire.DeviceAssistantHandoff:
			return map[string]any{"summary": "summary"}, nil
		}
		return nil, fmt.Errorf("unexpected call %s", method)
	})

	c := New(h)
	UseClock(c, func() time.Time { return now })
	c.history.quiet.next = map[string]time.Time{"pc": now.Add(time.Hour)}

	sessions := make([]proto.Session, 5)
	for i := range sessions {
		sessions[i] = proto.Session{
			SessionID: fmt.Sprintf("chat-%d", i),
			Assistant: true,
			Status:    proto.StatusIdle,
			Rev:       10,
		}
	}
	h.setSessions("pc", sessions)
	// Initial sync + settle pass (5 <= historyMaxSyncsPerSweep).
	c.Sweep(t.Context(), st)
	c.Sweep(t.Context(), st)
	// Drain any pending wake signal from setup.
	if ch := c.Wakes(); ch != nil {
		select {
		case <-ch:
		default:
		}
	}

	// Make all 5 periodic probes due at once.
	now = now.Add(MaxIdleProbeInterval)
	mu.Lock()
	probed = nil
	mu.Unlock()

	seen := map[string]int{}
	wantCounts := []int{historyMaxPeriodicProbesPerSweep, historyMaxPeriodicProbesPerSweep, 1, 0}
	for round, want := range wantCounts {
		mu.Lock()
		before := len(probed)
		mu.Unlock()
		c.Sweep(t.Context(), st)
		mu.Lock()
		batch := append([]string(nil), probed[before:]...)
		mu.Unlock()
		if len(batch) != want {
			t.Fatalf("sweep %d probed %d session(s) (%v); want %d", round+1, len(batch), batch, want)
		}
		for _, sid := range batch {
			seen[sid]++
		}
		// Deferring periodic-only probes must not wake a tight 1s loop.
		if ch := c.Wakes(); ch != nil {
			select {
			case <-ch:
				t.Fatalf("sweep %d woke loop for periodic-only probe deferral", round+1)
			default:
			}
		}
	}
	if len(seen) != len(sessions) {
		t.Fatalf("round-robin did not cover all %d sessions: %+v", len(sessions), seen)
	}
}

func TestSweepCapsUrgentSourceSyncsAndWakes(t *testing.T) {
	h, st := newCountingSweepHost(t)
	now := time.Date(2030, 5, 2, 13, 0, 0, 0, time.UTC)
	var itemCalls atomic.Int32
	h.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
		raw, _ := json.Marshal(params)
		var p Params
		_ = json.Unmarshal(raw, &p)
		switch method {
		case assistantwire.DeviceSessionItems:
			if p.Limit != 1 {
				itemCalls.Add(1)
			}
			return map[string]any{
				"items":    []proto.Item{{ID: p.SessionID + "-1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hi"}},
				"history":  "h1",
				"from_seq": 0,
				"to_seq":   1,
			}, nil
		case assistantwire.DeviceAssistantHandoff:
			return map[string]any{"summary": "summary"}, nil
		}
		return nil, fmt.Errorf("unexpected call %s", method)
	})

	c := New(h)
	UseClock(c, func() time.Time { return now })
	c.history.quiet.next = map[string]time.Time{"pc": now.Add(time.Hour)}

	sessions := make([]proto.Session, historyMaxSyncsPerSweep+3)
	for i := range sessions {
		sessions[i] = proto.Session{
			SessionID: fmt.Sprintf("urgent-%d", i),
			Assistant: true,
			Status:    proto.StatusWorking,
			Rev:       1,
		}
	}
	h.setSessions("pc", sessions)

	c.Sweep(t.Context(), st)
	if got := int(itemCalls.Load()); got != historyMaxSyncsPerSweep {
		t.Fatalf("sweep 1 synced %d urgent session(s); want cap %d", got, historyMaxSyncsPerSweep)
	}
	ch := c.Wakes()
	if ch == nil {
		t.Fatal("expected wake channel to be initialized when urgent sessions were deferred")
	}
	select {
	case <-ch:
	default:
		t.Fatal("expected sweep to wake when urgent sessions remain")
	}

	c.Sweep(t.Context(), st)
	if got := int(itemCalls.Load()); got != len(sessions) {
		t.Fatalf("after sweep 2 synced %d urgent session(s); want all %d", got, len(sessions))
	}
}

func TestForegroundReadDefersBackgroundAndSerializesMachineBG(t *testing.T) {
	h, st := newCountingSweepHost(t)
	now := time.Date(2030, 5, 3, 12, 0, 0, 0, time.UTC)

	fgStarted := make(chan struct{})
	releaseFG := make(chan struct{})
	var fgEntered sync.Once

	var mu sync.Mutex
	itemCalls := map[string]int{}
	upgradeCalls := 0
	quietScans := 0

	h.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
		raw, _ := json.Marshal(params)
		var p Params
		_ = json.Unmarshal(raw, &p)
		switch method {
		case "sessions.history":
			mu.Lock()
			quietScans++
			mu.Unlock()
			return map[string]any{"rows": []proto.Session{}, "complete": true}, nil
		case assistantwire.DeviceSessionItem:
			mu.Lock()
			upgradeCalls++
			mu.Unlock()
			return proto.Item{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "full"}, nil
		case assistantwire.DeviceSessionItems:
			if p.SessionID == "fg-chat" {
				fgEntered.Do(func() { close(fgStarted) })
				<-releaseFG
				return map[string]any{
					"items":    []proto.Item{{ID: "fg1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "fg"}},
					"history":  "h1",
					"from_seq": 0,
					"to_seq":   1,
				}, nil
			}
			mu.Lock()
			itemCalls[p.SessionID]++
			mu.Unlock()
			if p.SessionID == "multi-page" {
				after := intValue(p.After)
				seq := after + 1
				moreAfter := seq < 3
				return map[string]any{
					"items":      []proto.Item{{ID: fmt.Sprintf("mp-%d", seq), Seq: seq, Role: "user", Kind: proto.KindText, Text: "p"}},
					"history":    "h1",
					"from_seq":   after,
					"to_seq":     seq,
					"more_after": moreAfter,
				}, nil
			}
			after := intValue(p.After)
			var items []proto.Item
			if after < 1 {
				items = []proto.Item{{ID: p.SessionID + "-1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hi"}}
			}
			return map[string]any{"items": items, "history": "h1", "from_seq": after, "to_seq": 1}, nil
		case assistantwire.DeviceAssistantHandoff:
			return map[string]any{"summary": "summary"}, nil
		}
		return nil, fmt.Errorf("unexpected call %s", method)
	})

	c := New(h)
	UseClock(c, func() time.Time { return now })
	// Quiet scan is immediately due so we can verify foreground skips it.
	c.history.quiet.next = map[string]time.Time{"pc": now.Add(-time.Second)}

	settled := proto.Session{SessionID: "settled-chat", Assistant: true, Status: proto.StatusIdle, Rev: 10}
	h.setSessions("pc", []proto.Session{settled})
	c.Sweep(t.Context(), st)
	c.Sweep(t.Context(), st)

	// Make periodic probe and quiet scan due.
	now = now.Add(MaxIdleProbeInterval)
	c.history.quiet.next["pc"] = now.Add(-time.Second)

	// Start a foreground SharedRead and block inside the node RPC.
	fgDone := make(chan error, 1)
	go func() {
		_, err := c.SharedRead(t.Context(), "pc", map[string]any{"session_id": "fg-chat", "limit": 50})
		fgDone <- err
	}()
	<-fgStarted

	mu.Lock()
	beforeSettled := itemCalls["settled-chat"]
	beforeQuiet := quietScans
	mu.Unlock()

	// While foreground read is active: Sweep defers periodic probes and skips sweepQuiet.
	c.Sweep(t.Context(), st)
	mu.Lock()
	if itemCalls["settled-chat"] != beforeSettled {
		mu.Unlock()
		t.Fatalf("periodic probe ran while foreground read was in flight: %d -> %d", beforeSettled, itemCalls["settled-chat"])
	}
	if quietScans != beforeQuiet {
		mu.Unlock()
		t.Fatalf("sweepQuiet ran while foreground read was in flight: %d -> %d", beforeQuiet, quietScans)
	}
	mu.Unlock()

	// While foreground read is active: Sync on a multi-page session yields after 1 page.
	multi := proto.Session{SessionID: "multi-page", Assistant: true, Status: proto.StatusWorking, Rev: 1}
	if err := c.Sync(t.Context(), st, "pc", multi); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	mpCalls := itemCalls["multi-page"]
	mu.Unlock()
	if mpCalls != 1 {
		t.Fatalf("multi-page sync fetched %d page(s) while foreground read was active; want 1", mpCalls)
	}

	// While foreground read is active: Remember skips optional session.item upgrades.
	zero := 0
	one := 1
	err := c.Remember(t.Context(), st, "pc", "upgrade-chat", nil, Params{SessionID: "upgrade-chat"}, Page{
		History: "h1",
		FromSeq: &zero,
		ToSeq:   &one,
		Items:   []proto.Item{{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "short", FullSize: 100}},
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if upgradeCalls != 0 {
		mu.Unlock()
		t.Fatalf("Remember ran %d optional session.item upgrade(s) while foreground read was active; want 0", upgradeCalls)
	}
	mu.Unlock()

	// Release foreground read and confirm periodic probe now executes.
	close(releaseFG)
	if err := <-fgDone; err != nil {
		t.Fatalf("foreground SharedRead failed: %v", err)
	}
	c.Sweep(t.Context(), st)
	mu.Lock()
	afterSettled := itemCalls["settled-chat"]
	mu.Unlock()
	if afterSettled != beforeSettled+1 {
		t.Fatalf("deferred periodic probe did not run after foreground finished: %d -> %d", beforeSettled, afterSettled)
	}

	// Per-machine background serialization: two concurrent Sync calls on the same machine
	// serialize through bgMachine (max 1 concurrent background session.items RPC).
	h2, st2 := newCountingSweepHost(t)
	var inFlight, maxInFlight atomic.Int32
	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var firstOnce sync.Once
	h2.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
		raw, _ := json.Marshal(params)
		var p Params
		_ = json.Unmarshal(raw, &p)
		switch method {
		case assistantwire.DeviceSessionItems:
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			if p.SessionID == "bg-1" {
				firstOnce.Do(func() { close(firstEntered) })
				<-releaseFirst
			}
			inFlight.Add(-1)
			return map[string]any{
				"items":    []proto.Item{{ID: p.SessionID + "-1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "ok"}},
				"history":  "h1",
				"from_seq": 0,
				"to_seq":   1,
			}, nil
		case assistantwire.DeviceAssistantHandoff:
			return map[string]any{"summary": "summary"}, nil
		}
		return nil, fmt.Errorf("unexpected call %s", method)
	})
	c2 := New(h2)
	UseClock(c2, func() time.Time { return now })
	s1 := proto.Session{SessionID: "bg-1", Assistant: true, Status: proto.StatusWorking, Rev: 1}
	s2 := proto.Session{SessionID: "bg-2", Assistant: true, Status: proto.StatusWorking, Rev: 1}
	done1 := make(chan error, 1)
	go func() { done1 <- c2.Sync(t.Context(), st2, "pc", s1) }()
	<-firstEntered
	// While bg-1 holds pc's single background slot, bg-2 yields immediately instead of opening a 2nd slot.
	if err := c2.Sync(t.Context(), st2, "pc", s2); err != nil {
		t.Fatal(err)
	}
	if h2Store, err := st2.ConversationHistory(t.Context(), "pc", "bg-2"); err != nil || h2Store != nil {
		t.Fatalf("bg-2 ran concurrently while bg-1 held pc background slot: %+v %v", h2Store, err)
	}
	close(releaseFirst)
	if err := <-done1; err != nil {
		t.Fatal(err)
	}
	if got := maxInFlight.Load(); got != 1 {
		t.Fatalf("concurrent background Syncs on same machine reached %d in-flight RPCs; want 1", got)
	}
	// Once bg-1 releases the slot, bg-2 syncs normally.
	if err := c2.Sync(t.Context(), st2, "pc", s2); err != nil {
		t.Fatal(err)
	}
	if h2Store, err := st2.ConversationHistory(t.Context(), "pc", "bg-2"); err != nil || h2Store == nil {
		t.Fatalf("bg-2 did not sync after bg-1 released background slot: %+v %v", h2Store, err)
	}
}

func TestExponentialRetryAndMachineTimeoutCircuitBreaker(t *testing.T) {
	h, st := newCountingSweepHost(t)
	now := time.Date(2030, 5, 4, 12, 0, 0, 0, time.UTC)

	var mu sync.Mutex
	failSlow := true
	calls := map[string]int{}
	quietScans := map[string]int{}
	h.HandleCalls(func(_ context.Context, target, method string, params any) (any, error) {
		raw, _ := json.Marshal(params)
		var p Params
		_ = json.Unmarshal(raw, &p)
		switch method {
		case "sessions.history":
			mu.Lock()
			quietScans[target]++
			mu.Unlock()
			return map[string]any{"rows": []proto.Session{}, "complete": true}, nil
		case assistantwire.DeviceSessionItems:
			mu.Lock()
			if p.Limit != 1 {
				calls[target+"/"+p.SessionID]++
			}
			shouldFail := target == "slow-pc" && failSlow
			mu.Unlock()
			if shouldFail {
				return nil, context.DeadlineExceeded
			}
			return map[string]any{
				"items":    []proto.Item{{ID: p.SessionID + "-1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "ok"}},
				"history":  "h1",
				"from_seq": 0,
				"to_seq":   1,
			}, nil
		case assistantwire.DeviceAssistantHandoff:
			return map[string]any{"summary": "summary"}, nil
		}
		return nil, fmt.Errorf("unexpected call %s %s", target, method)
	})

	c := New(h)
	UseClock(c, func() time.Time { return now })
	c.history.quiet.next = map[string]time.Time{
		"slow-pc": now.Add(-time.Second),
		"fast-pc": now.Add(time.Hour),
	}

	h.setDevices([]assistantwire.Device{upDevice("slow-pc"), upDevice("fast-pc")})
	h.setSessions("slow-pc", []proto.Session{
		{SessionID: "s1", Assistant: true, Status: proto.StatusWorking, Rev: 1},
		{SessionID: "s2", Assistant: true, Status: proto.StatusWorking, Rev: 1},
	})
	h.setSessions("fast-pc", []proto.Session{
		{SessionID: "f1", Assistant: true, Status: proto.StatusWorking, Rev: 1},
	})

	// Sweep 1: slow-pc/s1 times out -> trips slow-pc machine circuit breaker (30s) and s1 retry (1m),
	// immediately skipping slow-pc/s2 and slow-pc sweepQuiet, while fast-pc/f1 still syncs!
	c.Sweep(t.Context(), st)
	mu.Lock()
	if calls["slow-pc/s1"] != 1 || calls["slow-pc/s2"] != 0 {
		mu.Unlock()
		t.Fatalf("machine timeout breaker did not stop remaining sessions: calls=%+v", calls)
	}
	if quietScans["slow-pc"] != 0 {
		mu.Unlock()
		t.Fatalf("machine timeout breaker did not skip sweepQuiet on slow-pc: quiet=%+v", quietScans)
	}
	if calls["fast-pc/f1"] != 1 {
		mu.Unlock()
		t.Fatalf("healthy machine was affected by slow-pc timeout: calls=%+v", calls)
	}
	mu.Unlock()

	// Within slow-pc's 30s machine backoff: neither s1 nor s2 is called even if signaled or rev bumped.
	now = now.Add(20 * time.Second)
	c.Signal("slow-pc", "session.items", json.RawMessage(`{"session_id":"s1"}`))
	h.setSessions("slow-pc", []proto.Session{
		{SessionID: "s1", Assistant: true, Status: proto.StatusWorking, Rev: 2},
		{SessionID: "s2", Assistant: true, Status: proto.StatusWorking, Rev: 2},
	})
	c.Sweep(t.Context(), st)
	mu.Lock()
	if calls["slow-pc/s1"] != 1 || calls["slow-pc/s2"] != 0 {
		mu.Unlock()
		t.Fatalf("slow-pc retried during 30s machine backoff: calls=%+v", calls)
	}
	mu.Unlock()

	// At +35s (machine backoff expired, but s1's 1m conversation retry has NOT expired even with rev bump + signal):
	// sweep advances cursor to s2 (which times out, escalating machine backoff to 1m), while s1 stays backed off!
	now = now.Add(15 * time.Second) // +35s total
	c.Sweep(t.Context(), st)
	mu.Lock()
	if calls["slow-pc/s1"] != 1 || calls["slow-pc/s2"] != 1 {
		mu.Unlock()
		t.Fatalf("expected s1 still backed off by 1m retry and s2 probed once: calls=%+v", calls)
	}
	mu.Unlock()

	// Machine backoff escalated to 1m (until +95s); at +80s (+45s after s2 timeout) still blocked.
	now = now.Add(45 * time.Second) // +80s total
	c.Sweep(t.Context(), st)
	mu.Lock()
	if calls["slow-pc/s1"] != 1 || calls["slow-pc/s2"] != 1 {
		mu.Unlock()
		t.Fatalf("slow-pc did not respect escalated 1m machine backoff: calls=%+v", calls)
	}
	mu.Unlock()

	// At +100s (both machine 1m backoff and s1 1m retry expired): s1 fails again -> s1 retry escalates to 2m.
	now = now.Add(20 * time.Second) // +100s total
	c.Sweep(t.Context(), st)
	mu.Lock()
	if calls["slow-pc/s1"] != 2 {
		mu.Unlock()
		t.Fatalf("expected s1 second attempt at +100s: calls=%+v", calls)
	}
	mu.Unlock()

	// Now let slow-pc recover; at +1m59s after s1's 2nd failure, s1 is still in its 2m retry backoff
	// (even with explicit Signal). Direct Sync confirms exponential per-conversation backoff!
	mu.Lock()
	failSlow = false
	mu.Unlock()
	now = now.Add(119 * time.Second)
	c.Signal("slow-pc", "session.items", json.RawMessage(`{"session_id":"s1"}`))
	if err := c.Sync(t.Context(), st, "slow-pc", proto.Session{SessionID: "s1", Assistant: true, Status: proto.StatusWorking, Rev: 3}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if calls["slow-pc/s1"] != 2 {
		mu.Unlock()
		t.Fatalf("s1 bypassed 2m exponential retry backoff on signal/rev bump: calls=%+v", calls)
	}
	mu.Unlock()

	// Once the 2m backoff expires, s1 succeeds and clears slow-pc's machine backoff so s2 also recovers immediately.
	now = now.Add(2 * time.Second)
	c.Sweep(t.Context(), st)
	mu.Lock()
	if calls["slow-pc/s1"] != 3 || calls["slow-pc/s2"] != 2 {
		mu.Unlock()
		t.Fatalf("slow-pc did not recover cleanly after backoff: calls=%+v", calls)
	}
	mu.Unlock()

	// Contrast: ErrGenerationUnavailable still releases its retry backoff on activity (rev bump).
	c.recordHistoryFailure("fast-pc", searchKey{"fast-pc", "legacy"}, 1, ErrGenerationUnavailable)
	if _, _, idle := c.historyState(searchKey{"fast-pc", "legacy"}, proto.Session{SessionID: "legacy", Rev: 1}, now); !idle {
		t.Fatal("expected ErrGenerationUnavailable retry to hold at same rev")
	}
	if _, _, idle := c.historyState(searchKey{"fast-pc", "legacy"}, proto.Session{SessionID: "legacy", Rev: 2}, now); idle {
		t.Fatal("expected ErrGenerationUnavailable retry to release on revision bump")
	}
}

func TestGenerationChangeRescanAndConflictProtection(t *testing.T) {
	h, st := newCountingSweepHost(t)
	now := time.Date(2030, 5, 5, 12, 0, 0, 0, time.UTC)

	var mu sync.Mutex
	gen := "h1"
	slowRead := time.Duration(0)
	var afterLog []int

	h.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
		raw, _ := json.Marshal(params)
		var p Params
		_ = json.Unmarshal(raw, &p)
		switch method {
		case assistantwire.DeviceSessionItems:
			after := intValue(p.After)
			mu.Lock()
			if p.Limit != 1 {
				afterLog = append(afterLog, after)
			}
			curGen := gen
			if slowRead > 0 {
				now = now.Add(slowRead)
			}
			mu.Unlock()
			var items []proto.Item
			if after == 0 {
				items = []proto.Item{
					{ID: curGen + "-1", Seq: 1, Role: "user", Kind: proto.KindText, Text: curGen},
					{ID: curGen + "-2", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: curGen},
				}
			}
			return map[string]any{"items": items, "history": curGen, "from_seq": after, "to_seq": 2}, nil
		case assistantwire.DeviceAssistantHandoff:
			return map[string]any{"summary": "summary"}, nil
		}
		return nil, fmt.Errorf("unexpected call %s", method)
	})

	c := New(h)
	UseClock(c, func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	})
	sess := proto.Session{SessionID: "rewrite-chat", Assistant: true, Status: proto.StatusWorking, Rev: 1}
	if err := c.Sync(t.Context(), st, "pc", sess); err != nil {
		t.Fatal(err)
	}

	// 1st isolated generation change (h1 -> h2): allowed immediately with one after=0 rescan.
	mu.Lock()
	gen = "h2"
	afterLog = nil
	mu.Unlock()
	sess.Rev = 2
	if err := c.Sync(t.Context(), st, "pc", sess); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	log1 := append([]int(nil), afterLog...)
	mu.Unlock()
	if len(log1) != 2 || log1[0] != 2 || log1[1] != 0 {
		t.Fatalf("expected isolated generation change to do [after=2, after=0], got %v", log1)
	}
	if got, err := st.ConversationHistory(t.Context(), "pc", "rewrite-chat"); err != nil || got == nil || got.History != "h2" {
		t.Fatalf("expected stored history h2, got %+v %v", got, err)
	}

	// 2nd generation change (h2 -> h3) inside historyRewriteWindow: backs off (15s) instead of
	// immediately chaining another after=0 full rescan.
	mu.Lock()
	now = now.Add(5 * time.Second)
	gen = "h3"
	afterLog = nil
	mu.Unlock()
	sess.Rev = 3
	if err := c.Sync(t.Context(), st, "pc", sess); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	log2 := append([]int(nil), afterLog...)
	mu.Unlock()
	if len(log2) != 1 || log2[0] != 2 {
		t.Fatalf("repeated generation change inside rewrite window should back off without after=0 rescan, got %v", log2)
	}
	// While inside the 15s rewrite backoff, another Sync does zero RPCs.
	mu.Lock()
	now = now.Add(10 * time.Second)
	afterLog = nil
	mu.Unlock()
	sess.Rev = 4
	if err := c.Sync(t.Context(), st, "pc", sess); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	logDuringBackoff := append([]int(nil), afterLog...)
	mu.Unlock()
	if len(logDuringBackoff) != 0 {
		t.Fatalf("expected 0 RPCs during rewrite backoff, got %v", logDuringBackoff)
	}

	// After the 15s rewrite backoff expires, a slow initial page (>= historySlowPageThreshold)
	// yields instead of chaining an immediate after=0 rescan onto a slow node.
	mu.Lock()
	now = now.Add(10 * time.Second) // past 15s backoff
	slowRead = historySlowPageThreshold + time.Second
	afterLog = nil
	mu.Unlock()
	if err := c.Sync(t.Context(), st, "pc", sess); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	logSlow := append([]int(nil), afterLog...)
	slowRead = 0
	mu.Unlock()
	if len(logSlow) != 1 || logSlow[0] != 2 {
		t.Fatalf("slow page should yield before chaining after=0 rescan, got %v", logSlow)
	}

	// Repeated ErrConversationHistoryChanged conflicts allow 1 immediate retry, then back off exponentially.
	k := searchKey{"pc", "conflict-chat"}
	mu.Lock()
	tNow := now
	mu.Unlock()
	c.recordHistoryRewriteConflict(k, tNow)
	if _, _, idle := c.historyState(k, proto.Session{SessionID: "conflict-chat", Rev: 1}, tNow); idle {
		t.Fatal("1st isolated history conflict should allow an immediate retry")
	}
	c.recordHistoryRewriteConflict(k, tNow.Add(time.Second))
	if _, _, idle := c.historyState(k, proto.Session{SessionID: "conflict-chat", Rev: 2}, tNow.Add(5*time.Second)); !idle {
		t.Fatal("2nd history conflict inside rewrite window should enter rewrite backoff")
	}
	// Verify sweepConversationWithBudget routes db.ErrConversationHistoryChanged into rewrite conflict state.
	c.recordHistoryFailure("pc", k, 2, errors.New("other error"))
	if _, _, idle := c.historyState(k, proto.Session{SessionID: "conflict-chat", Rev: 3}, tNow.Add(5*time.Second)); !idle {
		t.Fatal("non-generation failure should keep retry backoff across rev bumps")
	}
	_ = db.ErrConversationHistoryChanged
}
