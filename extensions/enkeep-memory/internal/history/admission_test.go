package history

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/speaker"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
	"github.com/nwverse/persona/sdk/go/wire"
)

// speakerFakeKB wraps fakeKB with SpeakerContextReader support for owner
// attribution tests.
type speakerFakeKB struct {
	*fakeKB
	owner    wire.KBOwner
	ownerErr error
}

func (s *speakerFakeKB) GetOwner(_ context.Context) (wire.KBOwner, error) {
	if s.ownerErr != nil {
		return wire.KBOwner{}, s.ownerErr
	}
	return s.owner, nil
}

func (s *speakerFakeKB) ListPeople(_ context.Context) (map[string]string, error) {
	return nil, nil
}

func (s *speakerFakeKB) GetPerson(_ context.Context, id string) (speaker.Person, error) {
	return speaker.Person{ID: id}, nil
}

func (s *speakerFakeKB) GetProjectName(_ context.Context, _ string) (string, error) {
	return "", nil
}

// disappearAfterScanKB returns a valid day on the first ReadDay call (planning
// scan) and ErrDayNotFound on the second ReadDay call (execution path).
type disappearAfterScanKB struct {
	*fakeKB
	mu    sync.Mutex
	calls map[string]int
}

func (d *disappearAfterScanKB) ReadDay(ctx context.Context, chatID, day string) (KBDay, error) {
	key := chatID + "/" + day
	d.mu.Lock()
	d.calls[key]++
	n := d.calls[key]
	d.mu.Unlock()
	if n >= 2 {
		return KBDay{}, ErrDayNotFound
	}
	return d.fakeKB.ReadDay(ctx, chatID, day)
}

func readSkippedReasons(t *testing.T, q *TypedQueue) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := q.Queue().Range(func(raw json.RawMessage) error {
		var it QueueItem
		if err := json.Unmarshal(raw, &it); err != nil {
			return err
		}
		if it.Kind == QueueKindSkipped {
			out[QueueKey(it.Chat, it.Day, it.Fingerprint)] = it.Reason
		}
		return nil
	})
	if err != nil {
		t.Fatalf("range queue log: %v", err)
	}
	return out
}

func admissionTestConfig(mode RunMode, caller ContractCaller, sink HistorySink) ExecConfig {
	cfg := DefaultExecConfig()
	cfg.Mode = mode
	cfg.Now = fixedClock()
	cfg.Model = caller
	cfg.Sink = sink
	cfg.MaxUnitsPerRun = 10
	cfg.MemorySample = func() int64 { return 100 }
	return cfg
}

func TestMissingDayDurablySkippedDuringScanAndAllowsNewFingerprint(t *testing.T) {
	for _, mode := range []RunMode{ModeShadow, ModePilot} {
		t.Run(string(mode), func(t *testing.T) {
			hs, kb, q, items := setupExecutorStore(t, 2)
			missing := items[0]
			live := items[1]
			kb.dayErr[missing.Chat+"/"+missing.Day] = ErrDayNotFound

			caller := &fakeCaller{answer: synthEduAnswer}
			sink := &memorySink{}
			cfg := admissionTestConfig(mode, caller, sink)

			rep1, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
			if err != nil {
				t.Fatalf("round 1: %v", err)
			}
			if len(rep1.Errors) != 0 {
				t.Fatalf("expected 0 errors for ErrDayNotFound, got %v", rep1.Errors)
			}
			if rep1.SkippedMissingDay != 1 {
				t.Fatalf("skipped_missing_day = %d, want 1 (report=%+v)", rep1.SkippedMissingDay, rep1)
			}
			if rep1.ModelCalls != 1 {
				t.Fatalf("model calls = %d, want 1 (only live item)", rep1.ModelCalls)
			}
			reasons := readSkippedReasons(t, q)
			if got := reasons[QueueKey(missing.Chat, missing.Day, missing.Fingerprint)]; got != SkipReasonMissingDay {
				t.Fatalf("skip reason = %q, want %q", got, SkipReasonMissingDay)
			}
			pending, err := q.Pending()
			if err != nil {
				t.Fatal(err)
			}
			for _, it := range pending {
				if it.Chat == missing.Chat {
					t.Fatalf("missing day item stayed pending after skip: %+v", it)
				}
			}

			// Verify shadow kept the live processed item pending, while pilot acked it.
			livePending := false
			for _, it := range pending {
				if it.Chat == live.Chat {
					livePending = true
				}
			}
			if livePending != (mode == ModeShadow) {
				t.Fatalf("live item pending=%v, want %v in %s mode", livePending, mode == ModeShadow, mode)
			}

			// Round 2: missing item must not be read or counted again.
			readsBefore := kb.dayCallCount()
			rep2, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
			if err != nil {
				t.Fatalf("round 2: %v", err)
			}
			if rep2.SkippedMissingDay != 0 || len(rep2.Errors) != 0 {
				t.Fatalf("round 2 unexpectedly touched missing day: %+v", rep2)
			}
			if mode == ModePilot && kb.dayCallCount() != readsBefore {
				t.Fatalf("round 2 pilot re-read missing day: %d -> %d", readsBefore, kb.dayCallCount())
			}

			// Reappearance with a new content fingerprint enqueues cleanly and runs.
			delete(kb.dayErr, missing.Chat+"/"+missing.Day)
			reappeared := missing
			reappeared.Fingerprint = missing.Fingerprint + "-reappeared"
			added, err := q.EnqueueIfNew(reappeared)
			if err != nil || !added {
				t.Fatalf("re-enqueue with new fingerprint: added=%v err=%v", added, err)
			}
			rep3, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
			if err != nil {
				t.Fatalf("round 3: %v", err)
			}
			if rep3.ModelCalls != 1 {
				t.Fatalf("round 3 model calls = %d, want 1 for reappeared day", rep3.ModelCalls)
			}
		})
	}
}

