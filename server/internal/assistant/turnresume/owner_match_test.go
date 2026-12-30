package turnresume

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestSweepPrefersExactOwnerOverEarlierIdenticalText(t *testing.T) {
	now := time.Now()
	for _, oldText := range []string{"different", "check logs"} {
		h := longTurn(now, 2*time.Minute, time.Minute)
		h.fh.items = append([]proto.Item{
			{ID: "old", Seq: 1, Role: "user", Kind: proto.KindText, Text: oldText, TS: now.Add(-10 * time.Minute)},
			{ID: "reply", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Old result", TS: now.Add(-9 * time.Minute)},
			{ID: "other", Seq: 3, Role: "user", Kind: proto.KindText, Text: "Other request", ClientMsgID: "other", TS: now.Add(-8 * time.Minute)},
			{ID: "reply2", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "Other result", TS: now.Add(-7 * time.Minute)},
		}, h.fh.items...)
		h.sweepTwice(t, now)
		t.Logf("old text=%q", oldText)
		h.expect(t, db.TurnResuming, 1, 0)
	}
}

// The only readable input predates this admission. A matching string alone
// must not turn that earlier request into the new request's checkpoint.
func TestSweepWaitsInsteadOfResumingOldIdenticalText(t *testing.T) {
	now := time.Now()
	for _, oldText := range []string{"different", "check logs"} {
		h := longTurn(now, 2*time.Minute, time.Minute)
		h.fh.items[0].ClientMsgID = ""
		h.fh.items[0].Text = oldText
		for i := range h.fh.items {
			h.fh.items[i].TS = now.Add(-20*time.Minute + time.Duration(i)*time.Second)
		}
		h.sweepTwice(t, now)
		t.Logf("old text=%q checkpoint=%d", oldText, h.row().CheckpointSeq)
		h.expect(t, db.TurnPending, 0, 0)
	}
}

func TestSweepOwnerTextAdmission(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name                       string
		offset                     time.Duration
		queued, missing, duplicate bool
		want                       string
	}{
		{name: "slow clock", offset: -4 * time.Second, want: db.TurnResuming},
		{name: "outside clock tolerance", offset: -6 * time.Second, want: db.TurnPending},
		{name: "long queue", offset: 2 * time.Hour, queued: true, want: db.TurnResuming},
		{name: "unknown timestamp", missing: true, want: db.TurnResuming},
		{name: "ambiguous repetition", duplicate: true, want: db.TurnPending},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := longTurn(now, 2*time.Hour+time.Minute, 30*time.Second)
			input := &h.fh.items[0]
			input.ClientMsgID = ""
			input.TS = h.row().CreatedAt.Add(tc.offset)
			input.Queued = tc.queued
			if tc.missing {
				input.TS = time.Time{}
			}
			if tc.duplicate {
				earlier := *input
				earlier.ID, earlier.Seq = "another", 9
				earlier.TS = input.TS.Add(-time.Second)
				h.fh.items = append([]proto.Item{earlier}, h.fh.items...)
			}
			h.sweepTwice(t, now)
			if tc.want == db.TurnPending {
				h.expect(t, tc.want, 0, 0)
				if h.row().Reason != inputMissing {
					t.Fatalf("not waiting for the original input: %q", h.row().Reason)
				}
			} else {
				h.expect(t, tc.want, 1, 0)
			}
		})
	}
}

func TestSweepClaimedOwnerKeepsExactIdentity(t *testing.T) {
	now := time.Now()
	h := longTurn(now, 2*time.Minute, time.Minute)
	h.sweep(t, now)
	h.expect(t, db.TurnResuming, 1, 0)
	deliveredContinuation(h)
	old := h.fh.items[0]
	old.ID, old.Seq, old.ClientMsgID, old.Withdrawn = "withdrawn", 1, "", true
	h.fh.items = append([]proto.Item{old}, h.fh.items...)
	h.fh.items = append(h.fh.items, proto.Item{ID: "final", Seq: 14, Kind: proto.KindText, Role: "assistant", Text: "Finished."})
	h.sweepTwice(t, time.Now())
	h.expect(t, db.TurnDone, 1, 0)
}

func TestSweepOldTextYieldsToLateUntaggedOwner(t *testing.T) {
	now := time.Now()
	h := longTurn(now, 2*time.Hour, time.Minute)
	h.fh.items[0].ClientMsgID = ""
	h.fh.items[0].TS = now.Add(-2 * time.Minute)
	old := h.fh.items[0]
	old.ID, old.Seq, old.TS, old.Withdrawn = "old", 1, now.Add(-3*time.Hour), true
	delivered := h.fh.items
	h.fh.items = []proto.Item{old}
	h.sweep(t, now)
	h.expect(t, db.TurnPending, 0, 0)
	h.fh.items = append(h.fh.items, delivered...)
	h.sweep(t, now)
	h.expect(t, db.TurnResuming, 1, 0)
}

