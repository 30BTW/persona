package history

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
)

func TestPackSameChatDaysRespectsTokenAndSpanCaps(t *testing.T) {
	mkDay := func(chat, day string, body string) packCandidate {
		return packCandidate{
			Ranked: RankedQueueItem{
				Item: QueueItem{Chat: chat, Day: day, Fingerprint: "fp-" + chat + "-" + day, Era: EraHistory},
				Tier: TierUniform,
			},
			Day: KBDay{
				Day:      day,
				Messages: []KBMessage{{N: 1, Text: "09:00 Me: " + body}},
			},
		}
	}

	// 1. Consecutive days of the same chat within 90 days and <=8K tokens pack into 1 batch,
	//    sorted chronologically even when input arrived newest-first.
	small := []packCandidate{
		mkDay("chat-a", "2025-01-20", "Day three message body."),
		mkDay("chat-a", "2025-01-01", "Day one message body."),
		mkDay("chat-a", "2025-01-10", "Day two message body."),
	}
	packs := buildChatDayPacks(small, DefaultPackMaxBodyTokens, DefaultPackMaxSpanDays)
	if len(packs) != 1 {
		t.Fatalf("expected 1 composite pack for 3 small same-chat days within 90d, got %d", len(packs))
	}
	if len(packs[0].Days) != 3 {
		t.Fatalf("pack len = %d, want 3", len(packs[0].Days))
	}
	gotDays := []string{packs[0].Days[0].Ranked.Item.Day, packs[0].Days[1].Ranked.Item.Day, packs[0].Days[2].Ranked.Item.Day}
	if gotDays[0] != "2025-01-01" || gotDays[1] != "2025-01-10" || gotDays[2] != "2025-01-20" {
		t.Fatalf("pack days not chronological: %v", gotDays)
	}

	// 2. Max 90-day span boundary: 90 days fits in one pack; 91 days splits into a second pack.
	spanCands := []packCandidate{
		mkDay("chat-span", "2025-01-01", "Start of span."),
		mkDay("chat-span", "2025-04-01", "Exactly 90 days after start."),
		mkDay("chat-span", "2025-04-02", "91 days after start; starts a new pack."),
	}
	spanPacks := buildChatDayPacks(spanCands, DefaultPackMaxBodyTokens, DefaultPackMaxSpanDays)
	if len(spanPacks) != 2 {
		t.Fatalf("expected 2 packs across 91-day span, got %d", len(spanPacks))
	}
	if len(spanPacks[0].Days) != 2 || len(spanPacks[1].Days) != 1 {
		t.Fatalf("span split = [%d, %d], want [2, 1]", len(spanPacks[0].Days), len(spanPacks[1].Days))
	}

	// 3. ~8K body token cap: two ~5K-token days split into 2 packs; one >8K-token day stays as 1-day special case.
	bigBody5K := strings.Repeat("synthetic token padding word ", 900) // ~4500-5000 tokens
	bigBody10K := strings.Repeat("oversized single day word ", 1900)  // >8000 tokens
	tokCands := []packCandidate{
		mkDay("chat-tok", "2025-02-01", bigBody5K),
		mkDay("chat-tok", "2025-02-02", bigBody5K),
		mkDay("chat-tok", "2025-02-03", bigBody10K),
	}
	tokPacks := buildChatDayPacks(tokCands, DefaultPackMaxBodyTokens, DefaultPackMaxSpanDays)
	if len(tokPacks) != 3 {
		t.Fatalf("expected 3 packs under 8K body token cap, got %d", len(tokPacks))
	}
	for i, pk := range tokPacks {
		if len(pk.Days) != 1 {
			t.Errorf("tokPacks[%d] len = %d, want 1", i, len(pk.Days))
		}
	}

	// 4. Different chats NEVER pack together.
	crossChat := []packCandidate{
		mkDay("chat-x", "2025-03-01", "Chat X day one."),
		mkDay("chat-y", "2025-03-01", "Chat Y day one."),
	}
	crossPacks := buildChatDayPacks(crossChat, DefaultPackMaxBodyTokens, DefaultPackMaxSpanDays)
	if len(crossPacks) != 2 {
		t.Fatalf("different chats must not pack together, got %d packs", len(crossPacks))
	}
}

