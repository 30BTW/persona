package supervisequeue

import (
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestJudgedStopSourceNeedsUniqueWorkEvidence(t *testing.T) {
	work := time.Unix(1, 0).UTC()
	key := work.Format(time.RFC3339Nano)
	a, b := [2]string{"1", "a"}, [2]string{"2", "b"}
	turn := NewNoticeTurn(a, work, work.Add(time.Minute), true)
	for _, tc := range []struct {
		name       string
		turn       NoticeTurn
		key        string
		explicit   [2]string
		want       [2]string
		joinedWork bool
	}{
		{"matching work", turn, key, [2]string{}, a, true},
		{"matching records agree", turn.WithStopReceipt(key, a), key, [2]string{}, a, true},
		{"matching records conflict", turn.WithStopReceipt(key, b), key, [2]string{}, [2]string{}, false},
		{"no work matches", turn, "other work", [2]string{}, [2]string{}, false},
		{"partial record conflicts", turn.WithStopReceipt(key, [2]string{b[0], ""}), key, [2]string{}, [2]string{}, false},
		{"explicit source survives conflicting work", turn, key, b, b, false},
		{"new work leaves explicit source intact", turn.WithJudgedWork(work.Add(time.Second)), key, a, a, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			machine, session, matched := tc.turn.StopSource(tc.key, tc.explicit[0], tc.explicit[1], true)
			if got := [2]string{machine, session}; got != tc.want || (!matched.IsZero()) != tc.joinedWork {
				t.Fatalf("source %v with work %s, want %v with work present=%t", got, matched, tc.want, tc.joinedWork)
			}
		})
	}
}

func TestReportWorkRequiresItsWholeRangeInOneTurn(t *testing.T) {
	work := time.Unix(1, 0)
	report := work.Add(time.Second)
	end := report.Add(time.Second)
	turn := NewNoticeTurn([2]string{"1", "a"}, work, end, true)
	if got := turn.ReportWork("1", "a", report, end); !got.Equal(work) {
		t.Fatalf("verified report has work %s, want %s", got, work)
	}
	for _, got := range []time.Time{
		turn.ReportWork("2", "a", report, report),
		turn.ReportWork("1", "b", report, report),
		turn.ReportWork("1", "a", time.Time{}, report),
		turn.ReportWork("1", "a", work.Add(-time.Second), report),
		turn.ReportWork("1", "a", report, end.Add(time.Second)),
	} {
		if !got.IsZero() {
			t.Fatalf("unverified report was bound to %s", got)
		}
	}
}

func TestNoticeSessionUsesNamedSourceRegardlessOfUpdateOrder(t *testing.T) {
	updated := time.Unix(1, 0)
	rows := []proto.Session{{MachineID: "1", SessionID: "a"}, {MachineID: "2", SessionID: "b"}}
	canonical := func(id string) string { return id }
	for i := range rows {
		rows[i].UpdatedAt, rows[1-i].UpdatedAt = updated, updated.Add(time.Second)
		want := rows[i]
		if got := SessionForNotice(rows, want.MachineID, want.SessionID, canonical, false); got.SessionID != want.SessionID || got.MachineID != want.MachineID {
			t.Fatalf("got %s/%s, want %s/%s", got.MachineID, got.SessionID, want.MachineID, want.SessionID)
		}
	}
	if got := SessionForNotice(rows, "", "", canonical, false); got.SessionID != "" {
		t.Fatalf("missing source was attributed to %s", got.SessionID)
	}
}

func TestRapidResolveStopSourceNeverGuesses(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		work := time.Unix(rapid.Int64Range(1, 1000000).Draw(rt, "work"), 0).UTC()
		machine := strconv.Itoa(rapid.IntRange(1, 100).Draw(rt, "machine"))
		a, b := [2]string{machine, "a"}, [2]string{machine, "b"}
		key := work.Format(time.RFC3339Nano)
		turn := NewNoticeTurn(a, work, work.Add(time.Second), true)
		matches := rapid.Bool().Draw(rt, "matches")
		if !matches {
			key = "different work"
		}
		conflicts := rapid.Bool().Draw(rt, "conflicts")
		if conflicts {
			turn = turn.WithStopReceipt(work.Format(time.RFC3339Nano), b)
		}
		machine, session, bound := turn.StopSource(key, "", "", true)
		if matches && !conflicts {
			if [2]string{machine, session} != a || !bound.Equal(work) {
				rt.Fatalf("unique source or key not preserved: %s/%s (%s)", machine, session, bound)
			}
		} else if machine != "" || session != "" || !bound.IsZero() {
			rt.Fatalf("unproven source claimed: %s/%s (%s)", machine, session, bound)
		}
	})
}