func TestMissingDayDurablySkippedDuringExecution(t *testing.T) {
	cases := []struct {
		name    string
		privacy []string
	}{
		{name: "fresh-extraction-load"},
		{name: "early-privacy-load", privacy: []string{"needle-unmatched"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hs, baseKB, q, items := setupExecutorStore(t, 1)
			it := items[0]
			kb := &disappearAfterScanKB{fakeKB: baseKB, calls: map[string]int{}}

			caller := &fakeCaller{answer: synthEduAnswer}
			sink := &memorySink{}
			cfg := admissionTestConfig(ModePilot, caller, sink)
			cfg.PrivacyKeywords = tc.privacy

			rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
			if err != nil {
				t.Fatalf("RunExecute: %v", err)
			}
			if len(rep.Errors) != 0 {
				t.Fatalf("expected 0 errors, got %v", rep.Errors)
			}
			if rep.SkippedMissingDay != 1 || rep.ModelCalls != 0 {
				t.Fatalf("report = %+v, want skipped_missing_day=1 model_calls=0", rep)
			}
			if len(rep.Outcomes) != 1 || rep.Outcomes[0].Status != "skipped" || rep.Outcomes[0].Reason != SkipReasonMissingDay {
				t.Fatalf("outcomes = %+v, want skipped/%s", rep.Outcomes, SkipReasonMissingDay)
			}
			reasons := readSkippedReasons(t, q)
			if got := reasons[QueueKey(it.Chat, it.Day, it.Fingerprint)]; got != SkipReasonMissingDay {
				t.Fatalf("skip reason = %q, want %q", got, SkipReasonMissingDay)
			}
			if pending, _ := q.Pending(); len(pending) != 0 {
				t.Fatalf("pending = %d, want 0", len(pending))
			}
		})
	}
}

func TestBotChatStructurallySkippedWithoutModelCall(t *testing.T) {
	for _, mode := range []RunMode{ModeShadow, ModePilot} {
		t.Run(string(mode), func(t *testing.T) {
			hs, kb, q, items := setupExecutorStore(t, 1)
			it := items[0]
			kb.metas[it.Chat] = KBMeta{ID: it.Chat, Name: "Build Bot", Kind: "bot"}

			caller := &fakeCaller{failIfCalled: true}
			sink := &memorySink{}
			cfg := admissionTestConfig(mode, caller, sink)

			rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
			if err != nil {
				t.Fatalf("RunExecute: %v", err)
			}
			if rep.SkippedBotChat != 1 || rep.ModelCalls != 0 || caller.calls.Load() != 0 {
				t.Fatalf("report=%+v calls=%d, want skipped_bot_chat=1 model_calls=0", rep, caller.calls.Load())
			}
			if len(rep.Outcomes) != 1 || rep.Outcomes[0].Status != "skipped" || rep.Outcomes[0].Reason != SkipReasonBotChat {
				t.Fatalf("outcomes = %+v, want skipped/%s", rep.Outcomes, SkipReasonBotChat)
			}
			if pending, _ := q.Pending(); len(pending) != 0 {
				t.Fatalf("pending = %d, want 0 (durably skipped)", len(pending))
			}
			if got := readSkippedReasons(t, q)[QueueKey(it.Chat, it.Day, it.Fingerprint)]; got != SkipReasonBotChat {
				t.Fatalf("skip reason = %q, want %q", got, SkipReasonBotChat)
			}
			if n, _ := hs.ExtractDone().Count(); n != 0 {
				t.Fatalf("extract-done count = %d, want 0", n)
			}
			if len(sink.snapshot()) != 0 {
				t.Fatalf("sink commits = %d, want 0", len(sink.snapshot()))
			}
		})
	}
}

