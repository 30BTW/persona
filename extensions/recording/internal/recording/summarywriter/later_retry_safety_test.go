package summarywriter_test

import (
	"bytes"
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/kbport"
	sw "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/summarywriter"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// barrierCommitStore wraps fakeStore and synchronizes two callers entering
// Commit so concurrent saveMinutes executions overlap deterministically.
type barrierCommitStore struct {
	*fakeStore
	gate    atomic.Bool
	arrived atomic.Int32
	ready   chan struct{}
}

func (s *barrierCommitStore) Commit(ctx context.Context, c kbdoc.Commit) (kbdoc.CommitReceipt, error) {
	if s.gate.Load() {
		if s.arrived.Add(1) == 2 {
			close(s.ready)
		} else {
			select {
			case <-s.ready:
			case <-ctx.Done():
				return kbdoc.CommitReceipt{}, ctx.Err()
			}
		}
	}
	return s.fakeStore.Commit(ctx, c)
}

func (s *barrierCommitStore) CommitWithAux(ctx context.Context, c kbdoc.Commit, aux []kbport.AuxChange) (kbdoc.CommitReceipt, error) {
	if s.gate.Load() {
		if s.arrived.Add(1) == 2 {
			close(s.ready)
		} else {
			select {
			case <-s.ready:
			case <-ctx.Done():
				return kbdoc.CommitReceipt{}, ctx.Err()
			}
		}
	}
	return s.fakeStore.CommitWithAux(ctx, c, aux)
}

func seedPhoneThenHubMeeting(t *testing.T, st *fakeStore) {
	t.Helper()
	seedMeeting(t, st, testRecID, func(m map[string]any) { m["duration"], m["language"] = 150, "en" })
	var segs []map[string]any
	for i := range 5 {
		segs = append(segs, map[string]any{"start": 30 * i, "end": 30*i + 30, "text": "Ada and Bo on item", "source": "device"})
	}
	rawSegs, err := json.Marshal(segs)
	if err != nil {
		t.Fatal(err)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.domains[testRecID].parts[kbdoc.DocSegments] = rawSegs
	// Initially phone transcription only (no hub mode), so speakerSupported() is false.
	st.domains[testRecID].parts[kbdoc.DocMeeting] = []byte(`{"transcription": {"mode": "phone", "state": "final"}}`)
}

// enableHubTranscription upgrades the recording to hub transcription while
// preserving the existing transcript segments and touching DocMeta so
// concurrent commits observe a base_revision change (CAS conflict).
func enableHubTranscription(st *fakeStore) error {
	st.mu.Lock()
	rev := st.domains[testRecID].rev
	metaRaw := append([]byte(nil), st.domains[testRecID].parts[kbdoc.DocMeta]...)
	st.mu.Unlock()
	_, err := st.Commit(context.Background(), kbdoc.Commit{
		DomainID:     testRecID,
		BaseRevision: rev,
		Docs: []kbdoc.DocPart{
			{Kind: kbdoc.DocMeta, Content: metaRaw},
			{Kind: kbdoc.DocMeeting, Content: []byte(`{"transcription": {"mode": "hub", "state": "final"}}`)},
		},
	})
	return err
}

// TestLaterMadeConcurrentRetryRace verifies that concurrent retries reusing
// cached madeMinutes from laterTries do not race on made.from or made.doc.
func TestLaterMadeConcurrentRetryRace(t *testing.T) {
	base := newFakeStore()
	st := &barrierCommitStore{fakeStore: base, ready: make(chan struct{})}
	model := newFakeModel()
	model.setResponse(sw.PurposeMeetingMinutes, disputeAnswer("S1", "S2"))
	var clockMu sync.Mutex
	now := fixedNow
	svc := sw.New(st, model,
		sw.WithClock(func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}),
		sw.WithCASAttempts(20),
	)
	seedMeeting(t, base, testRecID, nil)
	seedSpeakers(t, base, nil)

	// Fail the first save so laterTries caches the generated minutes.
	base.refuse = func(kbdoc.Commit) error {
		return &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "transient store failure"}
	}
	if _, err := svc.WriteMinutes(t.Context(), 1); err == nil {
		t.Fatal("first WriteMinutes unexpectedly succeeded")
	}
	if got := len(model.Calls()); got != 1 {
		t.Fatalf("model calls = %d, want 1", got)
	}

	// Recover the store, advance past backoff, and overlap two concurrent retries.
	base.refuse = nil
	clockMu.Lock()
	now = fixedNow.Add(5 * time.Minute)
	clockMu.Unlock()
	st.gate.Store(true)

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := svc.WriteMinutes(t.Context(), 1); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent WriteMinutes retry failed: %v", err)
	}
	if got := len(model.Calls()); got != 1 {
		t.Fatalf("model calls after concurrent retries = %d, want 1", got)
	}
	if state := base.meta(testRecID)["minutes_state"]; state != "ready" {
		t.Fatalf("minutes_state = %v, want ready", state)
	}
}

