package history

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
)

func TestH02_MultiDayCancelBeatsRefusedNoFirstDaySkip(t *testing.T) {
	hs, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kb := newFakeKB()
	kb.addDay("c1", "2025-05-01", []string{"10:00 A: first day message long enough for admission"}, "")
	kb.addDay("c1", "2025-05-02", []string{"10:00 A: second day message long enough for admission"}, "")
	q := hs.TypedQueue()
	for _, it := range []QueueItem{
		{Chat: "c1", Day: "2025-05-01", Fingerprint: "fp1", Era: EraHistory, Kind: QueueKindEnqueued},
		{Chat: "c1", Day: "2025-05-02", Fingerprint: "fp2", Era: EraHistory, Kind: QueueKindEnqueued},
	} {
		if _, err := q.EnqueueIfNew(it); err != nil {
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	var calls atomic.Int32
	caller := funcCaller(func(_ context.Context, _ ContractRequest) (string, error) {
		calls.Add(1)
		// Cancel context AND return ErrRefused simultaneously on the multi-day composite!
		cancel()
		return "", model.ErrRefused
	})

	cfg := DefaultExecConfig()
	cfg.Mode = ModeShadow
	cfg.Now = fixedClock()
	cfg.Model = caller
	cfg.MaxUnitsPerRun = 10
	cfg.MemorySample = func() int64 { return 10 }
	cfg.Sleep = func(context.Context, time.Duration) error { return nil }

	rep, err := RunExecute(ctx, ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
	if err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("RunExecute: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", calls.Load())
	}
	if rep.SkippedByRefusal != 0 || rep.Acked != 0 {
		t.Fatalf("H02 violation: SkippedByRefusal=%d Acked=%d, want 0/0 when ctx canceled on multi-day pack", rep.SkippedByRefusal, rep.Acked)
	}
	for _, oc := range rep.Outcomes {
		if oc.Reason == skipReasonModelRefused {
			t.Fatalf("H02 violation: day %s marked %s despite ctx cancellation", oc.Day, oc.Reason)
		}
		if oc.Status != "skipped" {
			t.Fatalf("day %s status = %q, want skipped", oc.Day, oc.Status)
		}
	}
	pending, err := q.Pending()
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 2 {
		t.Fatalf("H02 violation: pending queue len = %d, want 2 (no day may be Acked)", len(pending))
	}
	var doneRecords []ExtractDoneRecord
	if err := hs.ExtractDoneLog().Stream(func(line []byte) error {
		var rec ExtractDoneRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			return err
		}
		doneRecords = append(doneRecords, rec)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(doneRecords) != 0 {
		t.Fatalf("H02 violation: extract-done log has %d record(s), want 0: %+v", len(doneRecords), doneRecords)
	}
}

func TestH06_DeferredFlushUnderActiveTxnDoesNotAckQueue(t *testing.T) {
	hs, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kb := newFakeKB()
	kb.addDay("c1", "2025-05-10", []string{"10:00 A: Prefer dark mode on every workstation."}, "")
	q := hs.TypedQueue()
	if _, err := q.EnqueueIfNew(QueueItem{Chat: "c1", Day: "2025-05-10", Fingerprint: "fp10", Era: EraHistory, Kind: QueueKindEnqueued}); err != nil {
		t.Fatal(err)
	}

	sink := &deferredFlushSink{}
	caller := funcCaller(func(_ context.Context, _ ContractRequest) (string, error) {
		return `{"observations":[{"facet":"preference","text":"Prefer dark mode on every workstation.","evidence":[{"n":1,"quote":"Prefer dark mode on every workstation.","speaker":"A"}]}]}`, nil
	})

	cfg := DefaultExecConfig()
	cfg.Mode = ModePilot
	cfg.Sink = sink
	cfg.Now = fixedClock()
	cfg.Model = caller
	cfg.MaxUnitsPerRun = 10
	cfg.MemorySample = func() int64 { return 10 }
	cfg.Sleep = func(context.Context, time.Duration) error { return nil }

	rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
	if err != nil {
		t.Fatalf("RunExecute: %v", err)
	}
	if sink.flushCalls.Load() == 0 {
		t.Fatalf("expected FlushHistory to be invoked")
	}
	if rep.Acked != 0 {
		t.Fatalf("H06 violation: Acked = %d, want 0 when FlushHistory defers (returns false,nil with pending bytes)", rep.Acked)
	}
	pending, err := q.Pending()
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 {
		t.Fatalf("H06 violation: pending len = %d, want 1 (must remain unacked until durable save)", len(pending))
	}
}

type deferredFlushSink struct {
	committed  atomic.Int64
	flushCalls atomic.Int64
}

func (s *deferredFlushSink) CommitHistoryUnit(_ context.Context, p *UnitProjection, _ RunMode) error {
	if p != nil && len(p.Entries) > 0 {
		s.committed.Add(int64(len(p.Entries)))
	}
	return nil
}

func (s *deferredFlushSink) PendingHistoryBytes() int64 {
	if s.committed.Load() > 0 {
		return 512
	}
	return 0
}

func (s *deferredFlushSink) NeedsHistoryPublish() bool {
	return s.committed.Load() > 0
}

func (s *deferredFlushSink) FlushHistory() (bool, error) {
	s.flushCalls.Add(1)
	// Simulates Store.TxnActive(): deferred without error while bytes remain pending.
	return false, nil
}

func TestH08_RepackAfterFreshReadAndFingerprintVerify(t *testing.T) {
	t.Run("repacks_when_fresh_read_exceeds_8k_budget", func(t *testing.T) {
		hs, err := Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		// P1-7: scan-phase ReadDay returns a small ~100-token message so scan-time
		// packing bundles BOTH days into ONE work item; execution-phase ReadDay
		// returns ~5250 tokens per day (~10500 > 8000 DefaultPackMaxBodyTokens), so
		// removing processWork's fresh-read re-pack MUST fail this test!
		bigBody := strings.Repeat("harbor deploy status report ", 750) // ~21000 chars -> ~5250 tokens
		baseKB := newFakeKB()
		baseKB.addDay("c1", "2025-06-01", []string{"10:00 A: " + bigBody}, "")
		baseKB.addDay("c1", "2025-06-02", []string{"10:00 A: " + bigBody}, "")
		kb := &growingScanKB{
			inner: baseKB,
			smallDays: map[string]KBDay{
				"c1|2025-06-01": {Day: "2025-06-01", Messages: []KBMessage{{N: 1, Text: "10:00 A: short scan snapshot day one message"}}},
				"c1|2025-06-02": {Day: "2025-06-02", Messages: []KBMessage{{N: 1, Text: "10:00 A: short scan snapshot day two message"}}},
			},
			reads: map[string]int{},
		}
		q := hs.TypedQueue()
		for _, it := range []QueueItem{
			{Chat: "c1", Day: "2025-06-01", Fingerprint: "fp-big-1", Era: EraHistory, Kind: QueueKindEnqueued},
			{Chat: "c1", Day: "2025-06-02", Fingerprint: "fp-big-2", Era: EraHistory, Kind: QueueKindEnqueued},
		} {
			if _, err := q.EnqueueIfNew(it); err != nil {
				t.Fatal(err)
			}
		}

		var calls atomic.Int32
		var maxCallLines atomic.Int32
		caller := funcCaller(func(_ context.Context, req ContractRequest) (string, error) {
			calls.Add(1)
			var in schema.DailyInput
			if err := json.Unmarshal([]byte(req.UserJSON), &in); err != nil {
				return "", err
			}
			n := int32(len(in.Lines))
			for {
				cur := maxCallLines.Load()
				if n <= cur || maxCallLines.CompareAndSwap(cur, n) {
					break
				}
			}
			return `{"observations":[],"facts":[]}`, nil
		})

		cfg := DefaultExecConfig()
		cfg.Mode = ModeShadow
		cfg.Now = fixedClock()
		cfg.Model = caller
		cfg.MaxUnitsPerRun = 10
		cfg.MemorySample = func() int64 { return 10 }
		cfg.Sleep = func(context.Context, time.Duration) error { return nil }

		rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
		if err != nil {
			t.Fatalf("RunExecute: %v", err)
		}
		if calls.Load() != 2 {
			t.Fatalf("H08 violation: model calls = %d, want 2 (re-packed after fresh read exceeded 8K budget)", calls.Load())
		}
		if maxCallLines.Load() != 1 {
			t.Fatalf("H08 violation: expected each re-packed call to carry 1 day (1 line), got max %d lines", maxCallLines.Load())
		}
		if rep.Shadow != 2 || rep.DoneMarked != 2 {
			t.Fatalf("shadow/done = %d/%d, want 2/2", rep.Shadow, rep.DoneMarked)
		}
	})

	t.Run("fails_closed_on_canonical_sha256_fingerprint_drift", func(t *testing.T) {
		hs, err := Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		origMsgs := []KBMessage{{N: 1, Text: "10:00 A: original message content for fp check"}}
		origFP := FingerprintDay("c1", "2025-06-05", CanonicalDayLines(origMsgs), time.Time{}).Fingerprint
		// Mutate message on disk after scan/enqueue!
		kb := newFakeKB()
		kb.addDay("c1", "2025-06-05", []string{"10:00 A: mutated message content on disk"}, "")
		q := hs.TypedQueue()
		if _, err := q.EnqueueIfNew(QueueItem{Chat: "c1", Day: "2025-06-05", Fingerprint: origFP, Era: EraHistory, Kind: QueueKindEnqueued}); err != nil {
			t.Fatal(err)
		}

		var calls atomic.Int32
		caller := funcCaller(func(_ context.Context, _ ContractRequest) (string, error) {
			calls.Add(1)
			return `{"observations":[],"facts":[]}`, nil
		})

		cfg := DefaultExecConfig()
		cfg.Mode = ModeShadow
		cfg.Now = fixedClock()
		cfg.Model = caller
		cfg.MaxUnitsPerRun = 10
		cfg.MemorySample = func() int64 { return 10 }
		cfg.Sleep = func(context.Context, time.Duration) error { return nil }

		rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
		if err != nil {
			t.Fatalf("RunExecute: %v", err)
		}
		if calls.Load() != 0 {
			t.Fatalf("H08 violation: model calls = %d, want 0 on fingerprint drift", calls.Load())
		}
		if rep.Acked != 0 || len(rep.Outcomes) != 1 || rep.Outcomes[0].Status != "error" || !strings.Contains(rep.Outcomes[0].Error, "fingerprint mismatch") {
			t.Fatalf("H08 violation: expected fingerprint mismatch error without Ack, got rep=%+v", rep)
		}
	})
}

func TestH09_RateLimitDoesNotBisectAndMidBisectCancelStops(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "rate_limited_429", err: model.ErrRateLimited},
		{name: "paused", err: model.ErrPaused},
		{name: "unavailable", err: model.ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hs, err := Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			kb := newFakeKB()
			q := hs.TypedQueue()
			for i := 1; i <= 4; i++ {
				day := fmt.Sprintf("2025-07-%02d", i)
				kb.addDay("c1", day, []string{"10:00 A: day content long enough to pass admission " + day}, "")
				if _, err := q.EnqueueIfNew(QueueItem{Chat: "c1", Day: day, Fingerprint: "fp-" + day, Era: EraHistory, Kind: QueueKindEnqueued}); err != nil {
					t.Fatal(err)
				}
			}

			var calls atomic.Int32
			caller := funcCaller(func(_ context.Context, _ ContractRequest) (string, error) {
				calls.Add(1)
				return "", tc.err
			})

			cfg := DefaultExecConfig()
			cfg.Mode = ModeShadow
			cfg.Now = fixedClock()
			cfg.Model = caller
			cfg.MaxUnitsPerRun = 10
			cfg.MemorySample = func() int64 { return 10 }
			cfg.Sleep = func(context.Context, time.Duration) error { return nil }

			rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
			if err != nil {
				t.Fatalf("RunExecute: %v", err)
			}
			if calls.Load() != 1 {
				t.Fatalf("H09 violation (%s): model calls = %d, want 1 (must NOT bisect on transient/rate-limit error)", tc.name, calls.Load())
			}
			if rep.Acked != 0 {
				t.Fatalf("H09 violation (%s): Acked = %d, want 0", tc.name, rep.Acked)
			}
			pending, err := q.Pending()
			if err != nil {
				t.Fatal(err)
			}
			if len(pending) != 4 {
				t.Fatalf("H09 violation (%s): pending len = %d, want 4", tc.name, len(pending))
			}
		})
	}

	t.Run("mid_bisect_cancel_stops_right_subtree", func(t *testing.T) {
		hs, err := Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		kb := newFakeKB()
		q := hs.TypedQueue()
		for i := 1; i <= 4; i++ {
			day := fmt.Sprintf("2025-08-%02d", i)
			kb.addDay("c1", day, []string{"10:00 A: day content long enough to pass admission " + day}, "")
			if _, err := q.EnqueueIfNew(QueueItem{Chat: "c1", Day: day, Fingerprint: "fp-" + day, Era: EraHistory, Kind: QueueKindEnqueued}); err != nil {
				t.Fatal(err)
			}
		}

		ctx, cancel := context.WithCancel(context.Background())
		var calls atomic.Int32
		caller := funcCaller(func(_ context.Context, _ ContractRequest) (string, error) {
			n := calls.Add(1)
			if n == 1 {
				// Bisectable content error on 4-day pack -> splits into left [1..2] and right [3..4].
				return "", errors.New("truncated composite response")
			}
			// On left subtree call, cancel ctx so right subtree MUST NOT run!
			cancel()
			return "", context.Canceled
		})

		cfg := DefaultExecConfig()
		cfg.Mode = ModeShadow
		cfg.Now = fixedClock()
		cfg.Model = caller
		cfg.MaxUnitsPerRun = 10
		cfg.MemorySample = func() int64 { return 10 }
		cfg.Sleep = func(context.Context, time.Duration) error { return nil }

		rep, err := RunExecute(ctx, ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("RunExecute: %v", err)
		}
		if calls.Load() != 2 {
			t.Fatalf("H09 violation: model calls = %d, want 2 (1 composite + 1 canceled left subtree; right subtree must not execute)", calls.Load())
		}
		if rep.Acked != 0 {
			t.Fatalf("H09 violation: Acked = %d, want 0", rep.Acked)
		}
		// H14: even when bisect stops early on cancellation, parent + left calls reconcile!
		outcomeCalls := 0
		for _, oc := range rep.Outcomes {
			outcomeCalls += oc.ModelCalls
		}
		if outcomeCalls != rep.ModelCalls || rep.ModelCalls != 2 {
			t.Fatalf("H14 violation: mid-bisect cancel sum(outcome.ModelCalls)=%d rep.ModelCalls=%d, want 2/2", outcomeCalls, rep.ModelCalls)
		}
	})
}

