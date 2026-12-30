package turnresume

import (
	"crypto/sha256"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// The full text of the earlier input never loads, so its preview alone
// decides whether the latest input is a unique match.
func sweepUnreadEarlier(t *testing.T, earlier, latest string) *resumeHarness {
	t.Helper()
	h, p, first := clippedHistory(2, false, proto.Item{})
	owner := h.fh.items[0]
	owner.ClientMsgID, owner.Text = "", latest
	sum := sha256.Sum256([]byte(latest))
	h.fs.rows[rapidOwnerID].OwnerTextHash = sum[:]
	h.fh.fullItems = map[string]proto.Item{owner.ID: owner}
	first.Text = earlier
	clip := transcript.LightItem(first)
	if clip.FullSize == 0 {
		t.Fatal("the earlier input must be clipped")
	}
	page := p.page
	p.page = func(before int) ([]proto.Item, bool, transcript.Span) {
		items, more, span := page(before)
		if before == 0 {
			items[0], items[1] = clip, transcript.LightItem(owner)
		}
		return items, more, span
	}
	New(p, WithFinishRestart(h.fh.FinishRestart)).Sweep(t.Context(), time.Now())
	t.Logf("state=%s sends=%d notices=%d", h.row().State, h.sends(), len(h.fh.restartNotices))
	return h
}

func TestSweepClippedHandoffRepeatWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		body := strings.Repeat("x", 24330)
		handoff := prompts.RenderSegmentHandoff(prompts.SegmentHandoff{Summary: strings.Repeat("z", 1000)}) + "\n"
		sweepUnreadEarlier(t, handoff+body, body).expect(t, db.TurnPending, 0, 0)
		// The words after the shortened handoff are visible and differ.
		sweepUnreadEarlier(t, handoff+"other "+body[6:], body).expect(t, db.TurnResuming, 1, 0)
	})
}

func TestSweepPastedClipNoteStillDiffers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pasted, body := "log"+transcript.ClipNote(50000)+"\n", strings.Repeat("x", 40000)
		sweepUnreadEarlier(t, pasted+"B"+body, pasted+"A"+body).expect(t, db.TurnResuming, 1, 0)
		sweepUnreadEarlier(t, pasted+"A"+body+"B", pasted+"A"+body).expect(t, db.TurnPending, 0, 0)
	})
}