// TestSaveMinutesRetryPreservesDebateSpansAfterUnavailableSpeakers verifies that
// an attempt where speakers are not yet possible does not destroy debate spans
// on cached/retried minutes when a CAS retry or laterTries retry runs after
// hub transcription and speakers become available.
func TestSaveMinutesRetryPreservesDebateSpansAfterUnavailableSpeakers(t *testing.T) {
	t.Run("cas_retry", func(t *testing.T) {
		st := &speakerStore{fakeStore: newFakeStore(), t: t}
		seedPhoneThenHubMeeting(t, st.fakeStore)
		model := newFakeModel()
		model.setResponse(sw.PurposeMeetingMinutes, disputeAnswer("", ""))
		told := &fakeNotifier{}
		clock := func() time.Time { return fixedNow }
		docs, summaries := sw.NewWithDocs(st, model,
			[]docwriter.Option{docwriter.WithClock(clock)},
			sw.WithClock(clock),
			sw.WithNotifier(sw.Notifier{OnMinutesWritten: told.onMinutesWritten, OnMinutesFailed: told.onMinutesFailed}),
		)
		m := &speakerMeeting{T: t, st: st, model: model, told: told, docs: docs, summaries: summaries}

		// Between attempt 0 (where mode=phone -> !sp.Possible()) and its commit,
		// hub transcription and speaker turns arrive, forcing a CAS retry.
		st.before = func() {
			if err := enableHubTranscription(st.fakeStore); err != nil {
				t.Errorf("enable hub transcription: %v", err)
				return
			}
			m.hears("hub-final", "a", "a", "a", "b", "b")
			m.edits(name("s1", "Ada"))
		}
		m.writes()
		m.holds("cas retry after speakers became available", [2]string{" (Ada)", " (Speaker 2)"}, storedPosition{"s1", false}, storedPosition{"s2", false})
		if raw := st.partBytes(testRecID, kbdoc.DocMinutes); !bytes.Contains(raw, []byte(`"span"`)) {
			t.Fatalf("persisted minutes lost debate spans after CAS retry:\n%s", raw)
		}
	})

	t.Run("later_tries_retry", func(t *testing.T) {
		st := &speakerStore{fakeStore: newFakeStore(), t: t}
		seedPhoneThenHubMeeting(t, st.fakeStore)
		model := newFakeModel()
		model.setResponse(sw.PurposeMeetingMinutes, disputeAnswer("", ""))
		told := &fakeNotifier{}
		now := fixedNow
		docs, summaries := sw.NewWithDocs(st, model,
			[]docwriter.Option{docwriter.WithClock(func() time.Time { return now })},
			sw.WithClock(func() time.Time { return now }),
			sw.WithNotifier(sw.Notifier{OnMinutesWritten: told.onMinutesWritten, OnMinutesFailed: told.onMinutesFailed}),
		)
		m := &speakerMeeting{T: t, st: st, model: model, told: told, docs: docs, summaries: summaries}

		// Initial attempt fails transiently while mode=phone (!sp.Possible()).
		st.refuse = func(kbdoc.Commit) error {
			return &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "disk full"}
		}
		if _, err := summaries.WriteMinutes(t.Context(), 1); err == nil {
			t.Fatal("first WriteMinutes unexpectedly succeeded")
		}
		if got := len(model.Calls()); got != 1 {
			t.Fatalf("model calls = %d, want 1", got)
		}

		// Store recovers; hub mode + speaker turns arrive with identical transcript text.
		st.refuse = nil
		if err := enableHubTranscription(st.fakeStore); err != nil {
			t.Fatalf("enable hub transcription: %v", err)
		}
		m.hears("hub-final", "a", "a", "a", "b", "b")
		m.edits(name("s1", "Ada"))

		now = fixedNow.Add(5 * time.Minute)
		m.writes()

		if got := len(model.Calls()); got != 1 {
			t.Fatalf("model calls after retry = %d, want 1", got)
		}
		m.holds("laterTries retry after speakers became available", [2]string{" (Ada)", " (Speaker 2)"}, storedPosition{"s1", false}, storedPosition{"s2", false})
		if raw := st.partBytes(testRecID, kbdoc.DocMinutes); !bytes.Contains(raw, []byte(`"span"`)) {
			t.Fatalf("persisted minutes lost debate spans after laterTries retry:\n%s", raw)
		}
	})
}

