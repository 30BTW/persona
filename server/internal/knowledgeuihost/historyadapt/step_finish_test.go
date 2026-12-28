package historyadapt

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/kb"
)

func (f *stepFixture) finish(t *testing.T) error {
	t.Helper()
	return f.send(t.Context(), stepResponse{Op: "finish", Chat: f.c.view.Ref})
}

func (f *stepFixture) searchPage(t *testing.T, q stepResponse, hits ...history.HistoryAnchor) {
	t.Helper()
	f.h.hits = history.HistoryAnchors{Anchors: hits}
	if err := f.send(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	if err := f.send(t.Context(), stepResponse{Op: "commit", Page: f.r.pending.view.Ref}); err != nil {
		t.Fatal(err)
	}
}

func TestStepDirectionalFacts(t *testing.T) {
	for _, tt := range []struct {
		name, dir string
		page      history.HistoryPage
		rows      []int64
		end       bool
		edge      *int64
	}{
		{"empty before", "before", history.HistoryPage{More: true}, nil, true, nil},
		{"last before", "before", history.HistoryPage{Older: "35"}, []int64{39}, true, nil},
		{"older", "before", history.HistoryPage{More: true, Older: "0"}, []int64{39}, false, new(int64(0))},
		{"empty older", "before", history.HistoryPage{Older: "38"}, nil, false, new(int64(38))},
		{"wrong side", "before", history.HistoryPage{Older: "41", More: true}, nil, false, nil},
		{"opaque", "before", history.HistoryPage{More: true, Older: "private-cursor"}, nil, false, nil},
		{"last after", "after", history.HistoryPage{More: true}, []int64{41}, true, nil},
		{"newer", "after", history.HistoryPage{Newer: "42"}, []int64{41}, false, new(int64(42))},
		{"same position", "after", history.HistoryPage{Newer: "40"}, nil, false, nil},
		{"around", "around", history.HistoryPage{Newer: "41", Older: "39"}, []int64{40}, false, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := mentionStep(t, "40")
			op := f.positionRead(t, tt.dir, 40, tt.page, tt.rows...)
			page := f.r.pending.view
			if page.End != tt.end || !reflect.DeepEqual(page.Edge, tt.edge) {
				t.Fatalf("wrong page evidence: %+v", page)
			}
			if tt.name == "empty older" {
				f.cover(t, op, 38, 39, false)
				if !slices.Equal(f.c.view.Positions.Have, [][2]int64{{38, 39}}) {
					t.Fatal("did not use the issued edge")
				}
			}
		})
	}
}

