package historyadapt

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/kb"
	"pgregory.net/rapid"
)

// This fixture uses the same exclusions when filtering opaque reads and
// when checking an anchor once its full message arrives.
func filteredStep(t *testing.T) *stepFixture {
	t.Helper()
	s := kb.Defaults()
	r := s.Messages.Rules[kb.RuleMentions]
	r.Context, r.IgnoreBotSenders, r.IncludeAll = new(1), new(true), new(false)
	s.Messages.Rules[kb.RuleMentions] = r
	r = s.Messages.Rules[kb.RuleMine]
	r.Context = new(1)
	s.Messages.Rules[kb.RuleMine] = r
	return newStepWithSelection(t, func() *kb.Selection { return &s }, "group")
}

func TestStepMentionExclusions(t *testing.T) {
	for _, tt := range []struct {
		name string
		row  history.SourceMessage
	}{
		{"sender", history.SourceMessage{Mentioned: true, SenderType: "bot"}},
		{"all", history.SourceMessage{MentionedAll: true}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := filteredStep(t)
			hit := history.HistoryAnchor{Chat: "raw-thread", Position: "40", At: f.now, Mention: true}
			f.searchPage(t, f.anchors(), hit)
			row := tt.row
			row.ID, row.Position, row.At, row.Text = "x", "40", f.now, "excluded"
			op := f.positionRead(t, "around", 40, history.HistoryPage{Messages: []history.SourceMessage{row}})
			if f.send(t.Context(), op) == nil {
				t.Fatal("excluded message created context")
			}
			if !f.r.pending.view.Messages[0].Excluded {
				t.Fatal("missing exclusion")
			}
			op.Drop, op.Context = op.Context, nil
			op.Cover = nil
			if err := f.send(t.Context(), op); err != nil {
				t.Fatal(err)
			}
			f.reopen(t)
			ps := f.c.view.Positions
			if len(ps.Anchors) != 0 || !slices.Equal(ps.Dropped, []int64{40}) || f.c.previous.Written != 0 {
				t.Fatal("did not retire excluded hit", ps)
			}
			q := f.anchors()
			q.Since = q.Since.Add(time.Minute)
			f.searchPage(t, q, hit)
			if len(f.c.view.Positions.Anchors) != 0 {
				t.Fatal("reintroduced excluded hit")
			}
			hit.Mine = true
			q.Since = q.Since.Add(time.Minute)
			f.searchPage(t, q, hit)
			if a := f.c.view.Positions.Anchors; len(a) != 1 || !a[0].Mine {
				t.Fatal("exclusion hid owner hit", a)
			}
		})
	}
}

func TestStepSearchHitWithoutDetails(t *testing.T) {
	f := filteredStep(t)
	hit := history.HistoryAnchor{Chat: "raw-thread", Position: "40", At: f.now}
	f.searchPage(t, f.anchors(), hit)
	if ps := f.c.view.Positions; ps == nil || len(ps.Anchors) != 1 || !ps.Anchors[0].Mine {
		t.Fatal("lost unclassified owner hit")
	}
	row := history.SourceMessage{ID: "x", Position: "40", At: f.now, Text: "unspecified"}
	op := f.positionRead(t, "around", 40, history.HistoryPage{Messages: []history.SourceMessage{row}}, 41)
	if f.r.pending.view.Messages[0].Mine {
		t.Fatal("search inferred the sender")
	}
	f.cover(t, op, 40, 41, false)
	if f.c.previous.Written != 2 {
		t.Fatal("lost the owner's context")
	}
}

func TestStepSearchMentionWithoutFlags(t *testing.T) {
	f := filteredStep(t)
	f.searchPage(t, f.anchors(), history.HistoryAnchor{Chat: "raw-thread", Position: "40", At: f.now, Mention: true})
	row := history.SourceMessage{ID: "x", Position: "40", At: f.now, Text: "mention"}
	op := f.positionRead(t, "around", 40, history.HistoryPage{Messages: []history.SourceMessage{row}})
	if !f.r.pending.view.Messages[0].Mention {
		t.Fatal("missing flags erased the search hit")
	}
	op.Keep, op.Context = op.Context, nil
	f.cover(t, op, 40, 40, false)
	if f.c.previous.Written != 1 || !f.c.view.Positions.Anchors[0].MentionChecked {
		t.Fatal("mention was not checked")
	}
}

func TestStepIsolatedReaction(t *testing.T) {
	f := filteredStep(t)
	row := history.SourceMessage{ID: "x", Position: "40", At: f.now, Text: "reaction", Reactions: []history.SourceReaction{{Key: "yes", Mine: true}}}
	f.searchPage(t, f.anchors(), history.HistoryAnchor{Chat: "raw-thread", Position: "40", At: f.now, Message: &row})
	if allowsPosition(f.c.view, "around", 41) {
		t.Fatal("reaction opened a window")
	}
	op := f.positionRead(t, "around", 40, history.HistoryPage{Messages: []history.SourceMessage{row}})
	op.Keep, op.Context = op.Context, nil
	f.cover(t, op, 40, 40, false)
	f.reopen(t)
	q := f.anchors()
	q.Since = q.Since.Add(time.Minute)
	f.searchPage(t, q, history.HistoryAnchor{Chat: "raw-thread", Position: "40", At: f.now, Message: &row})
	if f.c.previous.Written != 1 || len(f.c.view.Positions.Anchors) != 1 || f.c.view.Positions.Anchors[0].Kind != "reaction" || f.finish(t) != nil {
		t.Fatal("lost reaction or reopened a verified center")
	}
}