func TestRunExecuteMultiDayPackArchiveReuseAndCrossMonthReplay(t *testing.T) {
	hs, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kb := newFakeKB()
	q := hs.TypedQueue()

	// Three consecutive days of the SAME chat crossing a month boundary (within 90d, well under 8K tokens).
	days := []struct {
		day  string
		fp   string
		line string
	}{
		{"2025-01-25", "fp-m1", "09:00 " + norm.Me + ": Project Cedar uses Postgres."},
		{"2025-01-30", "fp-m2", "10:00 " + norm.Me + ": Routine check-in with no milestone."},
		{"2025-02-04", "fp-m3", "11:00 " + norm.Me + ": Project Birch migrated to harbor-east."},
	}
	for _, d := range days {
		kb.addDay("pack-chat-1", d.day, []string{d.line}, "")
		it := QueueItem{Chat: "pack-chat-1", Day: d.day, Fingerprint: d.fp, Era: EraHistory, Batch: "pack-test"}
		if _, err := q.EnqueueIfNew(it); err != nil {
			t.Fatal(err)
		}
	}

	var calls atomic.Int32
	var seenInputs []schema.DailyInput
	var mu sync.Mutex
	caller := funcCaller(func(_ context.Context, req ContractRequest) (string, error) {
		calls.Add(1)
		var in schema.DailyInput
		if err := json.Unmarshal([]byte(req.UserJSON), &in); err != nil {
			return "", err
		}
		mu.Lock()
		seenInputs = append(seenInputs, in)
		mu.Unlock()
		// Composite lines: n=1 (2025-01-25 orig 1), n=2 (2025-01-30 orig 1), n=3 (2025-02-04 orig 1).
		return `{
		  "summary": [],
		  "facts": [
		    {
		      "claim": "Project Cedar uses Postgres.",
		      "about": "projects/cedar",
		      "when": "2025-01-25",
		      "kind": "decision",
		      "moment": "kb_lookup",
		      "impact": "report Project Cedar database",
		      "impact_object": "Project Cedar",
		      "domain": "work",
		      "confidence": "high",
		      "evidence": [{"n": 1, "quote": "Project Cedar uses Postgres.", "speaker": "我"}]
		    },
		    {
		      "claim": "Project Birch migrated to harbor-east.",
		      "about": "projects/birch",
		      "when": "2025-02-04",
		      "kind": "status",
		      "moment": "kb_lookup",
		      "impact": "report Project Birch deployment region",
		      "impact_object": "Project Birch",
		      "domain": "work",
		      "confidence": "high",
		      "evidence": [{"n": 3, "quote": "Project Birch migrated to harbor-east.", "speaker": "我"}]
		    }
		  ],
		  "mentions": [],
		  "assertions": [],
		  "observations": []
		}`, nil
	})

	// Round 1: Shadow mode packs all 3 days into ONE model call and writes per-day archives & done markers.
	cfg := DefaultExecConfig()
	cfg.Mode = ModeShadow
	cfg.Now = fixedClock()
	cfg.Model = caller
	cfg.MaxUnitsPerRun = 10
	cfg.MemorySample = func() int64 { return 100 }

	rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
	if err != nil {
		t.Fatalf("shadow RunExecute: %v", err)
	}
	if calls.Load() != 1 || rep.ModelCalls != 1 {
		t.Fatalf("expected 1 packed model call for 3 same-chat days, got caller=%d report=%d", calls.Load(), rep.ModelCalls)
	}
	if rep.Shadow != 3 || rep.DoneMarked != 3 || rep.Archived != 3 {
		t.Fatalf("shadow counts wrong: shadow=%d done=%d archived=%d report=%+v", rep.Shadow, rep.DoneMarked, rep.Archived, rep)
	}
	if len(seenInputs) != 1 || len(seenInputs[0].Lines) != 3 {
		t.Fatalf("expected 1 composite input with 3 lines, got %+v", seenInputs)
	}

	// Round 2: Pilot mode replays all 3 days from their per-day monthly archives with ZERO model calls.
	sink := &memorySink{}
	cfg2 := cfg
	cfg2.Mode = ModePilot
	cfg2.Model = &fakeCaller{failIfCalled: true}
	cfg2.Sink = sink
	rep2, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg2})
	if err != nil {
		t.Fatalf("pilot replay RunExecute: %v", err)
	}
	if rep2.ModelCalls != 0 || rep2.Replayed != 3 || rep2.Processed != 3 || rep2.Acked != 3 {
		t.Fatalf("pilot replay counts wrong: %+v", rep2)
	}

	// Verify per-month ReplayArchiveMonth works on both 2025-01 and 2025-02 with verified citations!
	janRep, err := ReplayArchiveMonth(context.Background(), hs, "2025-01", ReplayOptions{
		AsOf:                     "2026-12-05",
		RequireVerifiedIdentity:  true,
		RequireVerifiedCitations: true,
	})
	if err != nil {
		t.Fatalf("ReplayArchiveMonth 2025-01: %v", err)
	}
	if janRep.Projections != 2 || janRep.Entries != 1 {
		t.Fatalf("2025-01 replay = %+v, want 2 projections / 1 entry", janRep)
	}
	febRep, err := ReplayArchiveMonth(context.Background(), hs, "2025-02", ReplayOptions{
		AsOf:                     "2026-12-05",
		RequireVerifiedIdentity:  true,
		RequireVerifiedCitations: true,
	})
	if err != nil {
		t.Fatalf("ReplayArchiveMonth 2025-02: %v", err)
	}
	if febRep.Projections != 1 || febRep.Entries != 1 {
		t.Fatalf("2025-02 replay = %+v, want 1 projection / 1 entry", febRep)
	}
	if febRep.ProjectionsOut[0].Entries[0].Evidence[0].Day != "2025-02-04" || febRep.ProjectionsOut[0].Entries[0].Evidence[0].N != 1 {
		t.Errorf("2025-02 replayed evidence = %+v, want (2025-02-04, N=1)", febRep.ProjectionsOut[0].Entries[0].Evidence[0])
	}
}

