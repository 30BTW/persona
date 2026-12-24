package taskapp

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestTurnSince(t *testing.T) {
	since := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	text := func(at time.Time) proto.Item {
		return proto.Item{ID: "a", Role: "assistant", Kind: proto.KindText, Text: "half done", TS: at}
	}
	stopped := func(at time.Time) proto.Item {
		return proto.Item{ID: "n", Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice, TS: at}
	}
	ended := func(at time.Time) proto.Item { return proto.Item{ID: "d", Kind: "turn_duration", TS: at} }
	type got struct{ written, ended, interrupted bool }
	for _, tc := range []struct {
		name  string
		items []proto.Item
		want  got
	}{
		{"stopped in the round", []proto.Item{text(since.Add(time.Second)), stopped(since.Add(2 * time.Second))}, got{true, true, true}},
		{"stopped within the clock's second", []proto.Item{stopped(since.Add(-500 * time.Millisecond))}, got{false, true, true}},
		{"ended natively in the round", []proto.Item{text(since.Add(time.Second)), ended(since.Add(2 * time.Second))}, got{true, true, false}},
		{"written in the round, no end", []proto.Item{text(since.Add(time.Second))}, got{true, false, false}},
		{"stopped in an earlier round", []proto.Item{text(since.Add(-time.Minute)), stopped(since.Add(-30 * time.Second))}, got{}},
		{"ended in an earlier round", []proto.Item{text(since.Add(-time.Minute)), ended(since.Add(-30 * time.Second))}, got{}},
		{"nothing written", nil, got{}},
		{"only the round's prompt, then the runtime was lost", []proto.Item{{ID: "u", Role: "user", Kind: proto.KindText, Text: "Fix it", TS: since}}, got{}},
		{"an end without an id", []proto.Item{text(since.Add(time.Second)), {Kind: "turn_duration", TS: since.Add(2 * time.Second)}}, got{true, true, false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var g got
			g.written, g.ended, g.interrupted = TurnSince(tc.items, since)
			if g != tc.want {
				t.Fatalf("TurnSince = %+v, want %+v", g, tc.want)
			}
		})
	}
}