func TestGroupChatOwnerAdmissionAndFailOpen(t *testing.T) {
	owner := wire.KBOwner{
		Name:    "Alex Rivera",
		Aliases: []string{"ARiv"},
		Handles: []wire.KBHandle{{Kind: "email", Value: "alex@example.com"}},
	}

	t.Run("zero-owner-skipped", func(t *testing.T) {
		hs, baseKB, q, items := setupExecutorStore(t, 1)
		it := items[0]
		baseKB.metas[it.Chat] = KBMeta{ID: it.Chat, Name: "Ops Group", Kind: "group"}
		baseKB.addDay(it.Chat, it.Day, []string{
			"09:00 Bob: deployed the synthetic worker service.",
			"09:01 Carol: verified health checks look green.",
		}, "")
		kb := &speakerFakeKB{fakeKB: baseKB, owner: owner}

		caller := &fakeCaller{failIfCalled: true}
		rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: admissionTestConfig(ModePilot, caller, &memorySink{})})
		if err != nil {
			t.Fatalf("RunExecute: %v", err)
		}
		if rep.SkippedNoOwnerGroup != 1 || rep.ModelCalls != 0 || caller.calls.Load() != 0 {
			t.Fatalf("report=%+v calls=%d, want skipped_no_owner_group=1 model_calls=0", rep, caller.calls.Load())
		}
		if got := readSkippedReasons(t, q)[QueueKey(it.Chat, it.Day, it.Fingerprint)]; got != SkipReasonNoOwnerGroup {
			t.Fatalf("skip reason = %q, want %q", got, SkipReasonNoOwnerGroup)
		}
		if pending, _ := q.Pending(); len(pending) != 0 {
			t.Fatalf("pending = %d, want 0", len(pending))
		}
	})

	t.Run("owner-alias-participating-admitted", func(t *testing.T) {
		hs, baseKB, q, items := setupExecutorStore(t, 1)
		it := items[0]
		baseKB.metas[it.Chat] = KBMeta{ID: it.Chat, Name: "Ops Group", Kind: "group"}
		baseKB.addDay(it.Chat, it.Day, []string{
			"09:00 Bob: deployed the synthetic worker service.",
			"09:01 ARiv: thanks, I will verify the metrics now.",
		}, "")
		kb := &speakerFakeKB{fakeKB: baseKB, owner: owner}

		caller := &fakeCaller{answer: synthEduAnswer}
		rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: admissionTestConfig(ModePilot, caller, &memorySink{})})
		if err != nil {
			t.Fatalf("RunExecute: %v", err)
		}
		if rep.SkippedNoOwnerGroup != 0 || rep.ModelCalls != 1 || rep.Processed != 1 {
			t.Fatalf("report=%+v, want owner-participating group admitted", rep)
		}
	})

	t.Run("unknown-owner-no-reader-fails-open", func(t *testing.T) {
		hs, kb, q, items := setupExecutorStore(t, 1)
		it := items[0]
		kb.metas[it.Chat] = KBMeta{ID: it.Chat, Name: "Ops Group", Kind: "group"}
		kb.addDay(it.Chat, it.Day, []string{
			"09:00 Bob: deployed the synthetic worker service.",
		}, "")

		caller := &fakeCaller{answer: synthEduAnswer}
		rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: admissionTestConfig(ModePilot, caller, &memorySink{})})
		if err != nil {
			t.Fatalf("RunExecute: %v", err)
		}
		if rep.SkippedNoOwnerGroup != 0 || rep.ModelCalls != 1 {
			t.Fatalf("report=%+v, want fail-open admission when owner metadata unavailable", rep)
		}
	})

	t.Run("owner-lookup-error-fails-open", func(t *testing.T) {
		hs, baseKB, q, items := setupExecutorStore(t, 1)
		it := items[0]
		baseKB.metas[it.Chat] = KBMeta{ID: it.Chat, Name: "Ops Group", Kind: "group"}
		baseKB.addDay(it.Chat, it.Day, []string{
			"09:00 Bob: deployed the synthetic worker service.",
		}, "")
		kb := &speakerFakeKB{fakeKB: baseKB, ownerErr: errors.New("owner endpoint down")}

		caller := &fakeCaller{answer: synthEduAnswer}
		rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: admissionTestConfig(ModePilot, caller, &memorySink{})})
		if err != nil {
			t.Fatalf("RunExecute: %v", err)
		}
		if rep.SkippedNoOwnerGroup != 0 || rep.ModelCalls != 1 {
			t.Fatalf("report=%+v, want fail-open admission when GetOwner fails", rep)
		}
	})

	t.Run("empty-owner-fails-open", func(t *testing.T) {
		hs, baseKB, q, items := setupExecutorStore(t, 1)
		it := items[0]
		baseKB.metas[it.Chat] = KBMeta{ID: it.Chat, Name: "Ops Group", Kind: "group"}
		baseKB.addDay(it.Chat, it.Day, []string{
			"09:00 Bob: deployed the synthetic worker service.",
		}, "")
		kb := &speakerFakeKB{fakeKB: baseKB, owner: wire.KBOwner{}}

		caller := &fakeCaller{answer: synthEduAnswer}
		rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: admissionTestConfig(ModePilot, caller, &memorySink{})})
		if err != nil {
			t.Fatalf("RunExecute: %v", err)
		}
		if rep.SkippedNoOwnerGroup != 0 || rep.ModelCalls != 1 {
			t.Fatalf("report=%+v, want fail-open admission when owner is empty", rep)
		}
	})
}