func TestRunExecuteBoundedDateBisectRetryIsolatesRefusalAndErrors(t *testing.T) {
	hs, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kb := newFakeKB()
	q := hs.TypedQueue()

	// 4 consecutive days of one chat: day 3 triggers ErrRefused, days 1, 2, 4 are clean.
	for i := 1; i <= 4; i++ {
		day := fmt.Sprintf("2025-04-0%d", i)
		line := fmt.Sprintf("09:00 %s: Clean milestone note on day %d.", norm.Me, i)
		if i == 3 {
			line = fmt.Sprintf("09:00 %s: TRIGGER_REFUSAL sensitive phrase.", norm.Me)
		}
		kb.addDay("bisect-chat", day, []string{line}, "")
		it := QueueItem{Chat: "bisect-chat", Day: day, Fingerprint: fmt.Sprintf("fp-b-%d", i), Era: EraHistory, Batch: "bisect-test"}
		if _, err := q.EnqueueIfNew(it); err != nil {
			t.Fatal(err)
		}
	}

	var seenBatchSizes []int
	var mu sync.Mutex
	caller := funcCaller(func(_ context.Context, req ContractRequest) (string, error) {
		var in schema.DailyInput
		if err := json.Unmarshal([]byte(req.UserJSON), &in); err != nil {
			return "", err
		}
		mu.Lock()
		seenBatchSizes = append(seenBatchSizes, len(in.Lines))
		mu.Unlock()
		for _, l := range in.Lines {
			if strings.Contains(l.Text, "TRIGGER_REFUSAL") {
				return "", model.ErrRefused
			}
		}
		return `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`, nil
	})

	sink := &memorySink{}
	cfg := DefaultExecConfig()
	cfg.Mode = ModePilot
	cfg.Now = fixedClock()
	cfg.Model = caller
	cfg.Sink = sink
	cfg.MaxUnitsPerRun = 10
	cfg.MemorySample = func() int64 { return 100 }

	rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
	if err != nil {
		t.Fatalf("RunExecute bisect refusal: %v", err)
	}
	// Bisect tree for 4 days with day 3 poisoned:
	// [1,2,3,4] refused -> split into [1,2] (succeeds!) and [3,4] (refused -> split into [3] refused-skip & [4] succeeds!).
	// Total model calls = 5 (bounded <= 2*4 - 1 = 7), 3 processed, 1 refusal-skipped, all 4 acked.
	if rep.Processed != 3 || rep.SkippedByRefusal != 1 || rep.Acked != 4 {
		t.Fatalf("bisect counts wrong: processed=%d refusal=%d acked=%d errors=%v report=%+v",
			rep.Processed, rep.SkippedByRefusal, rep.Acked, rep.Errors, rep)
	}
	if rep.ModelCalls != 5 {
		t.Fatalf("bisect model calls = %d, want 5 ([4] -> [2],[2] -> [1],[1])", rep.ModelCalls)
	}
	wantSeq := []int{4, 2, 2, 1, 1}
	mu.Lock()
	gotSeq := append([]int(nil), seenBatchSizes...)
	mu.Unlock()
	if len(gotSeq) != len(wantSeq) {
		t.Fatalf("H12 violation: bisect sequence = %v, want %v", gotSeq, wantSeq)
	}
	for i := range wantSeq {
		if gotSeq[i] != wantSeq[i] {
			t.Fatalf("H12 violation: bisect sequence[%d] = %d (full=%v), want %v", i, gotSeq[i], gotSeq, wantSeq)
		}
	}
	// H14: sum of per-outcome ModelCalls must equal rep.ModelCalls (failed parent calls reconciled).
	outcomeCalls := 0
	for _, oc := range rep.Outcomes {
		outcomeCalls += oc.ModelCalls
	}
	if outcomeCalls != rep.ModelCalls {
		t.Fatalf("H14 violation: sum(outcome.ModelCalls)=%d != rep.ModelCalls=%d (outcomes=%+v)", outcomeCalls, rep.ModelCalls, rep.Outcomes)
	}
	// Only day 3 must be recorded in refusal-skips.jsonl; days 1, 2, 4 must be in extract-done.jsonl.
	refStore := hs.RefusalSkips()
	if err := refStore.Load(); err != nil {
		t.Fatal(err)
	}
	if !refStore.Has(QueueKey("bisect-chat", "2025-04-03", "fp-b-3")) {
		t.Error("expected day 3 to be recorded in refusal skips")
	}
	for _, cleanDay := range []struct{ day, fp string }{
		{"2025-04-01", "fp-b-1"},
		{"2025-04-02", "fp-b-2"},
		{"2025-04-04", "fp-b-4"},
	} {
		if refStore.Has(QueueKey("bisect-chat", cleanDay.day, cleanDay.fp)) {
			t.Errorf("clean day %s must not be marked refused", cleanDay.day)
		}
		if ok, _ := hs.ExtractDone().Has(QueueKey("bisect-chat", cleanDay.day, cleanDay.fp)); !ok {
			t.Errorf("clean day %s missing extract-done marker", cleanDay.day)
		}
	}
}

