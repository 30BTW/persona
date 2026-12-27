package convsrc

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type fakeConvPipeFrame struct {
	ID     string          `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *ext.Error      `json:"error,omitempty"`
}

type fakeConvHubState struct {
	mu            sync.Mutex
	convs         []map[string]any
	failListPage2 bool
	msgsByID      map[string][]wire.AssistantMessage
	msgCalls      map[string]int
	lastUntil     map[string]string
	listCallCnt   atomic.Int32
}

func startFakeConvHub(t *testing.T, st *fakeConvHubState) *ext.Hub {
	t.Helper()
	if st.msgCalls == nil {
		st.msgCalls = map[string]int{}
	}
	if st.lastUntil == nil {
		st.lastUntil = map[string]string{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	toExt, fromHub := io.Pipe()
	fromExt, toHub := io.Pipe()
	t.Cleanup(func() {
		cancel()
		_ = fromHub.Close()
		_ = toHub.Close()
		_ = toExt.Close()
		_ = fromExt.Close()
	})
	got := make(chan *ext.Hub, 1)
	prog := ext.Program{ID: "enkeep-memory", Init: func(_ context.Context, _ *ext.Init, h *ext.Hub) (map[string]any, error) {
		got <- h
		return nil, nil
	}}
	go func() { _ = ext.Serve(ctx, toExt, toHub, prog) }()

	var wmu sync.Mutex
	send := func(fr fakeConvPipeFrame) {
		b, _ := json.Marshal(fr)
		wmu.Lock()
		defer wmu.Unlock()
		_, _ = fromHub.Write(append(b, '\n'))
	}
	go func() {
		sc := bufio.NewScanner(fromExt)
		sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for sc.Scan() {
			var f fakeConvPipeFrame
			if json.Unmarshal(sc.Bytes(), &f) != nil || f.Method == "" {
				continue
			}
			var res any
			switch f.Method {
			case "assistant.conversations":
				n := st.listCallCnt.Add(1)
				if st.failListPage2 && n == 1 {
					res = map[string]any{"items": st.convs, "next_offset": 1}
				} else if st.failListPage2 && n >= 2 {
					send(fakeConvPipeFrame{ID: f.ID, Error: &ext.Error{Code: "internal", Message: "page 2 failed"}})
					continue
				} else {
					res = map[string]any{"items": st.convs}
				}
			case "assistant.messages":
				var p wire.AssistantMessagesParams
				_ = json.Unmarshal(f.Params, &p)
				st.mu.Lock()
				st.msgCalls[p.ID]++
				st.lastUntil[p.ID] = p.Until
				all := st.msgsByID[p.ID]
				st.mu.Unlock()
				var sinceT, untilT time.Time
				if p.Since != "" {
					sinceT, _ = time.Parse(time.RFC3339, p.Since)
				}
				if p.Until != "" {
					untilT, _ = time.Parse(time.RFC3339, p.Until)
				}
				var filtered []wire.AssistantMessage
				for _, m := range all {
					if !sinceT.IsZero() && m.At.Before(sinceT) {
						continue
					}
					if !untilT.IsZero() && !m.At.Before(untilT) {
						continue
					}
					filtered = append(filtered, m)
				}
				res = wire.AssistantMessagesResult{Messages: filtered}
			}
			raw, _ := json.Marshal(res)
			send(fakeConvPipeFrame{ID: f.ID, Result: raw})
		}
	}()
	send(fakeConvPipeFrame{ID: "init-1", Method: "initialize", Params: json.RawMessage(`{"protocol":1}`)})
	select {
	case h := <-got:
		return h
	case <-time.After(5 * time.Second):
		t.Fatal("fake conv hub did not initialize")
		return nil
	}
}

type noopKBSource struct{}

func (noopKBSource) Recent(context.Context, time.Time, time.Time) ([]wire.KBEntry, error) {
	return nil, nil
}
func (noopKBSource) List(context.Context, string) ([]wire.KBEntry, error) { return nil, nil }
func (noopKBSource) Get(context.Context, string, string) (wire.KBDetail, error) {
	return wire.KBDetail{}, kbsrc.ErrNotFound
}
func (noopKBSource) Day(context.Context, string, string) (wire.KBDayResult, error) {
	return wire.KBDayResult{}, kbsrc.ErrNotFound
}
func (noopKBSource) Update(context.Context, wire.KBUpdateParams) (map[string]json.RawMessage, error) {
	return nil, nil
}
func (noopKBSource) Owner(context.Context) (wire.KBOwner, error) { return wire.KBOwner{}, nil }

func TestSpawnedConversationProbeCachesOnDailyAndReadsMultiDayWithoutObservedUntil(t *testing.T) {
	dayStart := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	dayEnd := dayStart.AddDate(0, 0, 1)

	st := &fakeConvHubState{
		convs: []map[string]any{
			{"id": "spawn-today", "title": "Supervisor Today", "updated": dayStart.Add(10 * time.Hour), "origin": "spawned"},
			{"id": "spawn-nextday", "title": "Supervisor Next Day", "updated": dayEnd.Add(2 * time.Hour), "origin": "spawned"},
		},
		msgsByID: map[string][]wire.AssistantMessage{
			"spawn-today": {
				{Seq: 1, At: dayStart.Add(9 * time.Hour), Role: wire.AssistantRoleUser, Text: "Please check the release checklist."},
				{Seq: 2, At: dayStart.Add(9*time.Hour + time.Minute), Role: wire.AssistantRoleAssistant, Text: "Checked and ready."},
			},
			"spawn-nextday": {
				{Seq: 1, At: dayStart.Add(22 * time.Hour), Role: wire.AssistantRoleAssistant, Text: "Automated nightly ping."},
				{Seq: 2, At: dayEnd.Add(time.Hour), Role: wire.AssistantRoleUser, Text: "Human reply on the next day."},
			},
		},
	}
	hub := startFakeConvHub(t, st)
	src := With(noopKBSource{}, Hub{H: hub}, time.UTC)

	var logs []string
	baseCtx := kbsrc.WithReadHooks(context.Background(), kbsrc.ReadHooks{
		Logf: func(format string, args ...any) {
			logs = append(logs, fmt.Sprintf(format, args...))
		},
	})

	// Daily read sets kbsrc.WithObservedUntil(ctx, dayEnd): probe uses dayEnd, excludes next-day human turn,
	// and attaches probed turns to Conversation so Day issues 0 extra RPCs.
	dailyCtx := kbsrc.WithObservedUntil(baseCtx, dayEnd)
	entries, err := src.Recent(dailyCtx, dayStart, time.Time{})
	if err != nil {
		t.Fatalf("daily Recent failed: %v", err)
	}
	if len(entries) != 1 || entries[0].ID != Prefix+"spawn-today" {
		t.Fatalf("expected only spawn-today admitted on single-day read, got %+v", entries)
	}
	st.mu.Lock()
	untilSent := st.lastUntil["spawn-nextday"]
	callsBeforeDay := st.msgCalls["spawn-today"]
	st.mu.Unlock()
	if untilSent != dayEnd.UTC().Format(time.RFC3339) {
		t.Fatalf("expected probe until=%s, got %q", dayEnd.UTC().Format(time.RFC3339), untilSent)
	}
	if callsBeforeDay != 1 {
		t.Fatalf("expected 1 probe message call for spawn-today, got %d", callsBeforeDay)
	}

	dayRes, err := src.Day(dailyCtx, Prefix+"spawn-today", "2026-12-23")
	if err != nil || len(dayRes.Messages) != 2 {
		t.Fatalf("Day failed: res=%+v err=%v", dayRes, err)
	}
	st.mu.Lock()
	callsAfterDay := st.msgCalls["spawn-today"]
	st.mu.Unlock()
	if callsAfterDay != 1 {
		t.Fatalf("expected Day to reuse Conversation.probed (total 1 call), got %d", callsAfterDay)
	}

	// ClearProbeCache releases cached turns so Day reads from hub again.
	src.ClearProbeCache()
	if _, err := src.Day(dailyCtx, Prefix+"spawn-today", "2026-12-23"); err != nil {
		t.Fatalf("Day after clear failed: %v", err)
	}
	st.mu.Lock()
	callsAfterClear := st.msgCalls["spawn-today"]
	st.mu.Unlock()
	if callsAfterClear != 2 {
		t.Fatalf("expected Day after ClearProbeCache to re-read (total 2 calls), got %d", callsAfterClear)
	}

	// Verify content-free logs contain count, pages, list_elapsed, and probe_elapsed.
	joined := strings.Join(logs, "\n")
	for _, want := range []string{"source=assistant.conversations count=1 pages=", "list_elapsed=", "probe_elapsed="} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected log containing %q, got:\n%s", want, joined)
		}
	}

	// Verify Minor #1: probed cache checks start bound even when end bound matches.
	// Recent starts at 06:00 with ObservedUntil=dayEnd; Day("2026-12-23") has the SAME end
	// (dayEnd) but start=00:00, so it must NOT reuse the 06:00-bounded probed turns.
	st.mu.Lock()
	st.msgCalls["spawn-today"] = 0
	st.mu.Unlock()
	if _, err := src.Recent(dailyCtx, dayStart.Add(6*time.Hour), time.Time{}); err != nil {
		t.Fatalf("re-probe Recent failed: %v", err)
	}
	if res, err := src.Day(dailyCtx, Prefix+"spawn-today", "2026-12-23"); err != nil || len(res.Messages) != 2 {
		t.Fatalf("Day with different start and same end failed: res=%+v err=%v", res, err)
	}
	st.mu.Lock()
	diffStartCalls := st.msgCalls["spawn-today"]
	st.mu.Unlock()
	if diffStartCalls != 2 {
		t.Fatalf("same end with different start must not reuse probed cache (want 2 calls, got %d)", diffStartCalls)
	}

	// Verify §6.6: probe cache memory cap (> maxProbedBytes) falls back to re-reading in Day().
	origMax := maxProbedBytes
	maxProbedBytes = 64 // smaller than even one conversation's turns
	t.Cleanup(func() { maxProbedBytes = origMax })
	st.mu.Lock()
	st.msgCalls["spawn-today"] = 0
	st.mu.Unlock()
	if _, err := src.Recent(dailyCtx, dayStart, time.Time{}); err != nil {
		t.Fatalf("capped Recent failed: %v", err)
	}
	if _, err := src.Day(dailyCtx, Prefix+"spawn-today", "2026-12-23"); err != nil {
		t.Fatalf("Day after cap fallback failed: %v", err)
	}
	st.mu.Lock()
	cappedCalls := st.msgCalls["spawn-today"]
	st.mu.Unlock()
	if cappedCalls != 2 {
		t.Fatalf("exceeding maxProbedBytes must fall back to Day re-read (want 2 calls, got %d)", cappedCalls)
	}
	maxProbedBytes = origMax

	// Multi-day read (no ObservedUntil): next-day human turn MUST still be admitted,
	// and probed turns MUST NOT be cached on Conversation — assert on BOTH the first day
	// and the last day (2026-12-24, whose end matches multi-day until).
	st.mu.Lock()
	st.msgCalls = map[string]int{}
	st.mu.Unlock()
	multiEntries, err := src.Recent(baseCtx, dayStart, dayEnd.AddDate(0, 0, 1))
	if err != nil {
		t.Fatalf("multi-day Recent failed: %v", err)
	}
	if len(multiEntries) != 2 {
		t.Fatalf("expected both conversations admitted in multi-day read, got %+v", multiEntries)
	}
	if _, err := src.Day(baseCtx, Prefix+"spawn-nextday", "2026-12-24"); err != nil {
		t.Fatalf("last-day Day after multi-day read failed: %v", err)
	}
	st.mu.Lock()
	lastDayCalls := st.msgCalls["spawn-nextday"]
	st.mu.Unlock()
	if lastDayCalls != 2 {
		t.Fatalf("multi-day read without ObservedUntil must not cache probed turns on last day (expected 2 calls, got %d)", lastDayCalls)
	}

	// Single-day range without ObservedUntil: start and end match Day("2026-12-23") exactly,
	// so only the hasObs guard prevents attaching probed turns; Day() must still issue a 2nd RPC.
	st.mu.Lock()
	st.msgCalls = map[string]int{}
	st.mu.Unlock()
	if _, err := src.Recent(baseCtx, dayStart, dayEnd); err != nil {
		t.Fatalf("single-day Recent without ObservedUntil failed: %v", err)
	}
	if _, err := src.Day(baseCtx, Prefix+"spawn-today", "2026-12-23"); err != nil {
		t.Fatalf("Day after single-day read without ObservedUntil failed: %v", err)
	}
	st.mu.Lock()
	noObsSingleDayCalls := st.msgCalls["spawn-today"]
	st.mu.Unlock()
	if noObsSingleDayCalls != 2 {
		t.Fatalf("single-day read without ObservedUntil must not cache probed turns (expected 2 calls, got %d)", noObsSingleDayCalls)
	}
}

func TestSpawnedConversationProbeErrorHandling(t *testing.T) {
	dayStart := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	dayEnd := dayStart.AddDate(0, 0, 1)

	t.Run("pause propagates verbatim during probe", func(t *testing.T) {
		errPaused := fmt.Errorf("background paused")
		st := &fakeConvHubState{
			convs: []map[string]any{
				{"id": "s1", "title": "Sup 1", "updated": dayStart.Add(time.Hour), "origin": "spawned"},
			},
		}
		hub := startFakeConvHub(t, st)
		src := With(noopKBSource{}, Hub{H: hub}, time.UTC)
		ctx := kbsrc.WithObservedUntil(kbsrc.WithReadHooks(context.Background(), kbsrc.ReadHooks{
			CheckYield: func(context.Context) error {
				if st.listCallCnt.Load() >= 1 {
					return errPaused
				}
				return nil
			},
		}), dayEnd)
		_, err := src.Recent(ctx, dayStart, time.Time{})
		if st.listCallCnt.Load() != 1 {
			t.Fatalf("expected pause to trigger during probe after list, listCalls=%d", st.listCallCnt.Load())
		}
		if err == nil || !strings.Contains(err.Error(), errPaused.Error()) {
			t.Fatalf("expected pause error propagated verbatim, got %v", err)
		}
	})

	t.Run("suspend propagates verbatim during probe including unwrapped RPC error", func(t *testing.T) {
		errSuspended := fmt.Errorf("host pressure suspended")
		st := &fakeConvHubState{
			convs: []map[string]any{
				{"id": "s1", "title": "Sup 1", "updated": dayStart.Add(time.Hour), "origin": "spawned"},
			},
		}
		hub := startFakeConvHub(t, st)
		src := With(noopKBSource{}, Hub{H: hub}, time.UTC)
		var suspended atomic.Bool
		ctx := kbsrc.WithObservedUntil(kbsrc.WithReadHooks(context.Background(), kbsrc.ReadHooks{
			RunRPC: func(c context.Context, kind string, _ bool, fn func(context.Context) error) error {
				if kind == "assistant.messages" {
					// Simulate an RPC returning an unwrapped suspend error (not wrapped in yieldError).
					suspended.Store(true)
					return errSuspended
				}
				return fn(c)
			},
			CheckYield: func(context.Context) error {
				if suspended.Load() {
					return errSuspended
				}
				return nil
			},
		}), dayEnd)
		_, err := src.Recent(ctx, dayStart, time.Time{})
		if st.listCallCnt.Load() != 1 {
			t.Fatalf("expected suspend to trigger during probe after list, listCalls=%d", st.listCallCnt.Load())
		}
		if err == nil || !strings.Contains(err.Error(), errSuspended.Error()) {
			t.Fatalf("expected suspend error propagated verbatim, got %v", err)
		}
	})

	t.Run("single-page timeout leaves unverified without checkpoint and Day checks human turn", func(t *testing.T) {
		st := &fakeConvHubState{
			convs: []map[string]any{
				{"id": "s-human", "title": "Has Human", "updated": dayStart.Add(time.Hour), "origin": "spawned"},
				{"id": "s-bot", "title": "Bot Only", "updated": dayStart.Add(2 * time.Hour), "origin": "spawned"},
			},
			msgsByID: map[string][]wire.AssistantMessage{
				"s-human": {{Seq: 1, At: dayStart.Add(time.Hour), Role: wire.AssistantRoleUser, Text: "Real human message."}},
				"s-bot":   {{Seq: 1, At: dayStart.Add(2 * time.Hour), Role: wire.AssistantRoleAssistant, Text: "Automated bot log."}},
			},
		}
		hub := startFakeConvHub(t, st)
		src := With(noopKBSource{}, Hub{H: hub}, time.UTC)

		saved := map[string]json.RawMessage{}
		var probePhase atomic.Bool
		probePhase.Store(true)
		ctx := kbsrc.WithObservedUntil(kbsrc.WithReadHooks(context.Background(), kbsrc.ReadHooks{
			RunRPC: func(c context.Context, kind string, _ bool, fn func(context.Context) error) error {
				if kind == "assistant.messages" && probePhase.Load() {
					return context.DeadlineExceeded
				}
				return fn(c)
			},
			LoadSource: func(key string, dst any) bool {
				raw, ok := saved[key]
				return ok && json.Unmarshal(raw, dst) == nil
			},
			SaveSource: func(key string, val any) {
				raw, _ := json.Marshal(val)
				saved[key] = raw
			},
		}), dayEnd)

		entries, err := src.Recent(ctx, dayStart, time.Time{})
		if err != nil {
			t.Fatalf("Recent failed on probe timeout: %v", err)
		}
		if len(entries) != 2 {
			t.Fatalf("timed-out probes must stay unverified in list (want 2), got %+v", entries)
		}
		if _, wrote := saved["assistant.conversations.probe"]; wrote {
			t.Fatalf("timed-out probes must NOT write conclusions to checkpoint: %s", string(saved["assistant.conversations.probe"]))
		}

		// Now Day() runs without timeout: s-human succeeds, s-bot returns ErrNotFound (no unit).
		probePhase.Store(false)
		res, err := src.Day(ctx, Prefix+"s-human", "2026-12-23")
		if err != nil || len(res.Messages) != 1 {
			t.Fatalf("expected unverified s-human to succeed in Day(), got res=%+v err=%v", res, err)
		}
		if _, err := src.Day(ctx, Prefix+"s-bot", "2026-12-23"); err != kbsrc.ErrNotFound {
			t.Fatalf("expected unverified bot-only conversation to return ErrNotFound in Day(), got %v", err)
		}
	})

	t.Run("source ceiling hit mid-probe keeps user and unprobed conversations without extra probe RPCs", func(t *testing.T) {
		st := &fakeConvHubState{
			convs: []map[string]any{
				{"id": "u-direct", "title": "Direct User Chat", "updated": dayStart.Add(time.Hour), "origin": "user"},
				{"id": "s-slow", "title": "Slow Probe", "updated": dayStart.Add(2 * time.Hour), "origin": "spawned"},
				{"id": "s-tail-human", "title": "Tail Unprobed Human", "updated": dayStart.Add(3 * time.Hour), "origin": "spawned"},
				{"id": "s-tail-bot", "title": "Tail Unprobed Bot", "updated": dayStart.Add(4 * time.Hour), "origin": "spawned"},
			},
			msgsByID: map[string][]wire.AssistantMessage{
				"u-direct":     {{Seq: 1, At: dayStart.Add(time.Hour), Role: wire.AssistantRoleUser, Text: "Direct user message."}},
				"s-slow":       {{Seq: 1, At: dayStart.Add(2 * time.Hour), Role: wire.AssistantRoleUser, Text: "Slow probe message."}},
				"s-tail-human": {{Seq: 1, At: dayStart.Add(3 * time.Hour), Role: wire.AssistantRoleUser, Text: "Tail human message."}},
				"s-tail-bot":   {{Seq: 1, At: dayStart.Add(4 * time.Hour), Role: wire.AssistantRoleAssistant, Text: "Tail bot message."}},
			},
		}
		hub := startFakeConvHub(t, st)
		src := With(noopKBSource{}, Hub{H: hub}, time.UTC)

		// Source ceiling expires during the first spawned probe (s-slow), AFTER the list finished.
		var probeSlowOnce atomic.Bool
		var capLogs []string
		ctx := kbsrc.WithObservedUntil(kbsrc.WithReadHooks(context.Background(), kbsrc.ReadHooks{
			Logf: func(format string, args ...any) {
				capLogs = append(capLogs, fmt.Sprintf(format, args...))
			},
			RunSource: func(c context.Context, _ string, _ bool, fn func(context.Context) error) error {
				sctx, cancel := context.WithTimeout(c, 80*time.Millisecond)
				defer cancel()
				return fn(sctx)
			},
			RunRPC: func(c context.Context, kind string, _ bool, fn func(context.Context) error) error {
				if kind == "assistant.messages" && probeSlowOnce.CompareAndSwap(false, true) {
					select {
					case <-time.After(120 * time.Millisecond):
					case <-c.Done():
						return c.Err()
					}
				}
				return fn(c)
			},
		}), dayEnd)

		entries, err := src.Recent(ctx, dayStart, time.Time{})
		if err != nil {
			t.Fatalf("Recent failed when source cap hit mid-probe: %v", err)
		}
		if strings.Contains(strings.Join(capLogs, "\n"), "incomplete=true") {
			t.Fatalf("source cap after full list must NOT log incomplete=true:\n%s", strings.Join(capLogs, "\n"))
		}
		// All 4 conversations from this page must be kept (u-direct + 3 unverified spawned).
		if len(entries) != 4 {
			t.Fatalf("expected all 4 conversations kept on mid-probe source cap, got %d: %+v", len(entries), entries)
		}
		st.mu.Lock()
		tailHumanProbeCalls := st.msgCalls["s-tail-human"]
		tailBotProbeCalls := st.msgCalls["s-tail-bot"]
		st.mu.Unlock()
		if tailHumanProbeCalls != 0 || tailBotProbeCalls != 0 {
			t.Fatalf("remaining unprobed conversations must NOT be probed after source cap, got calls human=%d bot=%d",
				tailHumanProbeCalls, tailBotProbeCalls)
		}

		// Day() reads fresh without the expired source cap: u-direct & s-tail-human succeed, s-tail-bot returns ErrNotFound.
		freshCtx := context.Background()
		if res, err := src.Day(freshCtx, Prefix+"u-direct", "2026-12-23"); err != nil || len(res.Messages) != 1 {
			t.Fatalf("Day(u-direct) failed: res=%+v err=%v", res, err)
		}
		if res, err := src.Day(freshCtx, Prefix+"s-tail-human", "2026-12-23"); err != nil || len(res.Messages) != 1 {
			t.Fatalf("Day(s-tail-human) failed: res=%+v err=%v", res, err)
		}
		if _, err := src.Day(freshCtx, Prefix+"s-tail-bot", "2026-12-23"); err != kbsrc.ErrNotFound {
			t.Fatalf("Day(s-tail-bot) expected ErrNotFound, got %v", err)
		}
	})

	t.Run("list page 2 failure logs incomplete=true and preserves page 1 conversations", func(t *testing.T) {
		st := &fakeConvHubState{
			failListPage2: true,
			convs: []map[string]any{
				{"id": "p1-a", "title": "Page 1 A", "updated": dayStart.Add(time.Hour), "origin": "user"},
				{"id": "p1-b", "title": "Page 1 B", "updated": dayStart.Add(2 * time.Hour), "origin": "user"},
			},
		}
		hub := startFakeConvHub(t, st)
		src := With(noopKBSource{}, Hub{H: hub}, time.UTC)

		var logs []string
		ctx := kbsrc.WithObservedUntil(kbsrc.WithReadHooks(context.Background(), kbsrc.ReadHooks{
			Logf: func(format string, args ...any) {
				logs = append(logs, fmt.Sprintf(format, args...))
			},
		}), dayEnd)

		entries, err := src.Recent(ctx, dayStart, time.Time{})
		if err != nil {
			t.Fatalf("Recent must not fail the day when conversation list page 2 fails, got %v", err)
		}
		if len(entries) != 2 {
			t.Fatalf("expected both page-1 conversations preserved, got %+v", entries)
		}
		joined := strings.Join(logs, "\n")
		if !strings.Contains(joined, "source=assistant.conversations ") || !strings.Contains(joined, "incomplete=true") {
			t.Fatalf("expected source=assistant.conversations ... incomplete=true in logs, got:\n%s", joined)
		}
	})
}