func TestShortFragmentSkippedAndPrivacyPrecedenceIntact(t *testing.T) {
	t.Run("short-fragment-skipped", func(t *testing.T) {
		hs, kb, q, items := setupExecutorStore(t, 2)
		short := items[0]
		substantive := items[1]
		kb.addDay(short.Chat, short.Day, []string{"09:00 Me: ok", "09:01 Bob: +1"}, "")
		kb.addDay(substantive.Chat, substantive.Day, []string{"09:00 Me: finished drafting the synthetic proposal today."}, "")

		caller := &fakeCaller{answer: synthEduAnswer}
		rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: admissionTestConfig(ModePilot, caller, &memorySink{})})
		if err != nil {
			t.Fatalf("RunExecute: %v", err)
		}
		if rep.SkippedShortFragment != 1 || rep.ModelCalls != 1 || rep.Processed != 1 {
			t.Fatalf("report=%+v, want skipped_short_fragment=1 model_calls=1 processed=1", rep)
		}
		if got := readSkippedReasons(t, q)[QueueKey(short.Chat, short.Day, short.Fingerprint)]; got != SkipReasonShortFragment {
			t.Fatalf("skip reason = %q, want %q", got, SkipReasonShortFragment)
		}
	})

	t.Run("whitespace-only-skipped", func(t *testing.T) {
		hs, kb, q, items := setupExecutorStore(t, 1)
		it := items[0]
		kb.addDay(it.Chat, it.Day, []string{"09:00 Me:    ", "   "}, "")

		caller := &fakeCaller{failIfCalled: true}
		rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: admissionTestConfig(ModeShadow, caller, &memorySink{})})
		if err != nil {
			t.Fatalf("RunExecute: %v", err)
		}
		if rep.SkippedShortFragment != 1 || rep.ModelCalls != 0 {
			t.Fatalf("report=%+v, want skipped_short_fragment=1 model_calls=0", rep)
		}
		if pending, _ := q.Pending(); len(pending) != 0 {
			t.Fatalf("pending = %d, want 0", len(pending))
		}
	})

	t.Run("privacy-skip-takes-precedence-over-short-fragment", func(t *testing.T) {
		hs, kb, q, items := setupExecutorStore(t, 1)
		it := items[0]
		kb.addDay(it.Chat, it.Day, []string{"09:00 Me: needle-private substantive message line."}, "")

		caller := &fakeCaller{failIfCalled: true}
		cfg := admissionTestConfig(ModePilot, caller, &memorySink{})
		cfg.PrivacyKeywords = []string{"needle-private"}

		rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
		if err != nil {
			t.Fatalf("RunExecute: %v", err)
		}
		if rep.SkippedByPrivacy != 1 || rep.SkippedShortFragment != 0 || rep.ModelCalls != 0 {
			t.Fatalf("report=%+v, want privacy skip precedence (privacy=1 short=0 model=0)", rep)
		}
		// Privacy skips stay pending under privacy-skip.jsonl (non-terminal).
		if pending, _ := q.Pending(); len(pending) != 1 {
			t.Fatalf("pending = %d, want 1 (privacy skip must remain pending)", len(pending))
		}
	})
}

