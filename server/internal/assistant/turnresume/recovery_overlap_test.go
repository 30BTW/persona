package turnresume

import (
	"crypto/sha256"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"pgregory.net/rapid"
)

func TestSweepOverlappingWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, _ := unreadInput(time.Now())
		snapshot := h.row()
		start := time.Now()
		h.sweepTwice(t, time.Now())
		// An unreadable scan started before the missing-input write.
		if err := h.fs.StartTurnHistoryWait(t.Context(), snapshot); err != nil {
			t.Fatal(err)
		}
		for _, elapsed := range []time.Duration{15, 164, 1, 60} {
			<-time.After(elapsed * time.Second)
			h.sweepTwice(t, time.Now())
			t.Logf("age=%v state=%s notices=%d", time.Since(start), h.row().State, len(h.fh.restartNotices))
			if time.Since(start) < 3*time.Minute {
				h.expect(t, db.TurnPending, 0, 0)
			} else {
				h.expect(t, db.TurnNeedsManual, 0, 1)
			}
		}
	})
}

func TestSweepLimitedClippedOwner(t *testing.T) {
	for _, mode := range []string{"stable", "missing", "wrong item", "rewrite", "legacy rewrite", "changed source", "duplicate"} {
		t.Run(mode, func(t *testing.T) {
			now := time.Now()
			h := longTurn(now, 2*time.Minute, time.Minute)
			full := h.fh.items[0]
			full.ClientMsgID, full.Text = "", strings.Repeat("check logs ", 900)+"now"
			hash := sha256.Sum256([]byte(full.Text))
			h.fs.rows[rapidOwnerID].OwnerTextHash = hash[:]
			clip := full
			clip.Text, clip.FullSize = full.Text[:4096], len(full.Text)
			h.fh.items[0] = clip
			if mode == "duplicate" {
				other := full
				other.ID, other.Seq = "repeat", 9
				h.fh.items = append([]proto.Item{other}, h.fh.items...)
			}
			if mode == "changed source" {
				full.SourceFingerprint = "different"
			}
			if mode == "wrong item" {
				full.ID = "replacement"
			}
			if mode != "missing" {
				h.fh.fullItems = map[string]proto.Item{clip.ID: full}
			}
			p := &historyPageHost{rapidFenceHost: h.host}
			version := 0
			p.page = func(before int) ([]proto.Item, bool, transcript.Span) {
				if before == 0 && (mode == "rewrite" || mode == "legacy rewrite") {
					version++
				}
				span := transcript.Span{History: strconv.Itoa(version)}
				if mode == "legacy rewrite" {
					span.History = ""
					if before == 0 && version%2 == 0 {
						answer := proto.Item{ID: "final", Seq: 13, Role: "assistant", Kind: proto.KindText, Text: "Finished."}
						return append(h.fh.items, answer), true, span
					}
				}
				if before == 0 {
					return h.fh.items, true, span
				}
				return []proto.Item{{ID: strconv.Itoa(before), Seq: before - 1, Role: "assistant", Kind: proto.KindText, Text: "Earlier"}}, true, span
			}
			for range 2 {
				New(p, WithFinishRestart(h.fh.FinishRestart)).Sweep(t.Context(), now)
			}
			t.Logf("reads=%v state=%s sends=%d", p.reads, h.row().State, h.sends())
			if mode == "stable" {
				h.expect(t, db.TurnResuming, 1, 0)
			} else {
				h.expect(t, db.TurnPending, 0, 0)
			}
		})
	}
}

// Each read uses a new manager. The first wait survives all later failures,
// but a changed generation must discard even an apparent final answer.
func TestRapidRecoveryHistoryTransitions(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Now()
		h := longTurn(now, 2*time.Minute, time.Minute)
		row := h.fs.rows[rapidOwnerID]
		ctx := t.Context()
		stale := *row
		stale.ClaimToken = "previous"
		New(h.host).awaitHistory(ctx, stale, nil)
		if row.HistoryWaitAt != nil {
			rt.Fatal("stale claim started a wait")
		}
		p := &historyPageHost{rapidFenceHost: h.host}
		scan := func() {
			p.reads = nil
			New(p, WithFinishRestart(h.fh.FinishRestart)).Sweep(ctx, time.Now())
		}
		p.page = func(int) ([]proto.Item, bool, transcript.Span) {
			return nil, false, transcript.Span{}
		}
		scan()
		if row.HistoryWaitAt == nil {
			rt.Fatal("missing history deadline")
		}
		overlap := rapid.Bool().Draw(rt, "overlap")
		lag := time.Duration(rapid.IntRange(0, 12).Draw(rt, "write lag")) * time.Second
		if overlap {
			row.Reason, row.UpdatedAt = inputMissing, *row.HistoryWaitAt
			if rapid.Bool().Draw(rt, "input first") {
				*row.HistoryWaitAt = row.HistoryWaitAt.Add(lag)
			} else {
				row.UpdatedAt = row.UpdatedAt.Add(lag)
			}
		}
		// Age the persisted clocks by the same amount across restarts.
		previous := 0
		for _, age := range []int{rapid.IntRange(30, 150).Draw(rt, "restart"), 182, 240} {
			delta := time.Duration(previous-age) * time.Second
			previous = age
			recorded := row.HistoryWaitAt.Add(delta)
			*row.HistoryWaitAt = recorded
			row.UpdatedAt = row.UpdatedAt.Add(delta)
			mode := rapid.SampledFrom([]string{"gap", "failure", "rewrite"}).Draw(rt, "read")
			if age >= 180 && mode == "rewrite" {
				mode = "failure"
			}
			p.page = func(before int) ([]proto.Item, bool, transcript.Span) {
				sp := transcript.Span{History: "new", NextBefore: 13}
				if mode == "failure" {
					return nil, false, sp
				}
				if before != 0 {
					return h.fh.items, false, sp
				}
				if mode == "gap" {
					return []proto.Item{}, true, sp
				}
				if len(p.reads) == 1 {
					sp.History = "old"
					return []proto.Item{{ID: "old", Seq: 13, Role: "assistant", Kind: proto.KindText, Text: "Finished."}}, true, sp
				}
				return h.fh.items, false, sp
			}
			scan()
			if mode == "rewrite" {
				scan()
				if h.sends() != 1 || row.State != db.TurnResuming || len(h.fh.restartNotices) != 0 {
					rt.Fatal("rewrite did not resume exactly once")
				}
				return
			}
			want, notices := db.TurnPending, 0
			if age >= 180 {
				want, notices = db.TurnNeedsManual, 1
			}
			if row.State != want || len(h.fh.restartNotices) != notices || h.sends() != 0 || row.HistoryWaitAt == nil || !row.HistoryWaitAt.Equal(recorded) {
				rt.Fatalf("age %d: state=%s notices=%d sends=%d", age, row.State, len(h.fh.restartNotices), h.sends())
			}
		}
	})
}
