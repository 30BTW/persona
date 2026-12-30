package turnresume

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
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

func TestSweepClippedFileQuote(t *testing.T) {
	long := strings.Repeat("x", 40000)
	quote := func(title, body string) string {
		return `<persona-context kind="file" title="` + title + `" url="">` + "\n" + body + "\n</persona-context>\ncompare"
	}
	latest := quote("A", "start"+long)
	for _, tc := range []struct {
		name, earlier string
		resume        bool
	}{
		{"different title", quote("B", "start"+long), true},
		{"different visible body", quote("A", "other"+long), true},
		{"identical", latest, false},
		{"different hidden tail", quote("A", "start"+long+"B"), false},
		{"shortened handoff", prompts.RenderSegmentHandoff(prompts.SegmentHandoff{Summary: long}) + "\n" + latest, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := sweepUnreadEarlier(t, tc.earlier, latest)
				if tc.resume {
					h.expect(t, db.TurnResuming, 1, 0)
				} else {
					h.expect(t, db.TurnPending, 0, 0)
				}
			})
		})
	}
}

func TestSweepSameLineAfterClipNote(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		handoff := prompts.RenderSegmentHandoff(prompts.SegmentHandoff{Summary: strings.Repeat("z", 40000)}) + "\n"
		pasted := "log" + transcript.ClipNote(50000)
		sweepUnreadEarlier(t, handoff+pasted+"B", pasted+"A").expect(t, db.TurnResuming, 1, 0)
		sweepUnreadEarlier(t, handoff+pasted+"A", pasted+"A").expect(t, db.TurnPending, 0, 0)
	})
}

func TestSweepHandoffOnlyPreviewWaits(t *testing.T) {
	for _, lang := range []string{"zh-Hans", "en"} {
		t.Run(lang, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				summary := strings.Repeat("摘", 8000)
				body := strings.Repeat("文", 50000)
				input := segmentrotate.RenderBoundedHandoff(lang, "", "", summary, nil, "", false, body)
				sweepUnreadEarlier(t, input, input).expect(t, db.TurnPending, 0, 0)
			})
		})
	}
}

// Only the handoff is shortened here. The note after it is the whole visible
// message, pasted by the user, so a different latest input must resume.
func TestSweepPastedNoteAfterHandoff(t *testing.T) {
	pasted := transcript.ClipNote(50000)
	for _, n := range []int{12000, 20000, 24000} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				handoff := prompts.RenderSegmentHandoff(prompts.SegmentHandoff{Language: "zh-Hans", Summary: strings.Repeat("摘", n)})
				sweepUnreadEarlier(t, handoff+pasted, "DIFFERENT-VISIBLE-"+strings.Repeat("x", 50000)).expect(t, db.TurnResuming, 1, 0)
				sweepUnreadEarlier(t, handoff+pasted, pasted).expect(t, db.TurnPending, 0, 0)
			})
		})
	}
}

// Knowledge and share attachments use the same kind as automatic context.
// The request after one stays visible and decides whether it is a repeat.
func TestSweepSameAttachmentDifferentRequest(t *testing.T) {
	attachment := `<persona-context kind="context" title="Project · demo" url="">` + "\n" +
		strings.Repeat("attachment line\n", 4000) + "</persona-context>\n\n"
	for _, tc := range []struct {
		name, earlier, latest string
		resume                bool
	}{
		{"English", "summarise the risks", "write the release note", true},
		{"Chinese", "总结风险", "写发布说明", true},
		{"same", "same ask", "same ask", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := sweepUnreadEarlier(t, attachment+tc.earlier, attachment+tc.latest)
				if tc.resume {
					h.expect(t, db.TurnResuming, 1, 0)
				} else {
					h.expect(t, db.TurnPending, 0, 0)
				}
			})
		})
	}
}