func TestStepOwnerTakesPrecedence(t *testing.T) {
	f := positionStep(t, 1, 4)
	hit := history.HistoryAnchor{Chat: "raw-thread", At: f.now, Position: "40", Mention: true, Message: &history.SourceMessage{Mentioned: true}}
	mine := hit
	mine.Mine = true
	f.searchPage(t, f.anchors(), hit, mine, hit)
	ps := f.c.view.Positions
	if len(ps.Anchors) != 1 || !ps.Anchors[0].Mine || allowsPosition(f.c.view, "around", 42) {
		t.Fatal("mention widened an owner window", ps)
	}
	f.cover(t, f.positionRead(t, "around", 40, history.HistoryPage{}, 39, 40, 41), 39, 41, true)
}

// Model independent windows so the expected coverage follows directly
// from the generated messages, without using the host's window helpers.
func TestStepMixedCompletion(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		f := filteredStep(t)
		n := rapid.IntRange(0, 5).Draw(rt, "hits")
		hits := make([]history.HistoryAnchor, n)
		for i := range hits {
			kind := rapid.SampledFrom([]string{"mine", "mention", "reaction"}).Draw(rt, "hit kind")
			hits[i] = history.HistoryAnchor{Chat: "raw-thread", At: f.now, Position: strconv.Itoa(10 + i*5), Mine: kind == "mine", Mention: kind == "mention"}
			if kind == "reaction" {
				hits[i].Message = &history.SourceMessage{At: f.now, Reactions: []history.SourceReaction{{Key: "ok", Mine: true}}}
			}
		}
		f.searchPage(t, f.anchors(), hits...)
		var want [][2]int64
		written := 0
		for i, hit := range hits {
			pos := int64(10 + i*5)
			deleted := rapid.Bool().Draw(rt, "deleted")
			excluded := !deleted && hit.Mention && rapid.Bool().Draw(rt, "excluded")
			reactionOnly := hit.Message != nil
			reacted := reactionOnly || rapid.Bool().Draw(rt, "reaction")
			lo, hi := pos-1, pos+1
			page := history.HistoryPage{ProvenLo: &lo, ProvenHi: &hi}
			for j := lo; j <= hi; j++ {
				if j == pos && deleted || j != pos && rapid.Bool().Draw(rt, "missing neighbor") {
					continue
				}
				id := strconv.FormatInt(j, 10)
				m := history.SourceMessage{At: hit.At, Position: id, ID: id, Text: id}
				if j == pos {
					m.Mine = hit.Mine
					m.Mentioned = hit.Mention
					if excluded {
						m.SenderType = "bot"
					}
					if reacted {
						m.Reactions = []history.SourceReaction{{Key: "ok", Mine: true}}
					}
				}
				page.Messages = append(page.Messages, m)
			}
			if len(page.Messages) == 0 {
				page = deletedPage(lo, hi)
			}
			if rapid.Bool().Draw(rt, "put down") {
				hold := f.positionRead(t, "around", pos, history.HistoryPage{Deferred: true, DeferredReason: "local_gap", Fill: "local"})
				if err := f.send(t.Context(), stepResponse{Op: "wait", Page: hold.Page}); err != nil || f.c.previous.State != history.HistoryDeferred {
					rt.Fatal("deferral", err)
				}
				f.h.fill = "ephemeral"
				f.reopen(t)
				if !f.c.view.ModeChanged || !slices.Equal(f.c.view.Positions.Have, want) {
					rt.Fatal("put-down lost progress")
				}
			}
			if rapid.Bool().Draw(rt, "wait") {
				hold := f.positionRead(t, "around", pos, history.HistoryPage{Deferred: true, DeferredReason: "local_gap", Retry: true})
				if err := f.send(t.Context(), stepResponse{Op: "wait", Page: hold.Page, UntilWait: f.now.Add(time.Minute)}); err != nil {
					rt.Fatal(err)
				}
				f.now = f.now.Add(time.Minute)
				f.reopen(t)
				if !slices.Equal(f.c.view.Positions.Have, want) {
					rt.Fatal("wait advanced coverage")
				}
			}
			op := f.positionRead(t, "around", pos, page)
			if f.send(t.Context(), stepResponse{Op: "wait", Page: op.Page}) == nil {
				rt.Fatal("put down a productive page")
			}
			op.Keep, op.Context = nil, nil
			for _, m := range f.r.pending.view.Messages {
				switch {
				case *m.Position == pos && (!excluded || reacted):
					op.Keep = append(op.Keep, m.Ref)
				case excluded || reactionOnly:
					op.Drop = append(op.Drop, m.Ref)
				default:
					op.Context = append(op.Context, m.Ref)
				}
			}
			op.Cover = &[2]int64{lo - 1, hi}
			if f.send(t.Context(), op) == nil {
				rt.Fatal("unproved edge")
			}
			if excluded {
				op.Cover = nil
			} else {
				op.Cover = &[2]int64{lo, hi}
				if reactionOnly {
					op.Cover = &[2]int64{pos, pos}
				}
				want = append(want, *op.Cover)
			}
			if err := f.send(t.Context(), op); err != nil {
				rt.Fatal("page", i, err)
			}
			written += len(op.Keep) + len(op.Context)
			if !slices.Equal(f.c.view.Positions.Have, want) || f.c.previous.Written != written {
				rt.Fatal("wrong checkpoint", f.c.view.Positions, want, f.c.previous.Written, written)
			}
		}
		if err := f.finish(t); err != nil || !f.c.previous.Finished() || !slices.Equal(f.c.view.Positions.Have, want) {
			rt.Fatal("incomplete", err, f.c.view.Positions)
		}
	})
}
