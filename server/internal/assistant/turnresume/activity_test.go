package turnresume

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// longTurn is an owner turn admitted age before the manager started, whose last
// tool result landed idle before it.
func longTurn(started time.Time, age, idle time.Duration) *resumeHarness {
	h := newResumeHarness()
	row := h.fs.rows[rapidOwnerID]
	row.CreatedAt, row.UpdatedAt = started.Add(-age), started.Add(-age)
	h.fh.items[0].TS = started.Add(-age)
	h.fh.items[1].TS = started.Add(-idle - time.Second)
	h.fh.items[2].TS = started.Add(-idle)
	return h
}

func (h *resumeHarness) sweepTwice(t *testing.T, started time.Time) {
	t.Helper()
	for range 2 {
		New(h.host, WithFinishRestart(h.fh.FinishRestart)).Sweep(t.Context(), started)
	}
}

func (h *resumeHarness) expect(t *testing.T, state string, sends, notices int) {
	t.Helper()
	if row := h.row(); row.State != state || h.sends() != sends || len(h.fh.restartNotices) != notices {
		t.Fatalf("state=%s sends=%d notices=%d, want %s/%d/%d (reason %q)",
			row.State, h.sends(), len(h.fh.restartNotices), state, sends, notices, row.Reason)
	}
}

func TestSweepResumesLongTurnActiveBeforeRestart(t *testing.T) {
	started := time.Now()
	h := longTurn(started, 40*time.Minute, time.Minute)
	h.sweepTwice(t, started)
	h.expect(t, db.TurnResuming, 1, 0)
}

func TestSweepNotifiesLongTurnWithUnknownWrite(t *testing.T) {
	started := time.Now()
	h := longTurn(started, 40*time.Minute, time.Minute)
	h.fh.items = append(h.fh.items, proto.Item{ID: "write#0", Seq: 13, Role: "assistant", Kind: proto.KindToolUse,
		ToolUseID: "write", ToolName: "Bash", TS: started.Add(-30 * time.Second)})
	h.sweepTwice(t, started)
	h.expect(t, db.TurnNeedsManual, 0, 1)
}

func TestSweepReportsInactiveOldTurnWithoutResuming(t *testing.T) {
	started := time.Now()
	h := longTurn(started, 3*time.Hour, 3*time.Hour-time.Minute)
	// Neither a recent ledger write nor lines a restarted runtime adds are activity of the turn.
	h.fs.rows[rapidOwnerID].UpdatedAt = started.Add(-time.Minute)
	h.fh.items = append(h.fh.items,
		proto.Item{ID: "n#0", Seq: 13, Role: "system", Kind: proto.KindNotice, Text: "runtime restarted", TS: started},
		proto.Item{ID: "p#0", Seq: 14, Role: "assistant", Kind: proto.KindThinking, Text: "No response requested.", TS: started},
		proto.Item{ID: "s#0", Seq: 15, Role: "user", Kind: proto.KindText, Text: "supervisor report", TS: started},
		proto.Item{ID: "sa#0", Seq: 16, Role: "assistant", Kind: proto.KindText, Text: "noted", TS: started},
	)
	h.sweepTwice(t, started)
	h.expect(t, db.TurnNeedsManual, 0, 1)
}

func TestSweepSettlesAnsweredOldTurnAsDone(t *testing.T) {
	started := time.Now()
	h := longTurn(started, 3*time.Hour, 3*time.Hour-time.Minute)
	h.fh.items = append(h.fh.items, proto.Item{ID: "a2#0", Seq: 13, Role: "assistant", Kind: proto.KindText,
		Text: "final answer", TS: started.Add(-2 * time.Hour)})
	h.sweepTwice(t, started)
	h.expect(t, db.TurnDone, 0, 0)
}

