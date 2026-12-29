package supervisequeue

import (
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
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

func TestRapidSnapshottedJudgedStopPreservesSourceAndSiblingAcrossLedgerAdvance(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		agentCount := rapid.IntRange(2, 5).Draw(rt, "agentCount")
		agents := make([][2]string, agentCount)
		for i := range agentCount {
			agents[i] = [2]string{"m-" + strconv.Itoa(i%2+1), "sess-" + strconv.Itoa(i+1)}
		}
		stopIdx := rapid.IntRange(0, agentCount-1).Draw(rt, "stopIdx")
		stopOwner := agents[stopIdx]

		workStart := time.Unix(rapid.Int64Range(1000, 100000).Draw(rt, "workStart"), 0).UTC()
		reportAt := workStart.Add(time.Duration(rapid.IntRange(1, 30).Draw(rt, "reportOffsetSec")) * time.Second)
		turnEnd := reportAt.Add(time.Duration(rapid.IntRange(1, 30).Draw(rt, "endOffsetSec")) * time.Second)
		admittedAt := turnEnd.Add(time.Second)

		stopKey := workStart.Format(time.RFC3339Nano)
		reportKey := reportAt.Format(time.RFC3339Nano)

		endedTurn := NewNoticeTurn(stopOwner, workStart, turnEnd, true)
		snapMachine, snapSession, snapWork := endedTurn.StopSource(stopKey, "", "", true)
		if [2]string{snapMachine, snapSession} != stopOwner || !snapWork.Equal(workStart) {
			rt.Fatalf("snapshot at judgment lost source: %s/%s (%s)", snapMachine, snapSession, snapWork)
		}

		// Build a multi-agent batch containing the snapshotted stop, its same-agent report, and peer reports.
		stopScoped := NewTurnScoped("task", stopKey, false, true, workStart, turnEnd).Of(NewTurnAgent(snapMachine, snapSession))
		reportScoped := NewTurnScoped("task", reportKey, true, false, reportAt, reportAt).Of(NewTurnAgent(stopOwner[0], stopOwner[1]))
		batch := []TurnScoped{stopScoped, reportScoped}
		for i, peer := range agents {
			if i == stopIdx {
				continue
			}
			if rapid.Bool().Draw(rt, "includePeer-"+strconv.Itoa(i)) {
				peerAt := reportAt.Add(time.Duration(i+1) * time.Millisecond)
				batch = append(batch, NewTurnScoped("task", peerAt.Format(time.RFC3339Nano), true, false, peerAt, peerAt).Of(NewTurnAgent(peer[0], peer[1])))
			}
		}
		for i := len(batch) - 1; i > 0; i-- {
			j := rapid.IntRange(0, i).Draw(rt, "shuffle-"+strconv.Itoa(i))
			batch[i], batch[j] = batch[j], batch[i]
		}

		var marks map[string]TurnHandledMark
		RecordTurnHandled(&marks, batch, func(g TurnScoped) TurnScoped { return g }, admittedAt)
		mark := marks["task"]

		// Ledger either stays on the ended turn or advances to another agent's work before drain.
		advanced := rapid.Bool().Draw(rt, "ledgerAdvanced")
		drainTurn := endedTurn
		if advanced {
			otherIdx := (stopIdx + rapid.IntRange(1, agentCount-1).Draw(rt, "otherOffset")) % agentCount
			nextWork := turnEnd.Add(time.Duration(rapid.IntRange(1, 60).Draw(rt, "nextOffsetSec")) * time.Second)
			closed := rapid.Bool().Draw(rt, "nextClosed")
			drainTurn = NewNoticeTurn(agents[otherIdx], nextWork, nextWork.Add(time.Second), closed)
		}

		gotMachine, gotSession, gotWork := drainTurn.StopSource(stopKey, snapMachine, snapSession, true)
		if [2]string{gotMachine, gotSession} != stopOwner {
			rt.Fatalf("drained stop lost snapshotted source: got %s/%s want %v", gotMachine, gotSession, stopOwner)
		}
		if advanced && !gotWork.IsZero() {
			rt.Fatalf("advanced ledger must not claim stale work %s", gotWork)
		}
		if !advanced && !gotWork.Equal(workStart) {
			rt.Fatalf("unchanged ledger lost work binding: got %s want %s", gotWork, workStart)
		}

		// With snapshotted source intact, neither the stop nor its admitted report is suppressed at drain.
		ctx := WithQueuedNoticeBatch(t.Context(), batch)
		scopeSelf := func(g TurnScoped) TurnScoped { return g }
		if NoticeSuppressed(ctx, stopScoped, mark, true, scopeSelf) {
			rt.Fatalf("admitted stop was wrongly suppressed (advanced=%t)", advanced)
		}
		if NoticeSuppressed(ctx, reportScoped, mark, true, scopeSelf) {
			rt.Fatalf("admitted same-source report was wrongly suppressed (advanced=%t)", advanced)
		}

		// Contrast: if the stop were queued without its source and the ledger advanced, its agent would vanish,
		// breaking sibling matching whenever the handled mark ended on the stop.
		if advanced && mark.agent == stopScoped.agent && mark.idleKey == stopKey && mark.reportKey == "" {
			lostStop := NewTurnScoped("task", stopKey, false, true, workStart, turnEnd).Of(ScopedTurnAgent(agentCount, "", ""))
			degradedBatch := make([]TurnScoped, len(batch))
			for i, g := range batch {
				if g.idle && g.key == stopKey {
					degradedBatch[i] = lostStop
				} else {
					degradedBatch[i] = g
				}
			}
			degradedCtx := WithQueuedNoticeBatch(t.Context(), degradedBatch)
			if !NoticeSuppressed(degradedCtx, reportScoped, mark, true, scopeSelf) {
				rt.Fatalf("expected degraded stop without source to fail sibling matching")
			}
		}

		// Verify JoinTurnReports consistency with drainTurn's work proof.
		repWork := drainTurn.ReportWork(stopOwner[0], stopOwner[1], reportAt, reportAt)
		if advanced && !repWork.IsZero() || !advanced && !repWork.Equal(workStart) {
			rt.Fatalf("unexpected report work binding (advanced=%t): %s", advanced, repWork)
		}
		stopEntry := prompts.SuperviseEntry{ID: "task", Kind: "idle", TurnMachine: gotMachine, TurnWork: gotWork, Session: gotSession, AgentID: gotSession, Detail: "stopped"}
		repEntry := prompts.SuperviseEntry{ID: "task", Kind: "report", Report: "question", TurnMachine: stopOwner[0], TurnWork: repWork, Session: stopOwner[1], AgentID: stopOwner[1], Said: "need input"}
		otherIdx := (stopIdx + 1) % agentCount
		otherOwner := agents[otherIdx]
		otherEntry := prompts.SuperviseEntry{ID: "task", Kind: "report", Report: "blocked", TurnMachine: otherOwner[0], TurnWork: time.Time{}, Session: otherOwner[1], AgentID: otherOwner[1], Said: "blocked"}
		joined := JoinTurnReports([]prompts.SuperviseEntry{stopEntry, repEntry, otherEntry})
		if !advanced {
			if len(joined) != 2 || joined[0].Kind != "idle" || joined[0].AgentID != stopOwner[1] || joined[0].Said != "need input" ||
				joined[1].Kind != "report" || joined[1].AgentID != otherOwner[1] || joined[1].Said != "blocked" {
				rt.Fatalf("same-turn entries not joined cleanly: %+v", joined)
			}
		} else {
			if len(joined) != 3 || joined[0].AgentID != stopOwner[1] || joined[1].AgentID != stopOwner[1] || joined[2].AgentID != otherOwner[1] {
				rt.Fatalf("advanced-ledger entries lost or mis-joined: %+v", joined)
			}
		}
	})
}
