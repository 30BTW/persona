package codexqueue_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"pgregory.net/rapid"
)

func TestWithdrawalsMarkConsumedBlocksAndClearsWithdrawn(t *testing.T) {
	var w codexqueue.Withdrawals
	now := time.Unix(1_700_000_000, 0).UTC()

	// Case 1: MarkConsumed precedes a racy MarkWithdrawn (e.g. VerifyDeparture finishing after Send-now).
	w.NoteQueued("s1", "/h", "t1", "cid-steered", codexqueue.SourceWire, now)
	w.MarkConsumed("s1", "cid-steered", now.Add(time.Second))
	if w.MarkWithdrawn("s1", "cid-steered", now.Add(2*time.Second)) {
		t.Fatal("MarkWithdrawn recorded an item already marked consumed by Send-now")
	}
	if got := w.MergeWithdrawn("s1", map[string]time.Time{"cid-steered": now.Add(2 * time.Second)}, nil, now.Add(3*time.Second)); len(got) != 0 {
		t.Fatalf("MergeWithdrawn leaked consumed item: %v", got)
	}

	// Case 2: MarkWithdrawn lands just before MarkConsumed; MarkConsumed must clear the false withdrawal.
	w.NoteQueued("s2", "/h", "t2", "cid-race", codexqueue.SourceWire, now)
	if !w.MarkWithdrawn("s2", "cid-race", now.Add(time.Second)) {
		t.Fatal("expected initial MarkWithdrawn to record")
	}
	w.MarkConsumed("s2", "cid-race", now.Add(2*time.Second))
	if got := w.MergeWithdrawn("s2", nil, nil, now.Add(3*time.Second)); len(got) != 0 {
		t.Fatalf("MarkConsumed left stale withdrawn entry: %v", got)
	}
}

func TestVerifyDepartureFencesTokenAcrossCallbacks(t *testing.T) {
	var w codexqueue.Withdrawals
	now := time.Unix(1_700_000_000, 0).UTC()

	// Subcase A: MarkConsumed runs during hasMatchedLine; VerifyDeparture must NOT invoke onWithdraw.
	w.NoteQueued("s1", "/h", "t1", "cid-1", codexqueue.SourceWire, now)
	cands := w.ObserveSnapshot("s1", "/h", "t1", nil, codexqueue.SourceWire, true, now.Add(time.Second), time.Hour, nil)
	if len(cands) != 1 {
		t.Fatalf("expected 1 candidate, got %d", len(cands))
	}
	withdrawn := false
	w.VerifyDeparture(
		cands[0],
		[]time.Duration{0},
		func(string, string) (bool, bool, bool) { return false, false, true },
		func(codexqueue.Candidate) (bool, bool) { return false, true },
		func(string, string) bool {
			// Simulate Send-now consuming the item while hasMatchedLine executes.
			w.MarkConsumed("s1", "cid-1", now.Add(2*time.Second))
			return false
		},
		func(string, string, func(time.Time) bool) { withdrawn = true },
	)
	if withdrawn {
		t.Fatal("VerifyDeparture invoked onWithdraw after MarkConsumed invalidated pending token during hasMatchedLine")
	}

	// Subcase B: Item re-appears via NoteQueued during checkTranscript; returning inTranscript=true
	// from the stale verifier must NOT wipe the newly re-queued tracked item.
	w.NoteQueued("s2", "/h", "t2", "cid-2", codexqueue.SourceSQLite, now)
	cands = w.ObserveSnapshot("s2", "/h", "t2", nil, codexqueue.SourceSQLite, true, now.Add(time.Second), time.Hour, nil)
	if len(cands) != 1 {
		t.Fatalf("expected 1 candidate, got %d", len(cands))
	}
	w.VerifyDeparture(
		cands[0],
		[]time.Duration{0},
		func(string, string) (bool, bool, bool) {
			// A fresh queue entry supersedes the stale pending token.
			w.NoteQueued("s2", "/h", "t2", "cid-2", codexqueue.SourceSQLite, now.Add(2*time.Second))
			return true, false, true
		},
		func(codexqueue.Candidate) (bool, bool) { return false, true },
		nil,
		func(string, string, func(time.Time) bool) {},
	)
	// The newly re-queued entry must still be tracked, so vanishing in a later authoritative snapshot produces a candidate.
	next := w.ObserveSnapshot("s2", "/h", "t2", nil, codexqueue.SourceSQLite, true, now.Add(3*time.Second), time.Hour, nil)
	if len(next) != 1 || next[0].ClientMsgID() != "cid-2" {
		t.Fatalf("stale VerifyDeparture dropped tracking of a newly re-queued item; next candidates = %+v", next)
	}

	// Subcase C: NoteQueued runs AFTER VerifyDeparture enters onWithdraw but BEFORE commit;
	// the token fence must reject the stale commit and preserve the fresh queue entry.
	w.NoteQueued("s3", "/h", "t3", "cid-3", codexqueue.SourceWire, now)
	cands = w.ObserveSnapshot("s3", "/h", "t3", nil, codexqueue.SourceWire, true, now.Add(time.Second), time.Hour, nil)
	if len(cands) != 1 {
		t.Fatalf("expected 1 candidate, got %d", len(cands))
	}
	committed := false
	w.VerifyDeparture(
		cands[0],
		[]time.Duration{0},
		func(string, string) (bool, bool, bool) { return false, false, true },
		func(codexqueue.Candidate) (bool, bool) { return false, true },
		func(string, string) bool { return false },
		func(_, _ string, commit func(time.Time) bool) {
			// Concurrent retry/send requeues the same ID before the stale verifier commits.
			w.NoteQueued("s3", "/h", "t3", "cid-3", codexqueue.SourceWire, now.Add(2*time.Second))
			committed = commit(now.Add(2 * time.Second))
		},
	)
	if committed {
		t.Fatal("stale VerifyDeparture commit succeeded after concurrent NoteQueued")
	}
	if got := w.MergeWithdrawn("s3", nil, nil, now.Add(3*time.Second)); len(got) != 0 {
		t.Fatalf("stale VerifyDeparture recorded withdrawal after concurrent NoteQueued: %v", got)
	}
	next = w.ObserveSnapshot("s3", "/h", "t3", nil, codexqueue.SourceWire, true, now.Add(3*time.Second), time.Hour, nil)
	if len(next) != 1 || next[0].ClientMsgID() != "cid-3" {
		t.Fatalf("stale VerifyDeparture commit wiped newly re-queued tracking; next candidates = %+v", next)
	}
}