func TestSweepWaitsForUnreadableOldTurn(t *testing.T) {
	started := time.Now()
	h := longTurn(started, 40*time.Minute, time.Minute)
	items := h.fh.items
	h.fh.items = nil // the node cannot serve the transcript yet
	h.sweepTwice(t, started)
	h.expect(t, db.TurnPending, 0, 0)

	h.fh.items = items
	h.sweepTwice(t, started)
	h.expect(t, db.TurnResuming, 1, 0)
}

// Readable but undated, an old turn has nothing to show it was at work when the restart came.
func TestSweepReportsUndatedOldTurn(t *testing.T) {
	started := time.Now()
	h := longTurn(started, 40*time.Minute, time.Minute)
	for i := range h.fh.items {
		h.fh.items[i].TS = time.Time{}
	}
	h.sweepTwice(t, started)
	h.expect(t, db.TurnNeedsManual, 0, 1)
}

// notify_user ends a turn like an answer does, but not the work a later call was still doing.
func TestSweepSettlesTurnThatReachedOwner(t *testing.T) {
	started := time.Now()
	notify := func(h *resumeHarness) {
		at := started.Add(-30 * time.Second)
		h.fh.items = append(h.fh.items,
			proto.Item{ID: "n#0", Seq: 13, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "n", ToolName: "mcp__persona__notify_user", TS: at},
			proto.Item{ID: "nr#0", Seq: 14, Role: "user", Kind: proto.KindToolResult, ToolUseID: "n", Text: `{"ok":true}`, TS: at})
	}
	h := longTurn(started, 5*time.Minute, time.Minute)
	notify(h)
	h.sweepTwice(t, started)
	h.expect(t, db.TurnDone, 0, 0)

	h = longTurn(started, 5*time.Minute, time.Minute)
	notify(h)
	h.fh.items = append(h.fh.items, proto.Item{ID: "later#0", Seq: 15, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "later", ToolName: "Read", TS: started.Add(-time.Second)})
	h.comp.SettleLedger(t.Context(), "m1", proto.Session{SessionID: "s1", Status: proto.StatusInterrupted})
	h.sweepTwice(t, started)
	h.expect(t, db.TurnResuming, 1, 0)
}

// An answer the owner already has is not given again because a later request of the turn failed. The
// end of the turn can be missed, or carry no error or another one.
func TestSweepDoesNotAnswerAgainAfterAFailedRound(t *testing.T) {
	started := time.Now()
	turn := func(failure string, between ...proto.Item) *resumeHarness {
		h := longTurn(started, 5*time.Minute, time.Minute)
		at := started.Add(-30 * time.Second)
		h.fh.items = append(h.fh.items, proto.Item{ID: "a#0", Seq: 13, Role: "assistant", Kind: proto.KindText, Text: "The logs are clean.", TS: at})
		h.fh.items = append(h.fh.items, between...)
		h.fh.items = append(h.fh.items, proto.Item{ID: "e#0", Seq: 16, Role: "assistant", Kind: proto.KindText, Text: failure, TS: at})
		return h
	}
	const refused = "API Error: 503 Service Unavailable"
	ended := proto.Item{ID: "d#0", Seq: 14, Role: "system", Kind: "turn_duration"}
	note := proto.Item{ID: "n#0", Seq: 15, Role: "system", Kind: proto.KindNotice, Text: "Background command completed", Wake: true}
	for name, end := range map[string]*proto.Session{
		"end missed":      nil,
		"no error":        {SessionID: "s1"},
		"another error":   {SessionID: "s1", TurnError: "upstream unavailable", TurnErrorKind: proto.TurnErrorTransient},
		"restart":         {SessionID: "s1", TurnError: refused, Capabilities: &proto.SessionCapabilities{StopCause: proto.StopRestart}},
		"settled by then": {SessionID: "s1", TurnError: refused, TurnErrorKind: proto.TurnErrorTransient},
	} {
		t.Run(name, func(t *testing.T) {
			h := turn(refused, ended, note)
			if end != nil {
				h.comp.SettleLedger(t.Context(), "m1", *end)
			}
			h.sweepTwice(t, started)
			h.expect(t, db.TurnNeedsManual, 0, 0)
		})
	}
	t.Run("the answer itself broke off", func(t *testing.T) {
		h := turn("API Error: Connection lost mid-response. The response above may be incomplete.")
		h.sweepTwice(t, started)
		h.expect(t, db.TurnResuming, 1, 0)
	})
}