func TestStepApprovedHorizon(t *testing.T) {
	f := newStepFixture(t, "group")
	approved := f.now
	f.searchPage(t, f.anchors())
	f.now = f.now.Add(time.Hour)
	if err := f.send(t.Context(), stepResponse{Op: "wait", UntilWait: f.now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	if !f.sourceView(t).ApprovedAt.Equal(approved) || !f.c.complete() {
		t.Fatal("the search horizon moved during the wait")
	}
	a := f.h.assets
	name := f.c.read.Source
	p, ok, err := a.LoadPlan(name)
	if !ok || err != nil {
		t.Fatal("plan", err)
	}
	if _, err = p.Approve(f.now); err != nil {
		t.Fatal(err)
	}
	if ok, err = a.Handoff(t.Context(), name, f.owner, false, p.ApprovedAt()); err != nil || !ok {
		t.Fatal("handoff", err)
	}
	f.reopen(t)
	if !f.sourceView(t).ApprovedAt.Equal(f.now) || f.c.complete() || f.finish(t) == nil {
		t.Fatal("new approval lost the intervening interval")
	}
	q := f.anchors()
	q.Since = approved
	f.searchPage(t, q)
	if !f.c.complete() || f.finish(t) != nil || !f.c.previous.Finished() {
		t.Fatal("could not finish after searching only the gap")
	}
}

func TestStepFinishWithoutRead(t *testing.T) {
	f := newStepFixture(t, "group")
	if f.finish(t) == nil {
		t.Fatal("accepted without a search")
	}
	f.searchPage(t, f.anchors())
	f.h.beforeReturn = func() { t.Fatal("finish issued a source read") }
	if f.c.view.Positions != nil {
		t.Fatal("empty search added a position")
	}
	if err := f.finish(t); err != nil || !f.c.previous.Finished() || f.c.previous.Read != 0 || f.c.previous.Written != 0 {
		t.Fatal("empty chat", err)
	}
	if f.finish(t) == nil {
		t.Fatal("finished twice")
	}
}

func TestStepFinishChecks(t *testing.T) {
	for _, bad := range []string{"whole", "ring", "stale owner", "generation", "stopped", "partial", "pending", "unfinished", "unavailable", "year"} {
		t.Run(bad, func(t *testing.T) {
			f := newStepFixture(t, "group")
			f.searchPage(t, f.anchors())
			switch bad {
			case "whole":
				f.c.view.Plan.Whole = true
			case "ring":
				f.c.view.Ring = []stepMessage{{Ref: "buffered"}}
			case "stale owner":
				f.owner = "other"
			case "generation":
				f.generation++
			case "stopped":
				f.store.ChangeHistoryConsent()()
			case "partial":
				f.c.source.view.Search[0].Partial = true
			case "pending":
				f.issue(t)
			case "unfinished":
				f.c.view.Positions = positionsOf(&history.PositionState{Anchors: []history.PositionAnchor{{Mine: true, At: f.now, Pos: 12}}})
			case "unavailable":
				f.c.source.view.Anchors = false
			case "year":
				f.c.view.Positions = positionsOf(&history.PositionState{Year: 2025})
			}
			if f.finish(t) == nil || f.c.previous.Finished() {
				t.Fatal("premature completion")
			}
		})
	}
}

func TestStepSeparateFinish(t *testing.T) {
	f := positionStep(t, 0, 0)
	f.searchPage(t, f.anchors(), history.HistoryAnchor{At: f.now, Chat: "raw-thread", Position: "40", Mine: true})
	op := f.positionRead(t, "around", 40, history.HistoryPage{}, 40)
	op.Finish = true
	if f.send(t.Context(), op) == nil {
		t.Fatal("accepted positional commit with finish flag")
	}
	op.Finish = false
	if err := f.send(t.Context(), op); err != nil || f.c.previous.Finished() {
		t.Fatal("cover", err)
	}
	if err := f.finish(t); err != nil || !f.c.previous.Finished() || f.c.previous.Read != 1 || f.c.previous.Written != 1 {
		t.Fatal("finish", err)
	}
}

func TestStepSinglePosition(t *testing.T) {
	t.Run("unchecked mention", func(t *testing.T) {
		f := mentionStep(t)
		lo, hi, ok := anchorBounds(f.c.view, f.c.view.Positions.Anchors[0].PositionAnchor)
		if !ok || lo != 100 || hi != 100 || allowsPosition(f.c.view, "around", 99) {
			t.Fatal("unchecked mention needs exactly one position")
		}
	})
	t.Run("reaction only", func(t *testing.T) {
		s := kb.Defaults()
		m := s.Messages.Rules[kb.RuleMentions]
		m.On = false
		s.Messages.Rules[kb.RuleMentions] = m
		f := newStepWithSelection(t, func() *kb.Selection { return &s }, "group")
		row := history.SourceMessage{ID: "one", Position: "40", Text: "one", At: f.now, Reactions: []history.SourceReaction{{Mine: true, Key: "yes"}}}
		f.searchPage(t, f.anchors(), history.HistoryAnchor{Chat: "raw-thread", Position: "40", At: f.now, Mention: true, Message: &row})
		if f.c.view.Plan.Mentions || !allowsPosition(f.c.view, "around", 40) || allowsPosition(f.c.view, "around", 41) {
			t.Fatal("reaction had no center or opened context")
		}
		op := f.positionRead(t, "around", 40, history.HistoryPage{Messages: []history.SourceMessage{row}})
		op.Keep, op.Context = op.Context, nil
		f.cover(t, op, 40, 40, true)
		if f.c.previous.Written != 1 {
			t.Fatal("reaction was not retained")
		}
	})
}

func TestStepExpiredWindow(t *testing.T) {
	f := mentionStep(t, "40")
	ps := copyPositions(f.c.view.Positions.saved())
	ps.Anchors[0].At = f.c.view.Cutoff.Add(-time.Second)
	ps.Anchors[1].At = f.c.view.Cutoff
	ps.Anchors[1].MentionChecked = true
	ps.Have = [][2]int64{{95, 105}}
	f.c.view.Positions = positionsOf(ps)
	if !allCovered(f.c.view, ps) || allowsPosition(f.c.view, "around", 40) {
		t.Fatal("expired window blocked completion or authorized a read")
	}
	ps.Have = nil
	if allCovered(f.c.view, ps) {
		t.Fatal("ignored a hit exactly at the cutoff")
	}
}

func TestStepPageExtendsWindow(t *testing.T) {
	for _, mine := range []bool{false, true} {
		f := positionStep(t, 2, 3)
		f.searchPage(t, f.anchors(), history.HistoryAnchor{At: f.now, Chat: "raw-thread", Position: "40", Mine: true})
		rows := []history.SourceMessage{
			{Position: "36", ID: "a", At: f.now, Text: "edge"},
			{Position: "38", ID: "b", At: f.now, Text: "hit", Mine: mine, Mentioned: !mine},
			{Position: "40", ID: "c", At: f.now, Text: "center", Mine: true},
		}
		op := f.positionRead(t, "around", 40, history.HistoryPage{Messages: rows})
		v := f.r.pending.view
		op.Context = []string{v.Messages[0].Ref}
		op.Keep = []string{v.Messages[1].Ref, v.Messages[2].Ref}
		f.cover(t, op, 36, 40, false)
		ps := f.c.view.Positions
		if len(ps.Anchors) != 2 || ps.Anchors[0].Mine != mine || ps.Anchors[0].MentionChecked == mine || f.c.previous.Written != 3 || f.finish(t) == nil {
			t.Fatal("same-page hit was ignored", ps)
		}
		if !mine {
			f.cover(t, f.positionRead(t, "before", 36, history.HistoryPage{}), 35, 35, false)
		}
		f.cover(t, f.positionRead(t, "after", 40, history.HistoryPage{}), 41, 42, true)
	}
}
