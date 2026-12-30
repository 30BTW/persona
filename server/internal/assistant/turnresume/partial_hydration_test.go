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

// The latest input matches. Older inputs can differ only beyond the preview.
// Keep earlier pages available so recovery must prove ownership in a suffix.
func clippedHistory(count int, legacy bool, first proto.Item) (*resumeHarness, *historyPageHost, proto.Item) {
	now := time.Now()
	h := longTurn(now, 2*time.Minute, time.Minute)
	owner := h.fh.items[0]
	owner.ClientMsgID = ""
	prefix := strings.Repeat("x", 40000)
	owner.Text = prefix + "A"
	sum := sha256.Sum256([]byte(owner.Text))
	h.fs.rows[rapidOwnerID].OwnerTextHash = sum[:]
	h.fh.fullItems = map[string]proto.Item{owner.ID: owner}
	items := make([]proto.Item, 0, count+2)
	for i := 1; i < count; i++ {
		it := owner
		it.Seq, it.ID = owner.Seq-count+i, "earlier-"+strconv.Itoa(i)
		it.Text = prefix + strconv.Itoa(i)
		if i == 1 {
			it.Text = first.Text + prefix + "A"
			if !first.TS.IsZero() {
				it.TS = first.TS
			}
			first = it
		} else {
			h.fh.fullItems[it.ID] = it
		}
		items = append(items, transcript.LightItem(it))
	}
	items = append(items, transcript.LightItem(owner))
	items = append(items, h.fh.items[1:]...)
	p := &historyPageHost{rapidFenceHost: h.host}
	p.page = func(before int) ([]proto.Item, bool, transcript.Span) {
		span := transcript.Span{History: "stable"}
		if legacy {
			span.History = ""
		}
		if before == 0 {
			return items, true, span
		}
		return []proto.Item{{ID: strconv.Itoa(before), Seq: before - 1, Role: "assistant", Kind: proto.KindText, Text: "Earlier"}}, true, span
	}
	return h, p, first
}

func TestSweepPartialHydration(t *testing.T) {
	for _, mode := range []string{"lost first", "legacy lost", "over limit", "retry unique", "different prefix", "too early", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				first := proto.Item{}
				count := 2
				switch mode {
				case "over limit":
					count = maxHydrateUserItems + 1
				case "different prefix":
					first.Text = "unrelated "
				case "too early":
					first.TS = time.Now().Add(-time.Hour)
				}
				h, p, full := clippedHistory(count, mode == "legacy lost", first)
				if mode == "over limit" {
					h.fh.fullItems[full.ID] = full
				}
				scan := func() {
					New(p, WithFinishRestart(h.fh.FinishRestart)).Sweep(t.Context(), time.Now())
					t.Logf("state=%s sends=%d notices=%d", h.row().State, h.sends(), len(h.fh.restartNotices))
				}
				scan()
				if mode == "different prefix" || mode == "too early" {
					h.expect(t, db.TurnResuming, 1, 0)
					return
				}
				h.expect(t, db.TurnPending, 0, 0)
				if mode == "deadline" {
					<-time.After(179 * time.Second)
					scan()
					h.expect(t, db.TurnPending, 0, 0)
					<-time.After(time.Second)
					scan()
					scan()
					h.expect(t, db.TurnNeedsManual, 0, 1)
					return
				}
				if mode == "retry unique" {
					full.Text = strings.TrimSuffix(full.Text, "A") + "B"
				}
				h.fh.fullItems[full.ID] = full
				for range 3 {
					scan()
				}
				if mode == "retry unique" {
					h.expect(t, db.TurnResuming, 1, 0)
				} else {
					h.expect(t, db.TurnPending, 0, 0)
				}
			})
		})
	}
}

func TestRapidPartialHydration(t *testing.T) {
	for _, mode := range []string{"partial read", "over budget"} {
		t.Run(mode, func(t *testing.T) {
			rapid.Check(t, func(rt *rapid.T) {
				count := rapid.IntRange(2, maxHydrateUserItems).Draw(rt, "candidates")
				if mode == "over budget" {
					count = rapid.IntRange(maxHydrateUserItems+1, 6).Draw(rt, "extra candidates")
				}
				legacy := rapid.Bool().Draw(rt, "legacy")
				h, p, first := clippedHistory(count, legacy, proto.Item{})
				recoverAt := rapid.IntRange(1, 3).Draw(rt, "failed scans")
				if mode == "over budget" {
					recoverAt = 0 // all items are readable, but the oldest is outside the budget
				}
				duplicate := rapid.Bool().Draw(rt, "duplicate")
				if !duplicate {
					first.Text = strings.TrimSuffix(first.Text, "A") + "B"
				}
				for scan := range recoverAt + 2 {
					if scan == recoverAt {
						h.fh.fullItems[first.ID] = first
					}
					New(p, WithFinishRestart(h.fh.FinishRestart)).Sweep(t.Context(), time.Now())
					want := 0
					if scan >= recoverAt && mode == "partial read" && !duplicate {
						want = 1
					}
					if h.sends() != want || len(h.fh.restartNotices) != 0 {
						rt.Fatalf("candidates=%d scan=%d duplicate=%v sends=%d want=%d", count, scan, duplicate, h.sends(), want)
					}
				}
			})
		})
	}
}