// Rows the sweep cannot judge stay open. They must not keep later rows out of the batch.
func TestSweepReachesRowsBehindAFullUnreadableBatch(t *testing.T) {
	started := time.Now()
	h := longTurn(started, 40*time.Minute, time.Minute)
	for i := range turnResumeBatch + 5 {
		row := h.row()
		row.ClientMsgID, row.UpdatedAt = fmt.Sprintf("blocked-%02d", i), started.Add(-2*time.Hour)
		row.Session = row.ClientMsgID
		h.fs.rows[row.ClientMsgID] = &row
		h.fs.blocked = append(h.fs.blocked, row.ClientMsgID)
	}
	for range 2 {
		h.comp.Sweep(t.Context(), started)
	}
	h.expect(t, db.TurnResuming, 1, 0)
}

// Several ordinary missing-reply follow-ups can precede the restart. They are part of
// the owner's turn, so it ends with one notice rather than as superseded by new input.
func TestSweepNotifiesTurnAfterRepeatedFollowUps(t *testing.T) {
	started := time.Now()
	h := longTurn(started, 5*time.Minute, 4*time.Minute)
	for i := range 2 {
		h.fh.items = append(h.fh.items,
			proto.Item{ID: fmt.Sprintf("again%d#0", i), Seq: 13 + 2*i, Role: "user", Kind: proto.KindText, TS: started.Add(-time.Minute),
				Text: prompts.RenderAssistantAnswerAgain(prompts.AssistantAnswerAgain{Language: "en"})},
			proto.Item{ID: fmt.Sprintf("empty%d#0", i), Seq: 14 + 2*i, Role: "assistant", Kind: proto.KindThinking, Text: "No response requested.", TS: started.Add(-time.Minute)})
	}
	h.sweepTwice(t, started)
	h.expect(t, db.TurnNeedsManual, 0, 1)
}

// Only a turn at work when the restart killed its command is continued, never an old one.
func TestSweepResumesKilledCommandOnlyWhenRecent(t *testing.T) {
	for _, tc := range []struct {
		name          string
		rest, stopped time.Duration // before the manager started: the last recorded work, the restart that stopped it
		state         string
		sends, notice int
	}{
		{"at work", time.Minute, time.Minute, db.TurnResuming, 1, 0},
		{"at work on one long command", 41 * time.Minute, time.Second, db.TurnResuming, 1, 0},
		{"at rest for hours", 3 * time.Hour, 3 * time.Hour, db.TurnNeedsManual, 0, 1},
		{"at rest for days", 72 * time.Hour, 72 * time.Hour, db.TurnNeedsManual, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := time.Now()
			h := longTurn(started, tc.rest+time.Hour, tc.rest)
			h.fh.execution.StopCause = proto.StopRestart
			code, ran, at := -1, max(9*time.Second, tc.rest-tc.stopped).Milliseconds(), started.Add(-tc.stopped)
			h.fh.items = append(h.fh.items,
				proto.Item{ID: "abort", Seq: 13, TS: at, Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice},
				proto.Item{ID: "c#0", Seq: 14, TS: at, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "c", ToolInput: json.RawMessage(`{"command":"make report"}`)},
				proto.Item{ID: "c#1", Seq: 14, TS: at, Role: "user", Kind: proto.KindToolResult, ToolUseID: "c", Outcome: &proto.ToolOutcome{ExitCode: &code, DurationMS: &ran}})
			h.sweepTwice(t, started)
			h.expect(t, tc.state, tc.sends, tc.notice)
			if tc.sends == 1 {
				if text, _ := h.fh.sentParams[0]["text"].(string); !strings.Contains(text, "make report") {
					t.Fatalf("the continuation does not name the command: %q", text)
				}
			}
		})
	}
}