func TestRapidWithdrawalsConsumedInvariant(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var w codexqueue.Withdrawals
		base := time.Unix(1_700_000_000, 0).UTC()
		now := base
		consumed := false
		steps := rapid.IntRange(1, 20).Draw(rt, "steps")
		for range steps {
			now = now.Add(time.Second)
			op := rapid.IntRange(0, 5).Draw(rt, "op")
			switch op {
			case 0:
				w.NoteQueued("s1", "/h", "t1", "cid", codexqueue.SourceWire, now)
				consumed = false
			case 1:
				w.MarkConsumed("s1", "cid", now)
				consumed = true
			case 2:
				got := w.MarkWithdrawn("s1", "cid", now)
				if consumed && got {
					rt.Fatalf("MarkWithdrawn succeeded while item is freshly consumed")
				}
			case 3:
				merged := w.MergeWithdrawn("s1", map[string]time.Time{"cid": now}, nil, now)
				if consumed && len(merged) != 0 {
					rt.Fatalf("MergeWithdrawn returned %v while item is freshly consumed", merged)
				}
			case 4:
				// VerifyDeparture interrupted by NoteQueued right before commit must not commit or wipe fresh tracking.
				w.NoteQueued("s1", "/h", "t1", "cid", codexqueue.SourceWire, now)
				consumed = false
				cands := w.ObserveSnapshot("s1", "/h", "t1", nil, codexqueue.SourceWire, true, now, time.Hour, nil)
				if len(cands) != 1 {
					rt.Fatalf("expected 1 candidate, got %d", len(cands))
				}
				committed := false
				w.VerifyDeparture(
					cands[0],
					[]time.Duration{0},
					func(string, string) (bool, bool, bool) { return false, false, true },
					func(codexqueue.Candidate) (bool, bool) { return false, true },
					nil,
					func(_, _ string, commit func(time.Time) bool) {
						w.NoteQueued("s1", "/h", "t1", "cid", codexqueue.SourceWire, now)
						committed = commit(now)
					},
				)
				if committed {
					rt.Fatalf("stale verifier committed after concurrent NoteQueued")
				}
			case 5:
				// VerifyDeparture interrupted by MarkConsumed right before commit must not commit.
				w.NoteQueued("s1", "/h", "t1", "cid", codexqueue.SourceWire, now)
				cands := w.ObserveSnapshot("s1", "/h", "t1", nil, codexqueue.SourceWire, true, now, time.Hour, nil)
				if len(cands) != 1 {
					rt.Fatalf("expected 1 candidate, got %d", len(cands))
				}
				committed := false
				w.VerifyDeparture(
					cands[0],
					[]time.Duration{0},
					func(string, string) (bool, bool, bool) { return false, false, true },
					func(codexqueue.Candidate) (bool, bool) { return false, true },
					nil,
					func(_, _ string, commit func(time.Time) bool) {
						w.MarkConsumed("s1", "cid", now)
						consumed = true
						committed = commit(now)
					},
				)
				if committed {
					rt.Fatalf("stale verifier committed after concurrent MarkConsumed")
				}
			}
		}
	})
}