func seedDoneArchive(t *testing.T, hs *Store, it QueueItem) {
	t.Helper()
	month := it.Day[:7]
	archKey := ArchiveKeyFor(it.Chat, it.Day, it.Fingerprint)
	arch, err := hs.RawArchive()
	if err != nil {
		t.Fatal(err)
	}
	if err := arch.Append(month, RawEntry{
		Key: archKey, Chat: it.Chat, Day: it.Day, At: "2026-12-05T01:00:00Z",
		Step: "daily", Text: synthEduAnswer,
	}); err != nil {
		t.Fatal(err)
	}
	if err := hs.ExtractDone().Append(ExtractDoneRecord{
		Key: QueueKey(it.Chat, it.Day, it.Fingerprint), Chat: it.Chat, Day: it.Day,
		Fingerprint: it.Fingerprint, Batch: it.Batch, Mode: string(ModeShadow),
		At: "2026-12-05T01:00:00Z", Month: month, ArchiveKey: archKey,
		AnswerBytes: len(synthEduAnswer), Observations: 1, Entries: 1, Slots: 1, ModelCalls: 1,
	}); err != nil {
		t.Fatal(err)
	}
}

// TestReplayPreservedAcrossMissingDayAndShortFragment verifies P1 #1:
// same-fingerprint archived units must still replay with zero model calls even
// if the KB day is now missing (when no privacy filter is active) or shorter
// than MinHistoryBodyRunes.
func TestReplayPreservedAcrossMissingDayAndShortFragment(t *testing.T) {
	t.Run("missing-day-replays-without-privacy", func(t *testing.T) {
		hs, kb, q, items := setupExecutorStore(t, 1)
		it := items[0]
		seedDoneArchive(t, hs, it)
		kb.dayErr[it.Chat+"/"+it.Day] = ErrDayNotFound

		caller := &fakeCaller{failIfCalled: true}
		sink := &memorySink{}
		rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: admissionTestConfig(ModePilot, caller, sink)})
		if err != nil {
			t.Fatalf("RunExecute: %v", err)
		}
		if rep.Replayed != 1 || rep.SkippedMissingDay != 0 || rep.ModelCalls != 0 || rep.Acked != 1 {
			t.Fatalf("report = %+v, want replayed=1 skipped_missing_day=0 model_calls=0 acked=1", rep)
		}
	})

	t.Run("short-fragment-replays-existing-archive", func(t *testing.T) {
		hs, kb, q, items := setupExecutorStore(t, 1)
		it := items[0]
		kb.addDay(it.Chat, it.Day, []string{"09:00 Me: ok"}, "")
		seedDoneArchive(t, hs, it)

		caller := &fakeCaller{failIfCalled: true}
		sink := &memorySink{}
		rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: admissionTestConfig(ModePilot, caller, sink)})
		if err != nil {
			t.Fatalf("RunExecute: %v", err)
		}
		if rep.Replayed != 1 || rep.SkippedShortFragment != 0 || rep.ModelCalls != 0 || rep.Acked != 1 {
			t.Fatalf("report = %+v, want replayed=1 skipped_short_fragment=0 model_calls=0 acked=1", rep)
		}
	})
}

