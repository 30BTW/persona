//go:build !assistant_shard || assistant_todo

package assistant

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// TestTodoCountRevisionFencesClockExpiredBoardPostgres is the regression for issue #18901. A clock-driven projection
// boundary (a seen completed external run aging out of the pending-review window after 24h) changes the board
// totals without any todo write; the count revision must change so a client holding the stale base cannot apply a
// delta computed against the new projection. The write receipt's base revision names the current-clock full board.
//
// Runs only with PERSONA_TEST_DATABASE_URL (the same Postgres fixture as the other topology tests; scripts/test-server.sh
// provides it on the hub/dev machine).
func TestTodoCountRevisionFencesClockExpiredBoardPostgres(t *testing.T) {
	e, _ := topologyPostgres(t)
	clock := todoViewClock(e)
	external := e.create("Check the release job")
	other := e.create("Write the notes")
	extPath := "/api/v1/todos/" + external.ID

	// A seen completed external run that is still inside the just-finished window lands in Pending review.
	e.must(http.MethodPut, extPath+"/seen", "")
	at := clock.Now().UTC().Add(-time.Minute)
	e.must(http.MethodPut, extPath+"/external-run", externalRunBody("workflow", "run-1", assistantwire.TodoExternalRunStatusRunning, at))
	e.must(http.MethodPut, extPath+"/external-run", externalRunBody("workflow", "run-1", assistantwire.TodoExternalRunStatusDone, at.Add(time.Second)))
	e.must(http.MethodPut, extPath+"/seen", "")

	before := readTodoBoardForTest(t, e)
	if before.Board == nil || before.Board.Counts.PendingReview != 1 || before.Board.Counts.Todo != 1 || before.CountRevision == "" {
		t.Fatalf("fixture did not produce the T0 pending-review board: counts=%+v rev=%q", before.Board.Counts, before.CountRevision)
	}
	r0 := before.CountRevision
	writes := e.s.trevision.writes.Load()

	// Advance the view clock past the 24h just-finished window. The row reclassifies to Todo using the clock alone.
	clock.advance(25 * time.Hour)
	afterClock := readTodoBoardForTest(t, e)
	if afterClock.Board == nil {
		t.Fatal("missing T1 board")
	}
	if afterClock.Board.Counts.PendingReview != 0 || afterClock.Board.Counts.Todo != 2 {
		t.Fatalf("clock boundary did not move the external row: %+v", afterClock.Board.Counts)
	}
	if e.s.trevision.writes.Load() != writes {
		t.Fatalf("clock advance must not bump the write counter: before=%d after=%d", writes, e.s.trevision.writes.Load())
	}
	r1 := afterClock.CountRevision
	if r1 == "" || r1 == r0 {
		t.Fatalf("a clock-driven count change must produce a distinct count revision: r0=%q r1=%q", r0, r1)
	}
	// Stable reads at the same clock keep the same revision.
	if again := readTodoBoardForTest(t, e); again.CountRevision != r1 {
		t.Fatalf("stable read changed revision: %q vs %q", r1, again.CountRevision)
	}

	// PATCH the unrelated todo done. The bounded delta covers only that row; the base revision must name the
	// current-clock full board (R1), not the stale T0 revision (R0).
	resp := e.must(http.MethodPatch, "/api/v1/todos/"+other.ID, `{"done":true}`)
	var write todoWriteResponse
	if err := json.Unmarshal(resp.Body.Bytes(), &write); err != nil {
		t.Fatal(err)
	}
	if write.Counts == nil {
		t.Fatalf("write should return a bounded count delta: %+v", write)
	}
	wantDelta := assistantwire.TodoBoardCounts{Todo: -1, Done: 1, OpenTotal: -1}
	if *write.Counts != wantDelta {
		t.Fatalf("bounded delta = %+v, want %+v", *write.Counts, wantDelta)
	}
	if write.BaseCountRevision != r1 {
		t.Fatalf("BaseCountRevision = %q, want current-clock R1 %q (stale R0=%q)", write.BaseCountRevision, r1, r0)
	}
	if write.BaseCountRevision == r0 {
		t.Fatal("write base still names the expired T0 revision")
	}

	final := readTodoBoardForTest(t, e)
	if final.Board == nil {
		t.Fatal("missing final board")
	}
	// The post-write revision names the final full board and matches the write receipt's count revision.
	if write.CountRevision == "" || write.CountRevision != final.CountRevision {
		t.Fatalf("CountRevision = %q, want final GET revision %q", write.CountRevision, final.CountRevision)
	}
	wantFinal := assistantwire.TodoBoardCounts{PendingReview: 0, Todo: 1, Done: 1, OpenTotal: 1}
	if final.Board.Counts != wantFinal {
		t.Fatalf("final board counts = %+v, want %+v", final.Board.Counts, wantFinal)
	}

	// Applying the bounded delta to the STALE T0 snapshot would produce the wrong totals; the distinct revision
	// forces the client's base-mismatch refresh path instead.
	staleApplied := addBoardCounts(before.Board.Counts, *write.Counts)
	if staleApplied == final.Board.Counts {
		t.Fatalf("stale-base delta unexpectedly matches the final board: %+v", staleApplied)
	}
}

// TestTodoCountRevisionFingerprintStableAndDistinct is the store-agnostic unit guard for the count segment: the same
// totals mint the same revision, different totals mint different revisions, and the instance/writes/settings prefix
// is preserved.
func TestTodoCountRevisionFingerprintStableAndDistinct(t *testing.T) {
	e := newTodoEnv(t, &memStore{})
	setTodosV2Enabled(t, e.s, true)
	cfg, _ := e.s.settingsLastGood(t.Context())
	c1 := assistantwire.TodoBoardCounts{PendingReview: 1, Todo: 1, OpenTotal: 2}
	c2 := assistantwire.TodoBoardCounts{PendingReview: 0, Todo: 2, OpenTotal: 2}
	rA := e.s.todoCountRevision(7, cfg, c1)
	rA2 := e.s.todoCountRevision(7, cfg, c1)
	rB := e.s.todoCountRevision(7, cfg, c2)
	rWrite := e.s.todoCountRevision(8, cfg, c2)
	if rA != rA2 {
		t.Fatalf("same counts must be stable: %q vs %q", rA, rA2)
	}
	if rA == rB {
		t.Fatalf("different counts must differ: %q", rA)
	}
	if rB == rWrite {
		t.Fatalf("different write counters must differ: %q", rB)
	}
	// Four opaque segments: instance.writes.settings.counts.
	if got := len(splitRevisionSegments(rA)); got != 4 {
		t.Fatalf("revision %q has %d segments, want 4", rA, got)
	}
}

func addBoardCounts(a, b assistantwire.TodoBoardCounts) assistantwire.TodoBoardCounts {
	return assistantwire.TodoBoardCounts{
		NeedsYou:      a.NeedsYou + b.NeedsYou,
		CanWait:       a.CanWait + b.CanWait,
		InProgress:    a.InProgress + b.InProgress,
		PendingReview: a.PendingReview + b.PendingReview,
		Waiting:       a.Waiting + b.Waiting,
		Todo:          a.Todo + b.Todo,
		Someday:       a.Someday + b.Someday,
		Done:          a.Done + b.Done,
		Cancelled:     a.Cancelled + b.Cancelled,
		OpenTotal:     a.OpenTotal + b.OpenTotal,
	}
}

func splitRevisionSegments(r string) []string {
	var out []string
	start := 0
	for i := 0; i < len(r); i++ {
		if r[i] == '.' {
			out = append(out, r[start:i])
			start = i + 1
		}
	}
	return append(out, r[start:])
}