// TestKeptMinutesSameTextRevisionUpdatesEventAndResult verifies that when
// laterTries reuses cached minutes for a newer revision with identical transcript
// text, OnMinutesWritten reports the adopted revision instead of the stale one.
func TestKeptMinutesSameTextRevisionUpdatesEventAndResult(t *testing.T) {
	st, model, note := newFakeStore(), newFakeModel(), &fakeNotifier{}
	model.setResponse(sw.PurposeMeetingMinutes, validMinutesAnswer)
	now := fixedNow
	svc := newTestService(t, st, model, note, sw.WithClock(func() time.Time { return now }))
	seedMeeting(t, st, testRecID, nil)

	st.refuse = func(kbdoc.Commit) error {
		return &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "disk full"}
	}
	if _, err := svc.WriteMinutes(t.Context(), 1); err == nil {
		t.Fatal("first WriteMinutes unexpectedly succeeded")
	}
	st.refuse = nil

	// Bump recording revision from 1 to 4 without changing transcript segments.
	snap, err := st.ReadSnapshot(t.Context(), testRecID, kbdoc.DocMeta)
	if err != nil {
		t.Fatal(err)
	}
	var docs []kbdoc.DocPart
	for _, p := range snap.Parts {
		if p.Kind == kbdoc.DocMeta {
			p.Content = bytes.Replace(p.Content, []byte(`"revision": 1`), []byte(`"revision": 4`), 1)
		}
		docs = append(docs, p)
	}
	if _, err := st.Commit(t.Context(), kbdoc.Commit{DomainID: testRecID, BaseRevision: snap.Revision, Docs: docs}); err != nil {
		t.Fatal(err)
	}

	now = fixedNow.Add(5 * time.Minute)
	if n, err := svc.WriteMinutes(t.Context(), 1); n != 1 || err != nil {
		t.Fatalf("WriteMinutes retry: n=%d err=%v", n, err)
	}
	if got := len(model.Calls()); got != 1 {
		t.Fatalf("model calls = %d, want 1", got)
	}
	if len(note.minutesWritten) != 1 {
		t.Fatalf("OnMinutesWritten count = %d, want 1", len(note.minutesWritten))
	}
	if got := note.minutesWritten[0].Revision; got != 4 {
		t.Fatalf("OnMinutesWritten.Revision = %d, want 4", got)
	}
}