func TestSweepOldTextDoesNotPreventMissingInputNotice(t *testing.T) {
	now := time.Now()
	h, _ := unreadInput(now)
	h.fh.items[0].Text = "check logs"
	h.sweepTwice(t, now)
	h.expect(t, db.TurnPending, 0, 0)
	h.pass(turnResumeInputGrace + time.Second)
	h.sweepTwice(t, now)
	h.expect(t, db.TurnNeedsManual, 0, 1)
}

func TestSweepUndatedOwnerWithAnotherTextMatch(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name    string
		earlier time.Time
		want    string
	}{
		{"earlier input predates admission", now.Add(-time.Hour), db.TurnResuming},
		{"both inputs undated", time.Time{}, db.TurnPending},
		{"both inputs plausible", now.Add(-time.Minute), db.TurnPending},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := longTurn(now, 2*time.Minute, 30*time.Second)
			h.fh.items[0].ClientMsgID = ""
			h.fh.items[0].TS = time.Time{}
			earlier := h.fh.items[0]
			earlier.ID, earlier.Seq, earlier.TS = "earlier", 9, tc.earlier
			// Choosing this earlier entry would cancel the current request.
			earlier.Withdrawn = true
			h.fh.items = append([]proto.Item{earlier}, h.fh.items...)
			h.sweepTwice(t, now)
			if tc.want == db.TurnPending {
				h.expect(t, db.TurnPending, 0, 0)
				if h.row().Reason != inputMissing {
					t.Fatalf("expected to wait for input, got %q", h.row().Reason)
				}
				return
			}
			h.expect(t, db.TurnResuming, 1, 0)
		})
	}
}

type delayedFirstHost struct {
	*fakeTurnHost
	lookups int
}

func (h *delayedFirstHost) HistorySession(context.Context, string, string) (proto.Session, bool) {
	h.lookups++
	return h.historyRow, h.lookups >= 5
}

func TestSweepDelayedFirstOwnerRegistration(t *testing.T) {
	for _, kind := range []string{"channel", "ordinary"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fs := newFakeTurnStore(nil)
				fh := &fakeTurnHost{
					store:      fs,
					execution:  proto.AssistantExecution{Source: "runtime", Harness: "agy", State: proto.ExecutionOffline, RuntimeConnected: true},
					historyRow: proto.Session{Assistant: true, Agent: "agy", SourceKind: proto.SourceRuntime, SourceInstanceID: "antigravity", Launcher: "agy"},
					items:      rapidEligibleItems(""),
				}
				var host Host = fh
				delayed := &delayedFirstHost{fakeTurnHost: fh}
				if kind == "channel" {
					host = delayed
				}
				c := New(host, WithFinishRestart(fh.FinishRestart))
				const lag = 7500 * time.Millisecond
				if kind == "channel" {
					fh.items[0].TS = time.Now()
					c.RecordChannelFirstTurn(t.Context(), "m", "s", "owner", "check logs")
					if delayed.lookups != 5 {
						t.Fatalf("lookups=%d", delayed.lookups)
					}
				} else {
					// The start response itself can arrive well after the first message.
					fh.historyOK = true
					fh.items[0].TS = time.Now().Add(-lag)
					c.RecordManagerCall(t.Context(), "m", assistantwire.DeviceAssistantSend, map[string]any{"text": "check logs", "client_msg_id": "owner"}, []byte(`{"session_id":"s"}`), true)
					synctest.Wait()
				}
				row := fs.rows["owner"]
				if row == nil || row.CreatedAt.Sub(fh.items[0].TS) != lag {
					t.Fatalf("expected late registration, got %+v", row)
				}
				c.Sweep(t.Context(), row.CreatedAt.Add(time.Minute))
				if row.State != db.TurnResuming || len(fh.sentMethods) != 1 {
					t.Fatalf("after 7.5s registration lag state=%s sends=%d reason=%q", row.State, len(fh.sentMethods), row.Reason)
				}
			})
		})
	}
}