func TestRunExecuteBoundedDateBisectOnTruncationAndVerificationFailure(t *testing.T) {
	hs, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kb := newFakeKB()
	q := hs.TypedQueue()

	kb.addDay("bisect-trunc", "2025-05-01", []string{"09:00 " + norm.Me + ": Day one uses Go."}, "")
	kb.addDay("bisect-trunc", "2025-05-02", []string{"09:00 " + norm.Me + ": Day two uses Rust."}, "")
	for i, d := range []string{"2025-05-01", "2025-05-02"} {
		it := QueueItem{Chat: "bisect-trunc", Day: d, Fingerprint: fmt.Sprintf("fp-t-%d", i+1), Era: EraHistory, Batch: "bisect-trunc"}
		if _, err := q.EnqueueIfNew(it); err != nil {
			t.Fatal(err)
		}
	}

	// Composite 2-day request returns truncated invalid output; each 1-day retry succeeds cleanly.
	var seenSizes []int
	caller := funcCaller(func(_ context.Context, req ContractRequest) (string, error) {
		var in schema.DailyInput
		if err := json.Unmarshal([]byte(req.UserJSON), &in); err != nil {
			return "", err
		}
		seenSizes = append(seenSizes, len(in.Lines))
		if len(in.Lines) > 1 {
			return "", &model.UnreadableOutputError{Message: "output cut off at max_tokens"}
		}
		return `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`, nil
	})

	sink := &memorySink{}
	cfg := DefaultExecConfig()
	cfg.Mode = ModePilot
	cfg.Now = fixedClock()
	cfg.Model = caller
	cfg.Sink = sink
	cfg.MaxUnitsPerRun = 10
	cfg.MemorySample = func() int64 { return 100 }

	rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
	if err != nil {
		t.Fatalf("RunExecute bisect truncation: %v", err)
	}
	// 1 failed 2-day call + 2 single-day retries = 3 calls, 2 processed, 0 errors!
	if rep.ModelCalls != 3 || rep.Processed != 2 || rep.Acked != 2 || len(rep.Errors) != 0 {
		t.Fatalf("bisect truncation report wrong: %+v", rep)
	}
	wantSizes := []int{2, 1, 1}
	if len(seenSizes) != len(wantSizes) || seenSizes[0] != 2 || seenSizes[1] != 1 || seenSizes[2] != 1 {
		t.Fatalf("H12 violation: truncation bisect sequence = %v, want %v", seenSizes, wantSizes)
	}
	outcomeCalls := 0
	for _, oc := range rep.Outcomes {
		outcomeCalls += oc.ModelCalls
	}
	if outcomeCalls != rep.ModelCalls {
		t.Fatalf("H14 violation: truncation sum(outcome.ModelCalls)=%d != rep.ModelCalls=%d", outcomeCalls, rep.ModelCalls)
	}
}