// TestLaterMadeRetryProperty checks across bounded randomized retry sequences
// that cached madeMinutes survive transient failures, speaker availability
// transitions, and same-text revision bumps without extra model calls, lost
// debate spans, or stale notification revisions.
func TestLaterMadeRetryProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		failRounds := rapid.IntRange(1, 3).Draw(rt, "fail_rounds")
		revBumps := rapid.SliceOfN(rapid.Int64Range(0, 3), failRounds, failRounds).Draw(rt, "rev_bumps")
		speakersOnRetry := rapid.Bool().Draw(rt, "speakers_on_retry")

		st := &speakerStore{fakeStore: newFakeStore(), t: t}
		seedPhoneThenHubMeeting(t, st.fakeStore)

		model := newFakeModel()
		model.setResponse(sw.PurposeMeetingMinutes, disputeAnswer("", ""))
		note := &fakeNotifier{}
		now := fixedNow
		docs, svc := sw.NewWithDocs(st, model,
			[]docwriter.Option{docwriter.WithClock(func() time.Time { return now })},
			sw.WithClock(func() time.Time { return now }),
			sw.WithNotifier(sw.Notifier{OnMinutesWritten: note.onMinutesWritten, OnMinutesFailed: note.onMinutesFailed}),
		)

		currentRev := int64(1)
		for i := range failRounds {
			st.refuse = func(kbdoc.Commit) error {
				return &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "disk full"}
			}
			_, _ = svc.WriteMinutes(context.Background(), 1)
			st.refuse = nil

			if revBumps[i] > 0 {
				nextRev := currentRev + revBumps[i]
				meta := st.meta(testRecID)
				meta["revision"] = nextRev
				raw, err := json.Marshal(meta)
				if err != nil {
					rt.Fatalf("marshal meta: %v", err)
				}
				if _, err := st.Commit(context.Background(), kbdoc.Commit{
					DomainID:     testRecID,
					BaseRevision: st.revision(testRecID),
					Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: raw}},
				}); err != nil {
					rt.Fatalf("bump revision: %v", err)
				}
				currentRev = nextRev
			}
			now = now.Add(20 * time.Minute)
		}

		if speakersOnRetry {
			if err := enableHubTranscription(st.fakeStore); err != nil {
				rt.Fatalf("enable hub transcription: %v", err)
			}
			if _, err := docs.ImportSpeakerTurns(context.Background(), testRecID, docwriter.SpeakerTurnsImportRequest{
				Run: "retry", Engine: "e", Source: "hub", Covered: [][2]float64{{0, 150}},
				Turns: []docwriter.RawSpeakerTurn{
					{Start: 0, End: 90, Cluster: "a"},
					{Start: 90, End: 150, Cluster: "b"},
				},
			}); err != nil {
				rt.Fatalf("import turns: %v", err)
			}
		}

		n, err := svc.WriteMinutes(context.Background(), 1)
		if err != nil || n != 1 {
			rt.Fatalf("final WriteMinutes: n=%d err=%v", n, err)
		}
		if got := len(model.Calls()); got != 1 {
			rt.Fatalf("model calls = %d, want 1", got)
		}
		if len(note.minutesWritten) != 1 || note.minutesWritten[0].Revision != currentRev {
			rt.Fatalf("OnMinutesWritten = %+v, want single event with Revision=%d", note.minutesWritten, currentRev)
		}
		var doc struct {
			Debates []struct {
				Positions []storedPosition `json:"positions"`
			} `json:"debates"`
		}
		raw := st.partBytes(testRecID, kbdoc.DocMinutes)
		if err := json.Unmarshal(raw, &doc); err != nil || len(doc.Debates) != 1 || len(doc.Debates[0].Positions) != 2 {
			rt.Fatalf("unexpected persisted minutes: %v\n%s", err, raw)
		}
		if speakersOnRetry {
			if doc.Debates[0].Positions[0] != (storedPosition{"s1", false}) || doc.Debates[0].Positions[1] != (storedPosition{"s2", false}) {
				rt.Fatalf("positions = %+v, want s1 and s2", doc.Debates[0].Positions)
			}
		} else {
			if doc.Debates[0].Positions[0] != (storedPosition{}) || doc.Debates[0].Positions[1] != (storedPosition{}) {
				rt.Fatalf("positions = %+v, want empty when speakers stay unavailable", doc.Debates[0].Positions)
			}
		}
	})
}