// TestPrivacyRemovedLinesSkipIsNonTerminalAndRecoverable verifies P1 #2:
// short fragments or zero-owner groups caused by privacy line filtering must
// record non-terminal privacy skips (never terminal queue skips) and become
// eligible again once the privacy keyword is removed.
func TestPrivacyRemovedLinesSkipIsNonTerminalAndRecoverable(t *testing.T) {
	t.Run("guard-derived-short-fragment", func(t *testing.T) {
		hs, kb, q, items := setupExecutorStore(t, 1)
		it := items[0]
		kb.addDay(it.Chat, it.Day, []string{
			"09:00 Me: needle-private long substantive milestone line.",
			"09:01 Bob: ok",
		}, "")

		cfg := admissionTestConfig(ModePilot, &fakeCaller{failIfCalled: true}, &memorySink{})
		cfg.PrivacyKeywords = []string{"needle-private"}
		rep1, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
		if err != nil {
			t.Fatalf("round 1: %v", err)
		}
		if rep1.SkippedByPrivacy != 1 || rep1.SkippedShortFragment != 0 || rep1.ModelCalls != 0 {
			t.Fatalf("round 1 report = %+v, want skipped_by_privacy=1 skipped_short_fragment=0", rep1)
		}
		if pending, _ := q.Pending(); len(pending) != 1 {
			t.Fatalf("round 1 pending = %d, want 1 (must remain pending)", len(pending))
		}
		if len(readSkippedReasons(t, q)) != 0 {
			t.Fatalf("round 1 wrote terminal skip: %+v", readSkippedReasons(t, q))
		}

		// Removing the privacy keyword restores extraction on the next round.
		cfg.PrivacyKeywords = nil
		cfg.Model = &fakeCaller{answer: synthEduAnswer}
		rep2, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
		if err != nil {
			t.Fatalf("round 2: %v", err)
		}
		if rep2.ModelCalls != 1 || rep2.Processed != 1 {
			t.Fatalf("round 2 report = %+v, want recovery extraction", rep2)
		}
	})

	t.Run("guard-derived-zero-owner-group", func(t *testing.T) {
		owner := wire.KBOwner{
			Name:    "Alex Rivera",
			Handles: []wire.KBHandle{{Kind: "email", Value: "alex@example.com"}},
		}
		hs, baseKB, q, items := setupExecutorStore(t, 1)
		it := items[0]
		baseKB.metas[it.Chat] = KBMeta{ID: it.Chat, Name: "Ops Group", Kind: "group"}
		baseKB.addDay(it.Chat, it.Day, []string{
			"09:00 Alex Rivera: needle-private owner deployment note.",
			"09:01 Bob: acknowledged the service rollout check.",
		}, "")
		kb := &speakerFakeKB{fakeKB: baseKB, owner: owner}

		cfg := admissionTestConfig(ModePilot, &fakeCaller{failIfCalled: true}, &memorySink{})
		cfg.PrivacyKeywords = []string{"needle-private"}
		rep1, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
		if err != nil {
			t.Fatalf("round 1: %v", err)
		}
		if rep1.SkippedByPrivacy != 1 || rep1.SkippedNoOwnerGroup != 0 || rep1.ModelCalls != 0 {
			t.Fatalf("round 1 report = %+v, want skipped_by_privacy=1 skipped_no_owner_group=0", rep1)
		}
		if pending, _ := q.Pending(); len(pending) != 1 {
			t.Fatalf("round 1 pending = %d, want 1 (must remain pending)", len(pending))
		}
		if len(readSkippedReasons(t, q)) != 0 {
			t.Fatalf("round 1 wrote terminal skip: %+v", readSkippedReasons(t, q))
		}

		// Removing the privacy keyword restores extraction on the next round.
		cfg.PrivacyKeywords = nil
		cfg.Model = &fakeCaller{answer: synthEduAnswer}
		rep2, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
		if err != nil {
			t.Fatalf("round 2: %v", err)
		}
		if rep2.ModelCalls != 1 || rep2.Processed != 1 {
			t.Fatalf("round 2 report = %+v, want recovery extraction", rep2)
		}
	})
}

// TestEmptyOwnerWithLocalAliasesFailsOpen verifies P1 #3: when GetOwner returns
// an empty KBOwner, local OwnerAliases alone must not mark ownerKnown true.
func TestEmptyOwnerWithLocalAliasesFailsOpen(t *testing.T) {
	hs, baseKB, q, items := setupExecutorStore(t, 1)
	it := items[0]
	baseKB.metas[it.Chat] = KBMeta{ID: it.Chat, Name: "Ops Group", Kind: "group"}
	baseKB.addDay(it.Chat, it.Day, []string{
		"09:00 Bob: deployed the synthetic worker service.",
	}, "")
	kb := &speakerFakeKB{fakeKB: baseKB, owner: wire.KBOwner{}}

	cfg := admissionTestConfig(ModePilot, &fakeCaller{answer: synthEduAnswer}, &memorySink{})
	cfg.OwnerAliases = []string{"LocalAliasOnly"}
	rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
	if err != nil {
		t.Fatalf("RunExecute: %v", err)
	}
	if rep.SkippedNoOwnerGroup != 0 || rep.ModelCalls != 1 || rep.Processed != 1 {
		t.Fatalf("report = %+v, want fail-open admission when GetOwner is empty even with local aliases", rep)
	}
}