func TestH13_DuplicateDayMultipleFingerprintsNeverPackTogether(t *testing.T) {
	// 1. Unit check on buildChatDayPacks: same chat & same Day with two fingerprints
	//    must split into 2 distinct packs so dayIdxByDay[day] never collides.
	cands := []packCandidate{
		{
			Ranked: RankedQueueItem{Item: QueueItem{Chat: "dup-chat", Day: "2025-09-01", Fingerprint: "fp-a", Era: EraHistory}},
			Day:    KBDay{Day: "2025-09-01", Messages: []KBMessage{{N: 1, Text: "09:00 A: first fingerprint version of day"}}},
			Tokens: 20,
		},
		{
			Ranked: RankedQueueItem{Item: QueueItem{Chat: "dup-chat", Day: "2025-09-01", Fingerprint: "fp-b", Era: EraHistory}},
			Day:    KBDay{Day: "2025-09-01", Messages: []KBMessage{{N: 1, Text: "09:00 A: second fingerprint version of day"}}},
			Tokens: 20,
		},
		{
			Ranked: RankedQueueItem{Item: QueueItem{Chat: "dup-chat", Day: "2025-09-02", Fingerprint: "fp-c", Era: EraHistory}},
			Day:    KBDay{Day: "2025-09-02", Messages: []KBMessage{{N: 1, Text: "09:00 A: next distinct calendar day"}}},
			Tokens: 20,
		},
	}
	packs := buildChatDayPacks(cands, DefaultPackMaxBodyTokens, DefaultPackMaxSpanDays)
	if len(packs) != 2 {
		t.Fatalf("H13 violation: expected 2 packs ([fp-a], [fp-b, fp-c]) so duplicate day never collides, got %d", len(packs))
	}
	for pi, pk := range packs {
		seenDay := map[string]bool{}
		for _, d := range pk.Days {
			if seenDay[d.Ranked.Item.Day] {
				t.Fatalf("H13 violation: pack %d contains duplicate day %s", pi, d.Ranked.Item.Day)
			}
			seenDay[d.Ranked.Item.Day] = true
		}
	}

	// 2. End-to-end RunExecute: two queued fingerprints for the same day both run
	//    and write distinct archive keys without overwriting each other.
	hs, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kb := newFakeKB()
	kb.addDay("dup-chat", "2025-09-01", []string{"09:00 A: Same day message long enough for admission."}, "")
	q := hs.TypedQueue()
	for _, fp := range []string{"fp-dup-1", "fp-dup-2"} {
		if _, err := q.EnqueueIfNew(QueueItem{Chat: "dup-chat", Day: "2025-09-01", Fingerprint: fp, Era: EraHistory, Kind: QueueKindEnqueued}); err != nil {
			t.Fatal(err)
		}
	}

	var calls atomic.Int32
	caller := funcCaller(func(_ context.Context, _ ContractRequest) (string, error) {
		calls.Add(1)
		return `{"observations":[],"facts":[]}`, nil
	})
	cfg := DefaultExecConfig()
	cfg.Mode = ModeShadow
	cfg.Now = fixedClock()
	cfg.Model = caller
	cfg.MaxUnitsPerRun = 10
	cfg.MemorySample = func() int64 { return 10 }
	cfg.Sleep = func(context.Context, time.Duration) error { return nil }

	rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
	if err != nil {
		t.Fatalf("RunExecute dup-day: %v", err)
	}
	if calls.Load() != 2 || rep.Shadow != 2 || rep.Archived != 2 || rep.DoneMarked != 2 {
		t.Fatalf("H13 violation: duplicate-day multi-fingerprint execution wrong: calls=%d rep=%+v", calls.Load(), rep)
	}
	arch, err := hs.RawArchive()
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	if err := arch.StreamMonth("2025-09", func(e RawEntry) error {
		keys[e.Key] = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 {
		t.Fatalf("H13 violation: expected 2 distinct archived keys for same-day multi-fingerprint items, got %d (%v)", len(keys), keys)
	}
}

// growingScanKB returns smallDays on the first ReadDay per (chat, day) (scan phase)
// and delegates to inner (large body) on subsequent reads (execution phase).
type growingScanKB struct {
	inner     *fakeKB
	smallDays map[string]KBDay
	mu        sync.Mutex
	reads     map[string]int
}

func (g *growingScanKB) ListChats(ctx context.Context) ([]KBChat, error) {
	return g.inner.ListChats(ctx)
}

func (g *growingScanKB) ReadDay(ctx context.Context, chatID, day string) (KBDay, error) {
	key := chatID + "|" + day
	g.mu.Lock()
	g.reads[key]++
	n := g.reads[key]
	g.mu.Unlock()
	if n == 1 {
		if small, ok := g.smallDays[key]; ok {
			return small, nil
		}
	}
	return g.inner.ReadDay(ctx, chatID, day)
}

func (g *growingScanKB) GetChatMeta(ctx context.Context, chatID string) (KBMeta, error) {
	return g.inner.GetChatMeta(ctx, chatID)
}

func TestP1_4_MultiDayArchiveFailureOnLaterDayDoesNotAckEarlierDay(t *testing.T) {
	hs, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kb := newFakeKB()
	kb.addDay("p14-chat", "2025-10-01", []string{"09:00 " + norm.Me + ": Project Cedar uses Postgres."}, "")
	kb.addDay("p14-chat", "2025-10-02", []string{"10:00 " + norm.Me + ": Project Cedar runs in harbor-west."}, "")
	q := hs.TypedQueue()
	for _, it := range []QueueItem{
		{Chat: "p14-chat", Day: "2025-10-01", Fingerprint: "fp-p14-1", Era: EraHistory, Kind: QueueKindEnqueued},
		{Chat: "p14-chat", Day: "2025-10-02", Fingerprint: "fp-p14-2", Era: EraHistory, Kind: QueueKindEnqueued},
	} {
		if _, err := q.EnqueueIfNew(it); err != nil {
			t.Fatal(err)
		}
	}

	arch, err := hs.RawArchive()
	if err != nil {
		t.Fatal(err)
	}
	var appendCalls atomic.Int32
	arch.writeMemberHook = func(f *os.File, data []byte) error {
		if appendCalls.Add(1) == 2 {
			return errors.New("simulated disk failure archiving Day 2")
		}
		if _, werr := f.Write(data); werr != nil {
			return werr
		}
		return f.Sync()
	}

	sink := &memorySink{}
	// R3-P1-5: return a real non-empty cross-day fact attributed to Day 2 (citing BOTH Day 1 and Day 2)
	// so Day 1 has 0 entries while Day 2 owns the cross-day fact.
	crossDayPipe := &stubDailyPipeline{
		verifyFn: func(req DailyVerifyRequest) (*DailyVerifyResult, error) {
			return &DailyVerifyResult{
				Facts: 1,
				Entries: []*entry.Entry{{
					ID:     "w-cross-day-p14",
					Facet:  entry.World,
					Grain:  entry.Action,
					Text:   "Project Cedar uses Postgres and runs in harbor-west.",
					Status: entry.Candidate,
					Count:  0,
					First:  "2025-10-01",
					Last:   "2025-10-02",
					Evidence: []entry.Evidence{
						{Source: entry.SrcChat, Ref: "chats/p14-chat", Day: "2025-10-01", N: 1, Quote: "Project Cedar uses Postgres.", Era: entry.EraHistory},
						{Source: entry.SrcChat, Ref: "chats/p14-chat", Day: "2025-10-02", N: 1, Quote: "Project Cedar runs in harbor-west.", Era: entry.EraHistory},
					},
				}},
			}, nil
		},
	}
	caller := funcCaller(func(_ context.Context, _ ContractRequest) (string, error) {
		return `{"observations":[],"facts":[{"claim":"Project Cedar uses Postgres and runs in harbor-west.","evidence":[{"n":1,"quote":"Project Cedar uses Postgres."},{"n":2,"quote":"Project Cedar runs in harbor-west."}]}]}`, nil
	})
	cfg := DefaultExecConfig()
	cfg.Mode = ModePilot
	cfg.Now = fixedClock()
	cfg.Model = caller
	cfg.DailyPipeline = crossDayPipe
	cfg.Sink = sink
	cfg.MaxUnitsPerRun = 10
	cfg.MemorySample = func() int64 { return 10 }

	rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
	if err != nil {
		t.Fatalf("RunExecute: %v", err)
	}
	if rep.Acked != 0 {
		t.Fatalf("P1-4 violation: Day 1 was prematurely Acked (%d) despite Day 2 archive failure", rep.Acked)
	}
	pending, err := q.Pending()
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 2 {
		t.Fatalf("P1-4 violation: pending len = %d, want 2 (both days must retry together)", len(pending))
	}
	outcomeCalls := 0
	for _, oc := range rep.Outcomes {
		outcomeCalls += oc.ModelCalls
	}
	if outcomeCalls != rep.ModelCalls || rep.ModelCalls != 1 {
		t.Fatalf("P1-4/H14 violation: sum(outcome.ModelCalls)=%d rep.ModelCalls=%d, want 1/1", outcomeCalls, rep.ModelCalls)
	}

	// Retry round after transient disk error clears: BOTH days pack again and commit the cross-day fact!
	arch.writeMemberHook = nil
	rep2, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
	if err != nil {
		t.Fatalf("RunExecute retry: %v", err)
	}
	if rep2.Acked != 2 || rep2.EntriesProduced != 1 {
		t.Fatalf("P1-4 retry failed to recover cross-day fact: %+v", rep2)
	}
}

func TestP1_5_CommitLoopChecksStopOnDayZeroAndGlobalYield(t *testing.T) {
	hs, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kb := newFakeKB()
	kb.addDay("p15-chat", "2025-10-10", []string{"09:00 " + norm.Me + ": Day one content long enough for admission."}, "")
	kb.addDay("p15-chat", "2025-10-11", []string{"10:00 " + norm.Me + ": Day two content long enough for admission."}, "")
	q := hs.TypedQueue()
	for _, it := range []QueueItem{
		{Chat: "p15-chat", Day: "2025-10-10", Fingerprint: "fp-p15-1", Era: EraHistory, Kind: QueueKindEnqueued},
		{Chat: "p15-chat", Day: "2025-10-11", Fingerprint: "fp-p15-2", Era: EraHistory, Kind: QueueKindEnqueued},
	} {
		if _, err := q.EnqueueIfNew(it); err != nil {
			t.Fatal(err)
		}
	}

	// R4-P1-4: trigger memory spike STRICTLY AFTER Phase A2 finishes writing BOTH
	// multi-day done records (done.Count() == 2) so we specifically exercise the
	// Phase B Day-0 stop check rather than stopping before Phase A2!
	arch, err := hs.RawArchive()
	if err != nil {
		t.Fatal(err)
	}
	var appendCalls atomic.Int32
	arch.writeMemberHook = func(f *os.File, data []byte) error {
		if _, werr := f.Write(data); werr != nil {
			return werr
		}
		if serr := f.Sync(); serr != nil {
			return serr
		}
		appendCalls.Add(1)
		return nil
	}

	caller := funcCaller(func(_ context.Context, _ ContractRequest) (string, error) {
		return `{"observations":[],"facts":[]}`, nil
	})
	sink := &memorySink{}
	cfg := DefaultExecConfig()
	cfg.Mode = ModePilot
	cfg.Now = fixedClock()
	cfg.Model = caller
	cfg.Sink = sink
	cfg.MaxUnitsPerRun = 10
	cfg.MemoryYieldMiB = 200
	cfg.MemorySample = func() int64 {
		// Only spike memory once Phase A2 has persisted BOTH done markers!
		if cnt, cerr := hs.ExtractDone().Count(); cerr == nil && cnt >= 2 {
			return 350
		}
		return 50
	}

	rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
	if err != nil {
		t.Fatalf("RunExecute: %v", err)
	}
	if appendCalls.Load() != 2 {
		t.Fatalf("R4-P1-4 setup check: expected Phase A to archive both days (2 writes), got %d", appendCalls.Load())
	}
	if doneCnt, derr := hs.ExtractDone().Count(); derr != nil || doneCnt != 2 {
		t.Fatalf("R4-P1-4 setup check: expected Phase A2 to persist both done markers (2), got cnt=%d err=%v", doneCnt, derr)
	}
	if !rep.Yielded || rep.Acked != 0 {
		t.Fatalf("P1-5 violation: expected memory yield BEFORE committing Day 0 in Phase B (Yielded=%v Acked=%d rep=%+v)", rep.Yielded, rep.Acked, rep)
	}
	if len(sink.commits) != 0 {
		t.Fatalf("P1-5 violation: Day 0 committed to sink despite memory spike before Phase B")
	}
	pending, err := q.Pending()
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 2 {
		t.Fatalf("P1-5 violation: pending len = %d, want 2", len(pending))
	}
	outcomeCalls := 0
	for _, oc := range rep.Outcomes {
		outcomeCalls += oc.ModelCalls
	}
	if outcomeCalls != rep.ModelCalls || rep.ModelCalls != 1 {
		t.Fatalf("P1-5/H14 violation: sum(outcome.ModelCalls)=%d rep.ModelCalls=%d, want 1/1", outcomeCalls, rep.ModelCalls)
	}
}

func TestP1_6_RawArchiveMaxSizeGuardTruncateRollbackAndTailRepair(t *testing.T) {
	arch, err := NewMonthlyRawArchive(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	// 1. Oversized record (> 16 MiB maxLogLine) is rejected before touching disk.
	oversized := RawEntry{
		Key:  "k-oversized",
		Chat: "c-big",
		Day:  "2025-11-01",
		Text: strings.Repeat("x", maxLogLine+1024),
	}
	if err := arch.Append("2025-11", oversized); err == nil {
		t.Fatalf("P1-6 violation: expected Append to reject record > 16 MiB")
	}

	// 2. Append valid record 1, then inject partial write + error on record 2 ->
	//    Append truncates back to pre-append size and StreamMonth stays clean!
	good1 := RawEntry{Key: "k-good-1", Chat: "c1", Day: "2025-11-01", Text: `{"observations":[],"facts":[]}`}
	if err := arch.Append("2025-11", good1); err != nil {
		t.Fatalf("Append good1: %v", err)
	}
	arch.writeMemberHook = func(f *os.File, data []byte) error {
		// Write half a gzip member and then fail!
		_, _ = f.Write(data[:len(data)/2])
		return errors.New("simulated mid-write EIO")
	}
	bad2 := RawEntry{Key: "k-bad-2", Chat: "c1", Day: "2025-11-02", Text: `{"observations":[],"facts":[]}`}
	if err := arch.Append("2025-11", bad2); err == nil {
		t.Fatalf("expected Append error from writeMemberHook")
	}
	arch.writeMemberHook = nil

	var got []RawEntry
	if err := arch.StreamMonth("2025-11", func(e RawEntry) error {
		got = append(got, e)
		return nil
	}); err != nil {
		t.Fatalf("P1-6 violation: StreamMonth failed after rolled-back write: %v", err)
	}
	if len(got) != 1 || got[0].Key != "k-good-1" {
		t.Fatalf("P1-6 violation: expected [k-good-1] after rollback, got %+v", got)
	}

	// 3. Simulate a hard power-loss torn tail appended directly to the .jsonl.gz file ->
	//    RepairCorruptTail truncates the torn tail and recovers good1 cleanly!
	p := filepath.Join(arch.Dir(), "2025-11.jsonl.gz")
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write([]byte{0x1f, 0x8b, 0x08, 0x00, 0xde, 0xad, 0xbe, 0xef})
	_ = f.Close()

	repaired, err := arch.RepairCorruptTail("2025-11")
	if err != nil || !repaired {
		t.Fatalf("P1-6 violation: RepairCorruptTail = (%v, %v), want (true, nil)", repaired, err)
	}
	got = nil
	if err := arch.StreamMonth("2025-11", func(e RawEntry) error {
		got = append(got, e)
		return nil
	}); err != nil {
		t.Fatalf("P1-6 violation: StreamMonth failed after RepairCorruptTail: %v", err)
	}
	if len(got) != 1 || got[0].Key != "k-good-1" {
		t.Fatalf("P1-6 violation: expected [k-good-1] after tail repair, got %+v", got)
	}

	// 4. R3-P1-4: Mid-archive corruption (Valid A -> Corrupt B -> Valid C) MUST
	//    refuse destructive truncation so Valid C is NEVER silently deleted!
	archMid, err := NewMonthlyRawArchive(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := archMid.Append("2025-12", RawEntry{Key: "k-valid-A", Chat: "c1", Day: "2025-12-01", Text: `{"observations":[],"facts":[]}`}); err != nil {
		t.Fatal(err)
	}
	midPath := filepath.Join(archMid.Dir(), "2025-12.jsonl.gz")
	// Inject corrupt bytes B in the middle.
	mf, err := os.OpenFile(midPath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = mf.Write([]byte{0x1f, 0x8b, 0x08, 0x00, 0xba, 0xad, 0xf0, 0x0d})
	_ = mf.Close()
	// Append valid member C AFTER corrupt B.
	if err := archMid.Append("2025-12", RawEntry{Key: "k-valid-C", Chat: "c1", Day: "2025-12-03", Text: `{"observations":[],"facts":[]}`}); err != nil {
		t.Fatal(err)
	}
	beforeSize, err := os.Stat(midPath)
	if err != nil {
		t.Fatal(err)
	}
	repairedMid, midErr := archMid.RepairCorruptTail("2025-12")
	if midErr == nil || repairedMid {
		t.Fatalf("R3-P1-4 violation: expected RepairCorruptTail to refuse mid-archive truncation (repaired=%v err=%v)", repairedMid, midErr)
	}
	afterSize, err := os.Stat(midPath)
	if err != nil {
		t.Fatal(err)
	}
	if afterSize.Size() != beforeSize.Size() {
		t.Fatalf("R3-P1-4 violation: mid-archive file size changed from %d to %d despite refusal", beforeSize.Size(), afterSize.Size())
	}
	// R4-P1-3: once mid-archive corruption is detected in a month, Append MUST
	// refuse to write new records into that unreadable stream!
	if aerr := archMid.Append("2025-12", RawEntry{Key: "k-after-corrupt", Chat: "c1", Day: "2025-12-04", Text: `{"observations":[],"facts":[]}`}); aerr == nil {
		t.Fatalf("R4-P1-3 violation: expected Append to refuse writing to mid-archive corrupt month 2025-12")
	}
	afterRefusedAppend, err := os.Stat(midPath)
	if err != nil {
		t.Fatal(err)
	}
	if afterRefusedAppend.Size() != beforeSize.Size() {
		t.Fatalf("R4-P1-3 violation: corrupt month file grew from %d to %d despite refused Append", beforeSize.Size(), afterRefusedAppend.Size())
	}

	// 5. R4-P0-3: A structurally intact gzip member (> 16 MiB decompressed OR
	//    malformed/incompatible JSON inside a valid gzip CRC32/ISIZE member)
	//    MUST NEVER be truncated by RepairCorruptTail!
	writeRawGzipMember := func(path string, payload []byte) {
		t.Helper()
		var gzBuf bytes.Buffer
		gz := gzip.NewWriter(&gzBuf)
		if _, werr := gz.Write(payload); werr != nil {
			t.Fatal(werr)
		}
		if cerr := gz.Close(); cerr != nil {
			t.Fatal(cerr)
		}
		if werr := os.WriteFile(path, gzBuf.Bytes(), 0o600); werr != nil {
			t.Fatal(werr)
		}
	}

	archIntact, err := NewMonthlyRawArchive(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// 5a: Valid gzip member > 16 MiB (single member in file; must NOT truncate to 0!).
	bigPayload := append([]byte(`{"key":"k-legacy-big","day":"2025-07-01","text":"`), bytes.Repeat([]byte("a"), maxLogLine+2048)...)
	bigPayload = append(bigPayload, []byte("\"}\n")...)
	bigPath := filepath.Join(archIntact.Dir(), "2025-07.jsonl.gz")
	writeRawGzipMember(bigPath, bigPayload)
	bigBefore, err := os.Stat(bigPath)
	if err != nil {
		t.Fatal(err)
	}
	repairedBig, errBig := archIntact.RepairCorruptTail("2025-07")
	if errBig == nil || !errors.Is(errBig, ErrLogLineTooLong) || repairedBig {
		t.Fatalf("R4-P0-3 violation: >16 MiB intact gzip member should return ErrLogLineTooLong without truncation; got repaired=%v err=%v", repairedBig, errBig)
	}
	bigAfter, err := os.Stat(bigPath)
	if err != nil {
		t.Fatal(err)
	}
	if bigAfter.Size() != bigBefore.Size() || bigAfter.Size() == 0 {
		t.Fatalf("R4-P0-3 violation: >16 MiB intact gzip member was truncated (%d -> %d)", bigBefore.Size(), bigAfter.Size())
	}
	if aerr := archIntact.Append("2025-07", good1); aerr == nil {
		t.Fatalf("R4-P1-3 violation: expected Append to refuse writing to intact-oversized unreadable month 2025-07")
	}

	// 5b: Valid gzip member with malformed JSON (must NOT be truncated!).
	badJSONPath := filepath.Join(archIntact.Dir(), "2025-06.jsonl.gz")
	writeRawGzipMember(badJSONPath, []byte("{corrupt-json-schema-incompatible\n"))
	badJSONBefore, err := os.Stat(badJSONPath)
	if err != nil {
		t.Fatal(err)
	}
	repairedJSON, errJSON := archIntact.RepairCorruptTail("2025-06")
	if errJSON == nil || repairedJSON {
		t.Fatalf("R4-P0-3 violation: intact gzip member with bad JSON should error without truncation; got repaired=%v err=%v", repairedJSON, errJSON)
	}
	badJSONAfter, err := os.Stat(badJSONPath)
	if err != nil {
		t.Fatal(err)
	}
	if badJSONAfter.Size() != badJSONBefore.Size() || badJSONAfter.Size() == 0 {
		t.Fatalf("R4-P0-3 violation: intact gzip member with bad JSON was truncated (%d -> %d)", badJSONBefore.Size(), badJSONAfter.Size())
	}

	// 5c: Streaming RepairCorruptTailContext respects context cancellation.
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if repC, cerr := archIntact.RepairCorruptTailContext(cancelCtx, "2025-07"); !errors.Is(cerr, context.Canceled) || repC {
		t.Fatalf("R4-P1-3 violation: expected context.Canceled on cancelled ctx, got (%v, %v)", repC, cerr)
	}

	// 6. R4-P1-3: RunExecute must NOT scan unrelated historical months when idle
	//    or running a different month; it repairs ONLY target months actually
	//    referenced by planned queue items (after memory/yield guards).
	hsRec, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	archRec, err := hsRec.RawArchive()
	if err != nil {
		t.Fatal(err)
	}
	if err := archRec.Append("2025-11", good1); err != nil {
		t.Fatal(err)
	}
	rp := filepath.Join(archRec.Dir(), "2025-11.jsonl.gz")
	rf, err := os.OpenFile(rp, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = rf.Write([]byte{0x1f, 0x8b, 0x08, 0x00, 0xde, 0xad})
	_ = rf.Close()
	tornSize, err := os.Stat(rp)
	if err != nil {
		t.Fatal(err)
	}

	// 6a: Idle round (empty queue) must NOT touch unrelated 2025-11 archive!
	cfgRec := DefaultExecConfig()
	cfgRec.Mode = ModeShadow
	cfgRec.Now = fixedClock()
	cfgRec.MemorySample = func() int64 { return 10 }
	if _, err := RunExecute(context.Background(), ExecDeps{Store: hsRec, KB: newFakeKB(), Queue: hsRec.TypedQueue(), Config: cfgRec}); err != nil {
		t.Fatalf("idle RunExecute: %v", err)
	}
	afterIdle, err := os.Stat(rp)
	if err != nil {
		t.Fatal(err)
	}
	if afterIdle.Size() != tornSize.Size() {
		t.Fatalf("R4-P1-3 violation: idle RunExecute scanned and modified unrelated month 2025-11 (%d -> %d)", tornSize.Size(), afterIdle.Size())
	}

	// 6b: Round targeting 2025-11 repairs ONLY 2025-11's proven trailing tear cleanly!
	kbRec := newFakeKB()
	kbRec.addDay("c-rec", "2025-11-05", []string{"10:00 " + norm.Me + ": Target month content long enough for structural admission."}, "")
	if _, err := hsRec.TypedQueue().EnqueueIfNew(QueueItem{
		Chat: "c-rec", Day: "2025-11-05", Fingerprint: "fp-rec-11", Era: EraHistory, Kind: QueueKindEnqueued,
	}); err != nil {
		t.Fatal(err)
	}
	cfgRec.Model = funcCaller(func(_ context.Context, _ ContractRequest) (string, error) {
		return `{"observations":[],"facts":[]}`, nil
	})
	if _, err := RunExecute(context.Background(), ExecDeps{Store: hsRec, KB: kbRec, Queue: hsRec.TypedQueue(), Config: cfgRec}); err != nil {
		t.Fatalf("target-month RunExecute tail recovery: %v", err)
	}
	var recovered []RawEntry
	if err := archRec.StreamMonth("2025-11", func(e RawEntry) error {
		recovered = append(recovered, e)
		return nil
	}); err != nil {
		t.Fatalf("R4-P1-3 violation: StreamMonth failed after target-month RunExecute repair: %v", err)
	}
	if len(recovered) < 1 || recovered[0].Key != "k-good-1" {
		t.Fatalf("R4-P1-3 violation: expected k-good-1 preserved after target-month repair, got %+v", recovered)
	}
}

func TestR4_P0_2_AppendBatchAtomicRollbackAndSlotsCount(t *testing.T) {
	// 1. Atomic AppendBatch rollback on partial write/sync failure leaves 0 partial lines.
	hs, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	doneStore := hs.ExtractDone()
	doneStore.log.writeBatchHook = func(f *os.File, payload []byte) error {
		// Write ONLY the first line of the 2-line batch and then fail!
		nl := bytes.IndexByte(payload, '\n')
		if nl > 0 {
			_, _ = f.Write(payload[:nl+1])
		}
		return errors.New("simulated EIO after line 1 of batch")
	}
	err = doneStore.AppendBatch([]ExtractDoneRecord{
		{Key: "k-batch-1", Chat: "c1", Day: "2025-10-01", Fingerprint: "fp1"},
		{Key: "k-batch-2", Chat: "c1", Day: "2025-10-02", Fingerprint: "fp2"},
	})
	if err == nil {
		t.Fatalf("expected AppendBatch error from writeBatchHook")
	}
	doneStore.log.writeBatchHook = nil
	if cnt, cerr := doneStore.Count(); cerr != nil || cnt != 0 {
		t.Fatalf("R4-P0-2 violation: failed AppendBatch left %d done records (err=%v), want 0", cnt, cerr)
	}
	if fi, serr := os.Stat(doneStore.log.Path()); serr == nil && fi.Size() != 0 {
		t.Fatalf("R4-P0-2 violation: failed AppendBatch left %d bytes on disk, want 0 after Truncate rollback", fi.Size())
	}

	// 2. R4-P2-1 & R5-P1-3: Multi-day fresh pack in ModePilot where Day 1 and
	//    Day 2 update the SAME single-value slot (self|edu.highest). Day 2 MUST
	//    settle against the live popIdx containing Day 1's committed entry (seeing
	//    both records and classifying Current + Historical), and persisted
	//    ExtractDoneRecord.Slots MUST match outcome.Slots > 0!
	hs2, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kb := newFakeKB()
	kb.addDay("slots-chat", "2025-10-01", []string{"09:00 " + norm.Me + ": I completed my bachelor degree at Harbor College in 2018."}, "")
	kb.addDay("slots-chat", "2025-10-02", []string{"10:00 " + norm.Me + ": I completed my master degree in computer science at Harbor University in 2022."}, "")
	q := hs2.TypedQueue()
	for _, it := range []QueueItem{
		{Chat: "slots-chat", Day: "2025-10-01", Fingerprint: "fp-slot-1", Era: EraHistory, Kind: QueueKindEnqueued},
		{Chat: "slots-chat", Day: "2025-10-02", Fingerprint: "fp-slot-2", Era: EraHistory, Kind: QueueKindEnqueued},
	} {
		if _, err := q.EnqueueIfNew(it); err != nil {
			t.Fatal(err)
		}
	}
	caller := funcCaller(func(_ context.Context, _ ContractRequest) (string, error) {
		return `{
			"observations": [
				{
					"facet":"persona","type":"edu.highest",
					"text":"My highest education is a bachelor degree at Harbor College graduated in 2018.",
					"domain":"life","kind":"state","vt":{"f":"2018","p":"year","b":"event"},"ctx":"real",
					"impact":{"moment":"kb_lookup","action":"answer education history","object":"education"},
					"evidence":[{"n":1,"quote":"I completed my bachelor degree at Harbor College in 2018.","speaker":"Me"}]
				},
				{
					"facet":"persona","type":"edu.highest",
					"text":"My highest education is a master degree in computer science at Harbor University graduated in 2022.",
					"domain":"life","kind":"state","vt":{"f":"2022","p":"year","b":"event"},"ctx":"real",
					"impact":{"moment":"kb_lookup","action":"answer education history","object":"education"},
					"evidence":[{"n":2,"quote":"I completed my master degree in computer science at Harbor University in 2022.","speaker":"Me"}]
				}
			],
			"facts": []
		}`, nil
	})
	sink := &memorySink{}
	cfg := DefaultExecConfig()
	cfg.Mode = ModePilot
	cfg.Now = fixedClock()
	cfg.Model = caller
	cfg.Sink = sink
	cfg.Population = &fakePopulation{}
	cfg.MaxUnitsPerRun = 10
	cfg.MemorySample = func() int64 { return 10 }

	rep, err := RunExecute(context.Background(), ExecDeps{Store: hs2, KB: kb, Queue: q, Config: cfg})
	if err != nil {
		t.Fatalf("RunExecute slots check: %v", err)
	}
	if len(rep.Outcomes) != 2 || len(sink.commits) != 2 {
		t.Fatalf("expected 2 outcomes and 2 commits, got outcomes=%d commits=%d", len(rep.Outcomes), len(sink.commits))
	}
	// Verify sequential same-slot visibility under commitMu (R5-P1-3):
	// Day 1 settles with 1 record; Day 2 MUST see Day 1's committed record in popIdx (2 records total)
	// and classify both Current (2022 master) and Historical (2018 bachelor)!
	if len(sink.commits[0].SlotResults) != 1 || len(sink.commits[0].SlotResults[0].Records) != 1 {
		t.Fatalf("R5-P1-3 violation: Day 1 slot records = %+v, want 1 record", sink.commits[0].SlotResults)
	}
	if len(sink.commits[1].SlotResults) != 1 || len(sink.commits[1].SlotResults[0].Records) != 2 {
		t.Fatalf("R5-P1-3 violation: Day 2 failed to see Day 1 committed same-slot record in popIdx! SlotResults=%+v", sink.commits[1].SlotResults)
	}
	day2Dec := sink.commits[1].SlotResults[0].Decision
	if len(day2Dec.Current) != 1 || len(day2Dec.Disputed) != 1 || len(day2Dec.Historical) != 0 {
		t.Fatalf("R5-P1-3 violation: Day 2 same-slot settlement Current=%d Disputed=%d Historical=%d, want 1/1/0 (dec=%+v)",
			len(day2Dec.Current), len(day2Dec.Disputed), len(day2Dec.Historical), day2Dec)
	}
	if len(day2Dec.Current[0].Sources) == 0 || day2Dec.Current[0].Sources[0].Day != "2025-10-01" {
		t.Fatalf("R5-P1-3 violation: Day 2 Current should preserve Day 1 (2025-10-01) record from live popIdx; got %+v", day2Dec.Current[0])
	}
	if len(day2Dec.Disputed[0].Sources) == 0 || day2Dec.Disputed[0].Sources[0].Day != "2025-10-02" {
		t.Fatalf("R5-P1-3 violation: Day 2 Disputed should reflect Day 2 (2025-10-02) competing against Day 1; got %+v", day2Dec.Disputed[0])
	}
	for _, oc := range rep.Outcomes {
		rec, ok, derr := hs2.ExtractDone().Latest(oc.Chat, oc.Day, oc.Fingerprint)
		if derr != nil || !ok {
			t.Fatalf("missing done record for %s: err=%v", oc.Day, derr)
		}
		if oc.Slots == 0 || rec.Slots != oc.Slots {
			t.Fatalf("R4-P2-1 violation: day %s ExtractDoneRecord.Slots=%d != outcome.Slots=%d (want > 0)", oc.Day, rec.Slots, oc.Slots)
		}
	}
}

func TestR4_P1_1_ArchiveDigestCoversAllRecoveryFields(t *testing.T) {
	base := RawEntry{
		Key:                   "h3/c1/2025-10-02#abc",
		Chat:                  "c1",
		Day:                   "2025-10-02",
		At:                    "2026-12-01T00:00:00Z",
		Step:                  "daily",
		Prompt:                "daily/25",
		Text:                  `{"observations":[],"facts":[]}`,
		Provenance:            &schema.Provenance{System: "S1", Space: "work"},
		LineWho:               map[int]string{1: entry.WhoSelf},
		LineSpeaker:           map[int]string{1: "Me"},
		InputMeta:             []string{"chat:c1"},
		VerifiedQuotes:        []string{"q1"},
		PipelineVersion:       "daily/25@rules/5",
		VerifiedEntries:       []*entry.Entry{{ID: "w-1", Facet: entry.World, Grain: entry.Action, Text: "Original fact."}},
		SourceDays:            []string{"2025-10-01", "2025-10-02"},
		SourceDayFingerprints: map[string]string{"2025-10-01": "fp1", "2025-10-02": "fp2"},
		SourceLineWho:         map[string]string{"2025-10-01#1": entry.WhoSelf},
		NonRealFiltered:       1,
	}
	baseDigest := ArchiveDigest(base)

	// Round-trip via MonthlyRawArchive must preserve the exact digest.
	arch, err := NewMonthlyRawArchive(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := arch.Append("2025-10", base); err != nil {
		t.Fatal(err)
	}
	var decoded RawEntry
	if err := arch.StreamMonth("2025-10", func(e RawEntry) error {
		decoded = e
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := ArchiveDigest(decoded); got != baseDigest {
		t.Fatalf("R4-P1-1 round-trip mismatch: before=%s after=%s", baseDigest, got)
	}

	// Mutating any single persisted recovery/privacy/attribution field MUST change ArchiveDigest.
	mutations := []struct {
		name string
		edit func(r *RawEntry)
	}{
		{"VerifiedEntries", func(r *RawEntry) {
			r.VerifiedEntries = []*entry.Entry{{ID: "w-1", Facet: entry.World, Grain: entry.Action, Text: "Altered fact."}}
		}},
		{"VerifiedQuotes", func(r *RawEntry) { r.VerifiedQuotes = []string{"q2"} }},
		{"LineWho", func(r *RawEntry) { r.LineWho = map[int]string{1: "person:bob"} }},
		{"SourceLineWho", func(r *RawEntry) { r.SourceLineWho = map[string]string{"2025-10-01#1": "person:bob"} }},
		{"InputMeta", func(r *RawEntry) { r.InputMeta = []string{"chat:c1", "meta:secret"} }},
		{"Provenance", func(r *RawEntry) { r.Provenance = &schema.Provenance{System: "S1", Space: "health"} }},
		{"NonRealFiltered", func(r *RawEntry) { r.NonRealFiltered = 2 }},
	}
	for _, tc := range mutations {
		cp := base
		tc.edit(&cp)
		if d := ArchiveDigest(cp); d == baseDigest {
			t.Fatalf("R4-P1-1 violation: mutating %s produced identical ArchiveDigest %s", tc.name, d)
		}
	}
}

func TestR3_P1_3_SingleDayCommitAndArchiveReplayRespectYieldCheck(t *testing.T) {
	t.Run("single_day_yield_triggered_during_model_call_blocks_commit", func(t *testing.T) {
		hs, err := Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		kb := newFakeKB()
		kb.addDay("r3p13-a", "2025-11-15", []string{"09:00 " + norm.Me + ": Single day message long enough for admission."}, "")
		q := hs.TypedQueue()
		if _, err := q.EnqueueIfNew(QueueItem{Chat: "r3p13-a", Day: "2025-11-15", Fingerprint: "fp-r3p13-a", Era: EraHistory, Kind: QueueKindEnqueued}); err != nil {
			t.Fatal(err)
		}

		var dailyStarted atomic.Bool
		caller := funcCaller(func(_ context.Context, _ ContractRequest) (string, error) {
			// Foreground daily task starts DURING the single-day model call!
			dailyStarted.Store(true)
			return `{"observations":[],"facts":[]}`, nil
		})
		sink := &memorySink{}
		cfg := DefaultExecConfig()
		cfg.Mode = ModePilot
		cfg.Now = fixedClock()
		cfg.Model = caller
		cfg.Sink = sink
		cfg.MaxUnitsPerRun = 10
		cfg.MemorySample = func() int64 { return 10 }
		cfg.YieldCheck = func(context.Context) (bool, string) {
			if dailyStarted.Load() {
				return true, "daily_run_active"
			}
			return false, ""
		}

		rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
		if err != nil {
			t.Fatalf("RunExecute: %v", err)
		}
		if !rep.Yielded || rep.Acked != 0 || len(sink.commits) != 0 {
			t.Fatalf("R3-P1-3 violation: single-day commit was not blocked by YieldCheck after model call (Yielded=%v Acked=%d commits=%d rep=%+v)",
				rep.Yielded, rep.Acked, len(sink.commits), rep)
		}
		outcomeCalls := 0
		for _, oc := range rep.Outcomes {
			outcomeCalls += oc.ModelCalls
		}
		if rep.ModelCalls != 1 || outcomeCalls != 1 {
			t.Fatalf("R3-P1-3/H14 violation: ModelCalls=%d sum(outcome.ModelCalls)=%d, want 1/1", rep.ModelCalls, outcomeCalls)
		}
	})

	t.Run("archive_replay_respects_yield_check_before_finalize", func(t *testing.T) {
		hs, err := Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		kb := newFakeKB()
		kb.addDay("r3p13-b", "2025-11-16", []string{"09:00 " + norm.Me + ": Archived single day message for replay yield."}, "")
		q := hs.TypedQueue()
		it := QueueItem{Chat: "r3p13-b", Day: "2025-11-16", Fingerprint: "fp-r3p13-b", Era: EraHistory, Kind: QueueKindEnqueued}
		if _, err := q.EnqueueIfNew(it); err != nil {
			t.Fatal(err)
		}
		// Seed shadow archive + done marker.
		arch, err := hs.RawArchive()
		if err != nil {
			t.Fatal(err)
		}
		ak := ArchiveKeyFor(it.Chat, it.Day, it.Fingerprint)
		re := RawEntry{Key: ak, Chat: it.Chat, Day: it.Day, At: "2026-12-01T00:00:00Z", Text: `{"observations":[],"facts":[]}`}
		if err := arch.Append("2025-11", re); err != nil {
			t.Fatal(err)
		}
		if err := hs.ExtractDone().Append(ExtractDoneRecord{
			Key: QueueKey(it.Chat, it.Day, it.Fingerprint), Chat: it.Chat, Day: it.Day, Fingerprint: it.Fingerprint,
			Mode: "shadow", Month: "2025-11", ArchiveKey: ak, ArchiveDigest: ArchiveDigest(re),
		}); err != nil {
			t.Fatal(err)
		}

		// R5-P1-4: trigger YieldCheck DETERMINISTICALLY only AFTER prepareDay
		// has entered the replay path (2nd ReadDay call: 1st is scan-phase,
		// 2nd is inside prepareDay AFTER processWork's YieldCheck already
		// returned false and right BEFORE prepareDay's replay checkPackStop!).
		// Deleting the checkPackStop before finalizeDay guarantees this test fails.
		var dayReads atomic.Int32
		var enteredReplayPrepare atomic.Bool
		hookKB := &hookedKBReader{
			KBReader: kb,
			onReadDay: func(_ context.Context, chat, day string) (KBDay, error) {
				d, derr := kb.ReadDay(context.Background(), chat, day)
				if dayReads.Add(1) >= 2 {
					enteredReplayPrepare.Store(true)
				}
				return d, derr
			},
		}
		sink := &memorySink{}
		cfg := DefaultExecConfig()
		cfg.Mode = ModePilot
		cfg.Now = fixedClock()
		cfg.Model = &fakeCaller{failIfCalled: true}
		cfg.Sink = sink
		cfg.PrivacyKeywords = []string{"nonmatching-trigger-privacy-read"}
		cfg.MaxUnitsPerRun = 10
		cfg.MemorySample = func() int64 { return 10 }
		cfg.YieldCheck = func(context.Context) (bool, string) {
			if enteredReplayPrepare.Load() {
				return true, "daily_run_active"
			}
			return false, ""
		}

		rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: hookKB, Queue: q, Config: cfg})
		if err != nil {
			t.Fatalf("RunExecute replay yield: %v", err)
		}
		if !enteredReplayPrepare.Load() {
			t.Fatalf("R5-P1-4 setup error: YieldCheck fired before prepareDay entered replay path (dayReads=%d)", dayReads.Load())
		}
		if !rep.Yielded || rep.Acked != 0 || len(sink.commits) != 0 {
			t.Fatalf("R3-P1-3/R5-P1-4 violation: archive replay bypassed YieldCheck before finalize (Yielded=%v Acked=%d commits=%d rep=%+v)",
				rep.Yielded, rep.Acked, len(sink.commits), rep)
		}
	})
}

type hookedKBReader struct {
	KBReader
	onReadDay func(ctx context.Context, chat, day string) (KBDay, error)
}

func (h *hookedKBReader) ReadDay(ctx context.Context, chat, day string) (KBDay, error) {
	if h.onReadDay != nil {
		return h.onReadDay(ctx, chat, day)
	}
	return h.KBReader.ReadDay(ctx, chat, day)
}

type failingIOAfterN struct {
	data    []byte
	pos     int64
	failAt  int64
	failErr error
}

func (f *failingIOAfterN) Read(p []byte) (int, error) {
	if f.pos >= f.failAt {
		return 0, f.failErr
	}
	rem := f.failAt - f.pos
	if int64(len(p)) > rem {
		p = p[:rem]
	}
	if f.pos+int64(len(p)) > int64(len(f.data)) {
		p = p[:int64(len(f.data))-f.pos]
	}
	n := copy(p, f.data[f.pos:])
	f.pos += int64(n)
	if f.pos >= f.failAt {
		return n, f.failErr
	}
	return n, nil
}

func (f *failingIOAfterN) ReadAt(p []byte, off int64) (int, error) {
	if off >= f.failAt {
		return 0, f.failErr
	}
	if off >= int64(len(f.data)) {
		return 0, io.EOF
	}
	end := off + int64(len(p))
	if end > f.failAt {
		n := copy(p, f.data[off:f.failAt])
		return n, f.failErr
	}
	if end > int64(len(f.data)) {
		n := copy(p, f.data[off:])
		return n, io.EOF
	}
	return copy(p, f.data[off:end]), nil
}

func (f *failingIOAfterN) Close() error { return nil }

func TestR5_P0_2_MultiLineGzipAfterCorruptionAndIOErrorNeverTruncate(t *testing.T) {
	buildGzipMember := func(lines ...RawEntry) []byte {
		t.Helper()
		var raw bytes.Buffer
		enc := json.NewEncoder(&raw)
		enc.SetEscapeHTML(false)
		for _, r := range lines {
			if err := enc.Encode(r); err != nil {
				t.Fatal(err)
			}
		}
		var gzBuf bytes.Buffer
		gz := gzip.NewWriter(&gzBuf)
		if _, err := gz.Write(raw.Bytes()); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		return gzBuf.Bytes()
	}

	t.Run("valid_multiline_gzip_member_passes_cleanly", func(t *testing.T) {
		arch, err := NewMonthlyRawArchive(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(arch.Dir(), "2025-04.jsonl.gz")
		ml := buildGzipMember(
			RawEntry{Key: "k-ml-1", Chat: "c1", Day: "2025-04-01", Text: `{"observations":[],"facts":[]}`},
			RawEntry{Key: "k-ml-2", Chat: "c1", Day: "2025-04-02", Text: `{"observations":[],"facts":[]}`},
		)
		if err := os.WriteFile(p, ml, 0o600); err != nil {
			t.Fatal(err)
		}
		repaired, rerr := arch.RepairCorruptTail("2025-04")
		if rerr != nil || repaired {
			t.Fatalf("R5-P0-2 violation: valid multi-line gzip member returned (%v, %v), want (false, nil)", repaired, rerr)
		}
	})

	t.Run("valid_A_corrupt_B_multiline_valid_C_refuses_truncation", func(t *testing.T) {
		arch, err := NewMonthlyRawArchive(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(arch.Dir(), "2025-05.jsonl.gz")
		memA := buildGzipMember(RawEntry{Key: "k-A", Chat: "c1", Day: "2025-05-01", Text: `{"observations":[],"facts":[]}`})
		corruptB := []byte{0x1f, 0x8b, 0x08, 0x00, 0xba, 0xad, 0xf0, 0x0d}
		// Member C is physically intact and holds TWO JSONL records!
		memC := buildGzipMember(
			RawEntry{Key: "k-C1", Chat: "c1", Day: "2025-05-03", Text: `{"observations":[],"facts":[]}`},
			RawEntry{Key: "k-C2", Chat: "c1", Day: "2025-05-04", Text: `{"observations":[],"facts":[]}`},
		)
		combined := append(append(append([]byte(nil), memA...), corruptB...), memC...)
		if err := os.WriteFile(p, combined, 0o600); err != nil {
			t.Fatal(err)
		}
		repaired, rerr := arch.RepairCorruptTail("2025-05")
		if rerr == nil || repaired {
			t.Fatalf("R5-P0-2 violation: mid-archive corruption before intact multi-line member C should refuse truncation; got (%v, %v)", repaired, rerr)
		}
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Size() != int64(len(combined)) {
			t.Fatalf("R5-P0-2 violation: intact multi-line member C was truncated! size=%d want=%d", fi.Size(), len(combined))
		}
		if aerr := arch.Append("2025-05", RawEntry{Key: "k-after", Chat: "c1", Day: "2025-05-05", Text: `{}`}); aerr == nil {
			t.Fatalf("R5-P0-2/R4-P1-3 violation: Append succeeded into corrupt month 2025-05")
		}
	})

	t.Run("underlying_io_error_preserves_file_untouched", func(t *testing.T) {
		arch, err := NewMonthlyRawArchive(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(arch.Dir(), "2025-06.jsonl.gz")
		memA := buildGzipMember(RawEntry{Key: "k-io-A", Chat: "c1", Day: "2025-06-01", Text: `{"observations":[],"facts":[]}`})
		memB := buildGzipMember(RawEntry{Key: "k-io-B", Chat: "c1", Day: "2025-06-02", Text: `{"observations":[],"facts":[]}`})
		combined := append(append([]byte(nil), memA...), memB...)
		if err := os.WriteFile(p, combined, 0o600); err != nil {
			t.Fatal(err)
		}
		ioErr := errors.New("simulated underlying EIO")
		arch.openForRepairHook = func(string) (repairFile, int64, error) {
			return &failingIOAfterN{
				data:    combined,
				failAt:  int64(len(memA) + 4),
				failErr: ioErr,
			}, int64(len(combined)), nil
		}
		repaired, rerr := arch.RepairCorruptTail("2025-06")
		if !errors.Is(rerr, ioErr) || repaired {
			t.Fatalf("R5-P0-2 violation: expected underlying EIO without truncation, got (%v, %v)", repaired, rerr)
		}
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Size() != int64(len(combined)) {
			t.Fatalf("R5-P0-2 violation: file truncated on underlying I/O error (%d -> %d)", len(combined), fi.Size())
		}
		// Clearing transient I/O hook allows clean verification without permanent poison!
		arch.openForRepairHook = nil
		repaired2, rerr2 := arch.RepairCorruptTail("2025-06")
		if rerr2 != nil || repaired2 {
			t.Fatalf("R5-P0-2 violation: clean retry after transient I/O error failed: (%v, %v)", repaired2, rerr2)
		}
	})
}

func TestR5_P1_1_PrivacyScanRepairsTornTailAndNeverPersistsTransientReadError(t *testing.T) {
	t.Run("torn_tail_repaired_before_privacy_scan_replays_cleanly", func(t *testing.T) {
		hs, err := Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		kb := newFakeKB()
		kb.addDay("r5p11-a", "2025-11-10", []string{"09:00 " + norm.Me + ": Public milestone line for torn tail privacy scan."}, "")
		day, _ := kb.ReadDay(context.Background(), "r5p11-a", "2025-11-10")
		fp := FingerprintDay("r5p11-a", "2025-11-10", CanonicalDayLines(day.Messages), time.Time{}).Fingerprint
		it := QueueItem{Chat: "r5p11-a", Day: "2025-11-10", Fingerprint: fp, Era: EraHistory, Kind: QueueKindEnqueued}
		if _, err := hs.TypedQueue().EnqueueIfNew(it); err != nil {
			t.Fatal(err)
		}
		arch, err := hs.RawArchive()
		if err != nil {
			t.Fatal(err)
		}
		ak := ArchiveKeyFor(it.Chat, it.Day, it.Fingerprint)
		re := RawEntry{
			Key: ak, Chat: it.Chat, Day: it.Day, At: "2026-12-01T00:00:00Z", Step: "daily", Prompt: schema.DailyPrompt,
			Text: `{"observations":[],"facts":[]}`, InputMeta: []string{"chat:r5p11-a"},
			SourceDays: []string{it.Day}, SourceDayFingerprints: map[string]string{it.Day: fp},
		}
		if err := arch.Append("2025-11", re); err != nil {
			t.Fatal(err)
		}
		// Append torn trailing gzip bytes AFTER valid member re!
		p := filepath.Join(arch.Dir(), "2025-11.jsonl.gz")
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.Write([]byte{0x1f, 0x8b, 0x08, 0x00, 0xde, 0xad})
		_ = f.Close()

		if err := hs.ExtractDone().Append(ExtractDoneRecord{
			Key: QueueKey(it.Chat, it.Day, it.Fingerprint), Chat: it.Chat, Day: it.Day, Fingerprint: it.Fingerprint,
			Mode: "shadow", Prompt: schema.DailyPrompt, At: "2026-12-01T00:00:00Z", ExtractAt: "2026-12-01T00:00:00Z",
			Month: "2025-11", ArchiveKey: ak, ArchiveDigest: ArchiveDigest(re),
			PrivacyGuard: PrivacyGuardID([]string{"old-unrelated"}, nil), InputHasContext: true,
			SourceDays: []string{it.Day}, SourceDayFingerprints: map[string]string{it.Day: fp},
		}); err != nil {
			t.Fatal(err)
		}

		sink := &memorySink{}
		cfg := DefaultExecConfig()
		cfg.Mode = ModePilot
		cfg.Now = fixedClock()
		cfg.Model = &fakeCaller{failIfCalled: true}
		cfg.Sink = sink
		cfg.PrivacyKeywords = []string{"nonmatching-policy-word"}
		cfg.MaxUnitsPerRun = 10
		cfg.MemorySample = func() int64 { return 10 }

		rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: hs.TypedQueue(), Config: cfg})
		if err != nil {
			t.Fatalf("RunExecute: %v", err)
		}
		if rep.Replayed != 1 || rep.SkippedUnsafeArchive != 0 || rep.Acked != 1 {
			t.Fatalf("R5-P1-1 violation: torn tail was not repaired before privacy scan; rep=%+v", rep)
		}
		ps := hs.PrivacySkips()
		if err := ps.Load(); err != nil {
			t.Fatal(err)
		}
		if rec, ok := ps.Match(QueueKey(it.Chat, it.Day, it.Fingerprint), PrivacyGuardID(cfg.PrivacyKeywords, nil)); ok {
			t.Fatalf("R5-P1-1 violation: unexpected privacy skip persisted: %+v", rec)
		}
	})

	t.Run("transient_read_error_never_persisted_as_privacy_skip", func(t *testing.T) {
		hs, err := Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		kb := newFakeKB()
		kb.addDay("r5p11-b", "2025-11-01", []string{"09:00 " + norm.Me + ": Day one public milestone message for cross-day source check."}, "")
		kb.addDay("r5p11-b", "2025-11-02", []string{"09:00 " + norm.Me + ": Day two public milestone message for cross-day source check."}, "")
		d1, _ := kb.ReadDay(context.Background(), "r5p11-b", "2025-11-01")
		d2, _ := kb.ReadDay(context.Background(), "r5p11-b", "2025-11-02")
		fp1 := FingerprintDay("r5p11-b", "2025-11-01", CanonicalDayLines(d1.Messages), time.Time{}).Fingerprint
		fp2 := FingerprintDay("r5p11-b", "2025-11-02", CanonicalDayLines(d2.Messages), time.Time{}).Fingerprint
		it := QueueItem{Chat: "r5p11-b", Day: "2025-11-02", Fingerprint: fp2, Era: EraHistory, Kind: QueueKindEnqueued}
		if _, err := hs.TypedQueue().EnqueueIfNew(it); err != nil {
			t.Fatal(err)
		}
		arch, err := hs.RawArchive()
		if err != nil {
			t.Fatal(err)
		}
		ak := ArchiveKeyFor(it.Chat, it.Day, it.Fingerprint)
		re := RawEntry{
			Key: ak, Chat: it.Chat, Day: it.Day, At: "2026-12-01T00:00:00Z", Step: "daily", Prompt: schema.DailyPrompt,
			Text:                  `{"observations":[],"facts":[]}`,
			SourceDays:            []string{"2025-11-01", "2025-11-02"},
			SourceDayFingerprints: map[string]string{"2025-11-01": fp1, "2025-11-02": fp2},
		}
		if err := arch.Append("2025-11", re); err != nil {
			t.Fatal(err)
		}
		if err := hs.ExtractDone().Append(ExtractDoneRecord{
			Key: QueueKey(it.Chat, it.Day, it.Fingerprint), Chat: it.Chat, Day: it.Day, Fingerprint: it.Fingerprint,
			Mode: "shadow", Prompt: schema.DailyPrompt, At: "2026-12-01T00:00:00Z", ExtractAt: "2026-12-01T00:00:00Z",
			Month: "2025-11", ArchiveKey: ak, ArchiveDigest: ArchiveDigest(re),
			PrivacyGuard:          PrivacyGuardID([]string{"old-unrelated"}, nil),
			SourceDays:            []string{"2025-11-01", "2025-11-02"},
			SourceDayFingerprints: map[string]string{"2025-11-01": fp1, "2025-11-02": fp2},
		}); err != nil {
			t.Fatal(err)
		}

		var failDay1 atomic.Bool
		failDay1.Store(true)
		flakyKB := &hookedKBReader{
			KBReader: kb,
			onReadDay: func(ctx context.Context, chat, day string) (KBDay, error) {
				if day == "2025-11-01" && failDay1.Load() {
					return KBDay{}, errors.New("transient filesystem I/O timeout")
				}
				return kb.ReadDay(ctx, chat, day)
			},
		}
		sink := &memorySink{}
		cfg := DefaultExecConfig()
		cfg.Mode = ModePilot
		cfg.Now = fixedClock()
		cfg.Model = &fakeCaller{failIfCalled: true}
		cfg.Sink = sink
		cfg.PrivacyKeywords = []string{"nonmatching-policy-word"}
		cfg.MaxUnitsPerRun = 10
		cfg.MemorySample = func() int64 { return 10 }

		// Round 1: transient error fails closed (0 replayed, 0 committed, error reported)
		// AND writes ZERO persistent privacy-skip.jsonl markers so Round 2 retries!
		rep1, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: flakyKB, Queue: hs.TypedQueue(), Config: cfg})
		if err != nil {
			t.Fatalf("Round 1 RunExecute: %v", err)
		}
		if rep1.Replayed != 0 || rep1.Committed != 0 || len(rep1.Errors) == 0 {
			t.Fatalf("R5-P1-1 violation: transient read error should fail closed with error; rep1=%+v", rep1)
		}
		ps := hs.PrivacySkips()
		if err := ps.Load(); err != nil {
			t.Fatal(err)
		}
		if rec, ok := ps.Match(QueueKey(it.Chat, it.Day, it.Fingerprint), PrivacyGuardID(cfg.PrivacyKeywords, nil)); ok {
			t.Fatalf("R5-P1-1 violation: transient read error was persisted into privacy-skip.jsonl: %+v", rec)
		}

		// Round 2: once transient I/O error clears, Day 2 replays cleanly!
		failDay1.Store(false)
		rep2, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: flakyKB, Queue: hs.TypedQueue(), Config: cfg})
		if err != nil {
			t.Fatalf("Round 2 RunExecute: %v", err)
		}
		if rep2.Replayed != 1 || rep2.Committed != 1 || rep2.Acked != 1 {
			t.Fatalf("R5-P1-1 violation: unit did not recover on clean retry after transient I/O error; rep2=%+v", rep2)
		}
	})
}

func TestP2_1_EarlyChunkStopReconcilesModelCallsAndReplayRestoresNonReal(t *testing.T) {
	t.Run("early_chunk_stop_reconciles_model_calls", func(t *testing.T) {
		hs, err := Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		kb := newFakeKB()
		kb.addDay("p21-chat", "2025-11-10", []string{
			"09:00 " + norm.Me + ": First chunk line long enough for admission.",
			"09:05 " + norm.Me + ": Second chunk line long enough for admission.",
		}, "")
		q := hs.TypedQueue()
		if _, err := q.EnqueueIfNew(QueueItem{Chat: "p21-chat", Day: "2025-11-10", Fingerprint: "fp-p21", Era: EraHistory, Kind: QueueKindEnqueued}); err != nil {
			t.Fatal(err)
		}

		var yieldAfterChunk1 atomic.Bool
		fakePipe := &stubDailyPipeline{
			chunkFn: func(lines []norm.Line) []DailyChunk {
				return []DailyChunk{
					{Part: "1-1", Shown: map[int]bool{1: true}},
					{Part: "2-2", Shown: map[int]bool{2: true}},
				}
			},
			verifyFn: func(req DailyVerifyRequest) (*DailyVerifyResult, error) {
				return &DailyVerifyResult{Observations: 0, Entries: []*entry.Entry{}}, nil
			},
		}
		caller := funcCaller(func(_ context.Context, _ ContractRequest) (string, error) {
			yieldAfterChunk1.Store(true)
			return `{"observations":[],"facts":[]}`, nil
		})
		cfg := DefaultExecConfig()
		cfg.Mode = ModeShadow
		cfg.Now = fixedClock()
		cfg.Model = caller
		cfg.DailyPipeline = fakePipe
		cfg.MaxUnitsPerRun = 10
		cfg.MemorySample = func() int64 { return 10 }
		cfg.YieldCheck = func(context.Context) (bool, string) {
			if yieldAfterChunk1.Load() {
				return true, "daily_run_active"
			}
			return false, ""
		}

		rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
		if err != nil {
			t.Fatalf("RunExecute: %v", err)
		}
		outcomeCalls := 0
		for _, oc := range rep.Outcomes {
			outcomeCalls += oc.ModelCalls
		}
		if rep.ModelCalls != 1 || outcomeCalls != 1 {
			t.Fatalf("P2-1 violation: early chunk stop dropped ModelCalls! rep.ModelCalls=%d sum(outcome.ModelCalls)=%d", rep.ModelCalls, outcomeCalls)
		}
	})

	t.Run("restore_verified_projection_preserves_non_real_filtered", func(t *testing.T) {
		raw := RawEntry{
			Key:             "k-nr",
			Chat:            "c-nr",
			Day:             "2025-11-12",
			Text:            `{"facts":[{"ctx":"hypothetical","claim":"maybe"},{"ctx":"joke","claim":"haha"}],"observations":[{"ctx":"fiction","text":"story"}]}`,
			PipelineVersion: "daily/25@rules/5",
			NonRealFiltered: 3,
		}
		p := restoreVerifiedProjection(QueueItem{Chat: "c-nr", Day: "2025-11-12", Fingerprint: "fp-nr"}, raw, "2026-12-01T00:00:00Z")
		if p.NonRealFiltered != 3 {
			t.Fatalf("P2-1 violation: restoreVerifiedProjection NonRealFiltered = %d, want 3", p.NonRealFiltered)
		}
		// Even when NonRealFiltered field is omitted (0) on an earlier archive, fallback counts raw ctx items.
		rawFallback := raw
		rawFallback.NonRealFiltered = 0
		p2 := restoreVerifiedProjection(QueueItem{Chat: "c-nr", Day: "2025-11-12", Fingerprint: "fp-nr"}, rawFallback, "2026-12-01T00:00:00Z")
		if p2.NonRealFiltered != 3 {
			t.Fatalf("P2-1 violation: fallback NonRealFiltered = %d, want 3", p2.NonRealFiltered)
		}
	})
}