func TestSweepClippedOwnerFromTranscript(t *testing.T) {
	now := time.Now()
	full := strings.Repeat("x", 40000)
	path := t.TempDir() + "/history.jsonl"
	line := fmt.Sprintf(`{"uuid":"long","type":"user","timestamp":"%s","message":{"role":"user","content":"%s"}}`, now.Add(-121*time.Second).Format(time.RFC3339Nano), full)
	if err := os.WriteFile(path, []byte(line+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	f := transcript.NewFile(path)
	if _, err := f.Refresh(); err != nil {
		t.Fatal(err)
	}
	page, _, _ := f.PageTurns(0, 3, 2000)
	if len(page) != 1 || page[0].FullSize == 0 {
		t.Fatal("expected one clipped input")
	}
	item, err := f.Full(page[0].ID)
	if err != nil || item.Text != full {
		t.Fatal("cannot read full input", err)
	}
	t.Run("owner", func(t *testing.T) {
		h := longTurn(now, 2*time.Minute, time.Minute)
		sum := sha256.Sum256([]byte(full))
		h.fs.rows[rapidOwnerID].OwnerTextHash = sum[:]
		h.fh.items[0] = page[0]
		h.fh.fullItems = map[string]proto.Item{item.ID: item}
		h.sweepTwice(t, now)
		h.expect(t, db.TurnResuming, 1, 0)
	})
	t.Run("unavailable earlier input", func(t *testing.T) {
		h := longTurn(now, 2*time.Minute, time.Minute)
		h.fh.items[0].ClientMsgID = ""
		h.fh.items = append(page, h.fh.items...)
		h.sweepTwice(t, now)
		h.expect(t, db.TurnResuming, 1, 0)
	})
}

func TestSweepUnrelatedClipsExceedHydrationLimit(t *testing.T) {
	now := time.Now()
	h := longTurn(now, 2*time.Minute, time.Minute)
	h.fh.items[0].ClientMsgID = ""
	h.fh.fullItems = map[string]proto.Item{}
	for i := maxHydrateUserItems + 1; i > 0; i-- {
		id := fmt.Sprintf("long-%d", i)
		x := proto.Item{ID: id, Seq: i, Role: "user", Kind: proto.KindText, Text: "different", FullSize: 40000}
		h.fh.items = append([]proto.Item{x}, h.fh.items...)
		h.fh.fullItems[id] = proto.Item{ID: id, Text: strings.Repeat("different", 5000)}
	}
	h.sweepTwice(t, now)
	h.expect(t, db.TurnResuming, 1, 0)
}

func TestSweepUnconfirmedOwnerNeedsNotice(t *testing.T) {
	for _, scenario := range []string{"withdrawn", "answered", "late answer", "ambiguous", "ambiguous with later answer", "undated answer"} {
		t.Run(scenario, func(t *testing.T) {
			now := time.Now()
			h := longTurn(now, 2*time.Minute, time.Minute)
			at := h.row().CreatedAt
			old := h.fh.items[0]
			old.ID, old.Seq, old.ClientMsgID, old.TS = "old", 1, "", at.Add(-time.Second)
			reply := proto.Item{ID: "reply", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "old reply", TS: old.TS}
			h.fh.items = []proto.Item{old, reply}
			switch scenario {
			case "withdrawn":
				h.fh.items = h.fh.items[:1]
				h.fh.items[0].Withdrawn = true
			case "undated answer":
				h.fh.items[0].TS = time.Time{}
			case "late answer":
				h.fh.items[1].TS = at.Add(time.Second)
			case "ambiguous", "ambiguous with later answer":
				h.fh.items[1].TS = at.Add(time.Second)
				newer := old
				newer.ID, newer.Seq, newer.TS = "new", 3, at.Add(2*time.Second)
				h.fh.items = append(h.fh.items, newer)
				if scenario == "ambiguous with later answer" {
					reply.ID, reply.Seq, reply.TS = "later", 4, at.Add(3*time.Second)
					h.fh.items = append(h.fh.items, reply)
				}
			}
			h.sweepTwice(t, now)
			h.expect(t, db.TurnPending, 0, 0)
			h.pass(turnResumeInputGrace + time.Second)
			h.sweepTwice(t, now)
			h.expect(t, db.TurnNeedsManual, 0, 1)
		})
	}
}

func TestSweepLaterClipCannotResumeEarlierRepeat(t *testing.T) {
	now := time.Now()
	h := longTurn(now, 2*time.Minute, time.Minute)
	h.fh.items[0].ClientMsgID = ""
	h.fh.items[0].TS = h.row().CreatedAt.Add(-time.Second)
	// The next input could carry the same request behind a segment handoff.
	later := proto.Item{ID: "later", Seq: 13, Role: "user", Kind: proto.KindText, Text: "context", FullSize: 40000, TS: now.Add(-time.Second)}
	h.fh.items = append(h.fh.items, later)
	h.sweepTwice(t, now)
	h.expect(t, db.TurnPending, 0, 0)
	h.pass(turnResumeInputGrace + time.Second)
	h.sweepTwice(t, now)
	h.expect(t, db.TurnNeedsManual, 0, 1)
}