// TestGroupUnknownOrUnverifiedAttributionFailsOpen verifies P1 #4: group days
// with unsupported source attribution, ambiguous speakers, or anonymous/
// unverified speaker labels must fail open rather than skip as group_no_owner.
func TestGroupUnknownOrUnverifiedAttributionFailsOpen(t *testing.T) {
	owner := wire.KBOwner{
		Name:    "Alex Rivera",
		Handles: []wire.KBHandle{{Kind: "email", Value: "alex@example.com"}},
	}
	cases := []struct {
		name    string
		source  string
		people  []string
		speaker []speaker.Person
		lines   []string
	}{
		{
			name:   "wechat-unsupported-source",
			source: "wechat",
			lines:  []string{"09:00 Bob: deployed the synthetic worker service."},
		},
		{
			name:  "empty-speaker-label",
			lines: []string{"09:00 : deployed the synthetic worker service."},
		},
		{
			name:  "question-mark-speaker-label",
			lines: []string{"09:00 ?: deployed the synthetic worker service."},
		},
		{
			name:  "unverified-speaker-label",
			lines: []string{"09:00 " + voice.UnverifiedSpeaker + ": deployed the synthetic worker service."},
		},
		{
			name:   "ambiguous-member-name",
			people: []string{"p1", "p2"},
			speaker: []speaker.Person{
				{ID: "p1", Name: "Sam"},
				{ID: "p2", Name: "Sam"},
			},
			lines: []string{"09:00 Sam: deployed the synthetic worker service."},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hs, baseKB, q, items := setupExecutorStore(t, 1)
			it := items[0]
			baseKB.metas[it.Chat] = KBMeta{
				ID:     it.Chat,
				Name:   "Ops Group",
				Kind:   "group",
				Source: tc.source,
				People: tc.people,
			}
			baseKB.addDay(it.Chat, it.Day, tc.lines, "")
			kb := &ambiguousSpeakerFakeKB{
				speakerFakeKB: speakerFakeKB{fakeKB: baseKB, owner: owner},
				people:        tc.speaker,
			}

			caller := &fakeCaller{answer: synthEduAnswer}
			rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: admissionTestConfig(ModePilot, caller, &memorySink{})})
			if err != nil {
				t.Fatalf("RunExecute: %v", err)
			}
			if rep.SkippedNoOwnerGroup != 0 || rep.ModelCalls != 1 {
				t.Fatalf("report = %+v, want fail-open admission for %s", rep, tc.name)
			}
		})
	}
}

type ambiguousSpeakerFakeKB struct {
	speakerFakeKB
	people []speaker.Person
}

func (a *ambiguousSpeakerFakeKB) GetPerson(_ context.Context, id string) (speaker.Person, error) {
	for _, p := range a.people {
		if p.ID == id {
			return p, nil
		}
	}
	return speaker.Person{ID: id}, nil
}

// failFirstReadKB returns an error on the first ReadDay call for a unit and
// delegates subsequent reads to the wrapped fakeKB.
type failFirstReadKB struct {
	*fakeKB
	mu    sync.Mutex
	calls map[string]int
	err   error
}

func (f *failFirstReadKB) ReadDay(ctx context.Context, chatID, day string) (KBDay, error) {
	key := chatID + "/" + day
	f.mu.Lock()
	f.calls[key]++
	n := f.calls[key]
	f.mu.Unlock()
	if n == 1 {
		return KBDay{}, f.err
	}
	return f.fakeKB.ReadDay(ctx, chatID, day)
}

// TestShortFragmentSkippedOnFreshReadAfterScanError verifies P2
// (history-short-fresh-read): when the planning scan encounters a transient
// ReadDay error and the execution path reads a short fragment, it skips
// structurally without calling the model.
func TestShortFragmentSkippedOnFreshReadAfterScanError(t *testing.T) {
	hs, baseKB, q, items := setupExecutorStore(t, 1)
	it := items[0]
	baseKB.addDay(it.Chat, it.Day, []string{"09:00 Me: ok"}, "")
	kb := &failFirstReadKB{
		fakeKB: baseKB,
		calls:  map[string]int{},
		err:    errors.New("transient read failure"),
	}

	caller := &fakeCaller{failIfCalled: true}
	rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: admissionTestConfig(ModePilot, caller, &memorySink{})})
	if err != nil {
		t.Fatalf("RunExecute: %v", err)
	}
	if rep.SkippedShortFragment != 1 || rep.ModelCalls != 0 || caller.calls.Load() != 0 {
		t.Fatalf("report=%+v calls=%d, want skipped_short_fragment=1 model_calls=0", rep, caller.calls.Load())
	}
	if len(rep.Outcomes) != 1 || rep.Outcomes[0].Status != "skipped" || rep.Outcomes[0].Reason != SkipReasonShortFragment {
		t.Fatalf("outcomes = %+v, want skipped/%s", rep.Outcomes, SkipReasonShortFragment)
	}
	if pending, _ := q.Pending(); len(pending) != 0 {
		t.Fatalf("pending = %d, want 0 (durably skipped)", len(pending))
	}
	if got := readSkippedReasons(t, q)[QueueKey(it.Chat, it.Day, it.Fingerprint)]; got != SkipReasonShortFragment {
		t.Fatalf("skip reason = %q, want %q", got, SkipReasonShortFragment)
	}
}