func TestResumedRoundStop(t *testing.T) {
	since := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	before := since.Add(-time.Minute)
	stoppedTurn := []proto.Item{{ID: "n", Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice, TS: since.Add(time.Second)}}
	earlierEnd := []proto.Item{{ID: "d", Kind: "turn_duration", TS: before}}
	type worker struct {
		title    string
		released *time.Time
		items    []proto.Item
		readable bool
		rowAt    time.Time // the hub's row of it was last updated then; zero: no row
	}
	stop := func(ledger bool, ws []worker) (RoundStop, int) {
		reads := 0
		find := func(sid string) worker {
			for _, w := range ws {
				if w.title == sid {
					return w
				}
			}
			return worker{}
		}
		got := ResumedRoundStop(t.Context(), ledger, ws, func(w worker) (string, string, *time.Time) {
			return "box", w.title, w.released
		}, func(_ context.Context, _, sid string) ([]proto.Item, bool) {
			reads++
			w := find(sid)
			return w.items, w.readable
		}, func(_, sid string) (proto.Session, bool, error) {
			w := find(sid)
			return proto.Session{SessionID: sid, UpdatedAt: w.rowAt}, !w.rowAt.IsZero(), nil
		}, since)
		return got, reads
	}

	// #38776: the runtime was lost before round 2 wrote anything; its transcript reads and ends before resumed_at.
	if got, _ := stop(false, []worker{{title: "Worker", items: earlierEnd, readable: true}}); got.Refuses() {
		t.Fatalf("a round that wrote nothing refused: %q", got.reason())
	}
	if got, reads := stop(true, []worker{{title: "Worker", readable: false}}); !got.interrupted || reads != 0 {
		t.Fatalf("the ledger's interruption = %+v after %d reads, want interrupted with no read", got, reads)
	}
	got, _ := stop(false, []worker{{title: "Parent", items: earlierEnd, readable: true}, {title: "Child", items: stoppedTurn, readable: true}})
	if !got.interrupted || !strings.Contains(got.reason(), "interrupted") {
		t.Fatalf("a child stopped in the round = %+v", got)
	}
	openTurn := []proto.Item{{ID: "a", Role: "assistant", Kind: proto.KindText, Text: "still working", TS: since.Add(time.Second)}}
	got, _ = stop(false, []worker{{title: "Parent", items: earlierEnd, readable: true}, {title: "Child", items: openTurn, readable: true}})
	if got.interrupted || !strings.Contains(got.reason(), "box / Child stopped in the middle of its turn") {
		t.Fatalf("a child whose turn in the round has no end = %+v (%q)", got, got.reason())
	}
	for _, rowAt := range []time.Time{{}, since.Add(time.Second), since.Add(-time.Second)} { // no row, updated in the round, within the clock's second
		got, _ = stop(false, []worker{{title: "Parent", items: earlierEnd, readable: true}, {title: "Away worker", readable: false, rowAt: rowAt}})
		if got.interrupted || !strings.Contains(got.reason(), "could not read the transcript of box / Away worker") {
			t.Fatalf("an unreadable worker whose row is at %v = %+v (%q), want unread naming it", rowAt, got, got.reason())
		}
	}
	// An earlier round's worker whose computer went offline before this round began (the hub's row of it is older than
	// the round) does not hold the round that another worker ran and ended.
	ranAgain := []proto.Item{{ID: "a", Role: "assistant", Kind: proto.KindText, Text: "done", TS: since.Add(time.Second)}, {ID: "d", Kind: "turn_duration", TS: since.Add(2 * time.Second)}}
	if got, _ := stop(false, []worker{{title: "Offline child", readable: false, rowAt: before}, {title: "New worker", items: ranAgain, readable: true}}); got.Refuses() {
		t.Fatalf("a worker offline since before the round held it: %q", got.reason())
	}
	// A worker released before the round is not read: it never worked in it.
	if got, reads := stop(false, []worker{{title: "Round 1 helper", released: &before, readable: false}, {title: "Worker", items: earlierEnd, readable: true}}); got.Refuses() || reads != 1 {
		t.Fatalf("a worker released before the round = %+v after %d reads", got, reads)
	}
	many := make([]worker, MaxRoundReads+1)
	for i := range many {
		many[i] = worker{title: "Worker", items: earlierEnd, readable: true}
	}
	if got, reads := stop(false, many); !strings.Contains(got.reason(), "more than") || reads != MaxRoundReads {
		t.Fatalf("%d workers = %+v after %d reads, want unread after %d", len(many), got, reads, MaxRoundReads)
	}
}

// A round that refuses never gets a stop proof, with linked agents proven stopped or with none left; one that does not
// keeps #38776's proof.
func TestReviewResumedStopsRefusesARound(t *testing.T) {
	rows := []proto.Session{{SessionID: "old", Status: proto.StatusOffline, SourceKind: "codex_history"}}
	check := func(active int, refuses bool) func() bool {
		return ReviewResumedStops(t.Context(), 1, active, false, false, false, func() bool { return refuses },
			func(int) (string, string) { return "box", "old" },
			func(context.Context, string) ([]proto.Session, map[string]bool, bool, error) {
				return rows, nil, true, nil
			},
			func(string, string) (proto.Session, bool, error) { return proto.Session{}, false, nil },
			func(string) bool { return true }, func(string) (uint64, time.Time) { return 1, time.Time{} },
			func(string) int { return 0 }, func(proto.Session) bool { return false })
	}
	for _, active := range []int{0, 1} {
		if proof := check(active, false); proof == nil || !proof() {
			t.Fatalf("active=%d: a round that does not refuse must stay reviewable on the stop proof", active)
		}
		if check(active, true) != nil {
			t.Fatalf("active=%d: a refusing round stood on an earlier round's end", active)
		}
	}
}