func TestRunExecuteDelegatesToDailyPipelinePort(t *testing.T) {
	hs, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kb := newFakeKB()
	q := hs.TypedQueue()
	kb.addDay("pipe-chat", "2025-06-01", []string{
		"09:00 " + norm.Me + ": First line of a long day.",
		"09:05 " + norm.Me + ": Second line of a long day.",
	}, "")
	it := QueueItem{Chat: "pipe-chat", Day: "2025-06-01", Fingerprint: "fp-pipe-1", Era: EraHistory, Batch: "pipe-test"}
	if _, err := q.EnqueueIfNew(it); err != nil {
		t.Fatal(err)
	}

	var chunkCalls, verifyCalls atomic.Int32
	fakePipe := &stubDailyPipeline{
		chunkFn: func(lines []norm.Line) []DailyChunk {
			chunkCalls.Add(1)
			// Simulate dailyParts splitting into 2 chunks.
			return []DailyChunk{
				{Part: "1-1", Shown: map[int]bool{1: true}},
				{Part: "2-2", Shown: map[int]bool{2: true}},
			}
		},
		verifyFn: func(req DailyVerifyRequest) (*DailyVerifyResult, error) {
			verifyCalls.Add(1)
			return &DailyVerifyResult{
				Observations: 1,
				Entries: []*entry.Entry{{
					ID:     fmt.Sprintf("w-part-%d", verifyCalls.Load()),
					Facet:  entry.World,
					Grain:  entry.Action,
					Text:   fmt.Sprintf("Verified entry %d", verifyCalls.Load()),
					Status: entry.Candidate,
					Count:  0,
					First:  "2025-06-01",
					Last:   "2025-06-01",
					Evidence: []entry.Evidence{{
						Source: entry.SrcChat,
						Ref:    "chats/pipe-chat",
						Day:    "2025-06-01",
						N:      int(verifyCalls.Load()),
						Quote:  "line of a long day",
						Era:    entry.EraHistory,
					}},
				}},
			}, nil
		},
	}

	caller := &fakeCaller{answer: `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`}
	sink := &memorySink{}
	cfg := DefaultExecConfig()
	cfg.Mode = ModePilot
	cfg.Now = fixedClock()
	cfg.Model = caller
	cfg.Sink = sink
	cfg.DailyPipeline = fakePipe
	cfg.MaxUnitsPerRun = 10
	cfg.MemorySample = func() int64 { return 100 }

	rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
	if err != nil {
		t.Fatalf("RunExecute with DailyPipeline: %v", err)
	}
	if chunkCalls.Load() != 1 {
		t.Errorf("ChunkLines calls = %d, want 1", chunkCalls.Load())
	}
	if verifyCalls.Load() != 2 || caller.calls.Load() != 2 {
		t.Errorf("expected 2 chunked model+verify calls, got model=%d verify=%d", caller.calls.Load(), verifyCalls.Load())
	}
	if rep.Processed != 1 || rep.Acked != 1 || rep.EntriesProduced != 2 {
		t.Fatalf("unexpected report: %+v", rep)
	}
	commits := sink.snapshot()
	if len(commits) != 1 || !commits[0].ViaDailyPipeline || len(commits[0].Entries) != 2 {
		t.Fatalf("commits = %+v", commits)
	}
}

type funcCaller func(ctx context.Context, req ContractRequest) (string, error)

func (f funcCaller) CallContract(ctx context.Context, req ContractRequest) (string, error) {
	return f(ctx, req)
}

type stubDailyPipeline struct {
	chunkFn  func(lines []norm.Line) []DailyChunk
	verifyFn func(req DailyVerifyRequest) (*DailyVerifyResult, error)
}

func (s *stubDailyPipeline) ChunkLines(lines []norm.Line) []DailyChunk {
	if s.chunkFn != nil {
		return s.chunkFn(lines)
	}
	shown := make(map[int]bool, len(lines))
	for _, l := range lines {
		shown[l.N] = true
	}
	return []DailyChunk{{Shown: shown}}
}

func (s *stubDailyPipeline) VerifyAndProject(req DailyVerifyRequest) (*DailyVerifyResult, error) {
	if s.verifyFn != nil {
		return s.verifyFn(req)
	}
	return &DailyVerifyResult{}, nil
}

func (s *stubDailyPipeline) ObserveHistory(_ context.Context, entries []*entry.Entry, _ string) ([]*entry.Entry, error) {
	return entries, nil
}