// hookKB intercepts ReadDay and GetChatMeta so tests can inject a durable
// queue-write failure right after RunExecute loads Pending().
type hookKB struct {
	*fakeKB
	onReadDay     func(chatID, day string)
	onGetChatMeta func(chatID string)
}

func (h *hookKB) ReadDay(ctx context.Context, chatID, day string) (KBDay, error) {
	if h.onReadDay != nil {
		h.onReadDay(chatID, day)
	}
	return h.fakeKB.ReadDay(ctx, chatID, day)
}

func (h *hookKB) GetChatMeta(ctx context.Context, chatID string) (KBMeta, error) {
	if h.onGetChatMeta != nil {
		h.onGetChatMeta(chatID)
	}
	return h.fakeKB.GetChatMeta(ctx, chatID)
}

// TestTerminalSkipWriteFailureRecordsErrorAndKeepsPending verifies P2
// (history-skip-write-result): when queue.Skip fails to persist, counters are
// not incremented, an error is recorded, and the item remains pending.
func TestTerminalSkipWriteFailureRecordsErrorAndKeepsPending(t *testing.T) {
	breakQueueLog := func(t *testing.T, qPath string) func() {
		t.Helper()
		origBytes, err := os.ReadFile(qPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(qPath); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(qPath, 0o700); err != nil {
			t.Fatal(err)
		}
		return func() {
			_ = os.Remove(qPath)
			_ = os.WriteFile(qPath, origBytes, 0o600)
		}
	}

	t.Run("scan-missing-day-skip-write-failure", func(t *testing.T) {
		hs, baseKB, q, items := setupExecutorStore(t, 1)
		it := items[0]
		baseKB.dayErr[it.Chat+"/"+it.Day] = ErrDayNotFound
		qPath := q.Queue().Log().Path()
		var restore func()
		kb := &hookKB{
			fakeKB: baseKB,
			onReadDay: func(_, _ string) {
				if restore == nil {
					restore = breakQueueLog(t, qPath)
				}
			},
		}

		caller := &fakeCaller{failIfCalled: true}
		rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: admissionTestConfig(ModePilot, caller, &memorySink{})})
		if restore != nil {
			restore()
		}
		if err != nil {
			t.Fatalf("RunExecute: %v", err)
		}
		if rep.SkippedMissingDay != 0 {
			t.Fatalf("skipped_missing_day = %d, want 0 when Skip write fails", rep.SkippedMissingDay)
		}
		if len(rep.Errors) == 0 {
			t.Fatalf("expected error when Skip write fails, got none (report=%+v)", rep)
		}
		if pending, err := q.Pending(); err != nil || len(pending) != 1 {
			t.Fatalf("pending = %d err=%v, want 1 (must remain pending)", len(pending), err)
		}
	})

	t.Run("exec-bot-chat-skip-write-failure", func(t *testing.T) {
		hs, baseKB, q, items := setupExecutorStore(t, 1)
		it := items[0]
		baseKB.metas[it.Chat] = KBMeta{ID: it.Chat, Name: "Build Bot", Kind: "bot"}
		qPath := q.Queue().Log().Path()
		var restore func()
		kb := &hookKB{
			fakeKB: baseKB,
			onGetChatMeta: func(_ string) {
				if restore == nil {
					restore = breakQueueLog(t, qPath)
				}
			},
		}

		caller := &fakeCaller{failIfCalled: true}
		rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: admissionTestConfig(ModePilot, caller, &memorySink{})})
		if restore != nil {
			restore()
		}
		if err != nil {
			t.Fatalf("RunExecute: %v", err)
		}
		if rep.SkippedBotChat != 0 || rep.ModelCalls != 0 {
			t.Fatalf("report = %+v, want skipped_bot_chat=0 model_calls=0", rep)
		}
		if len(rep.Outcomes) != 1 || rep.Outcomes[0].Status != "error" {
			t.Fatalf("outcomes = %+v, want status=error when Skip write fails", rep.Outcomes)
		}
		if len(rep.Errors) == 0 {
			t.Fatalf("expected error when Skip write fails, got none")
		}
		if pending, err := q.Pending(); err != nil || len(pending) != 1 {
			t.Fatalf("pending = %d err=%v, want 1 (must remain pending)", len(pending), err)
		}
	})
}
