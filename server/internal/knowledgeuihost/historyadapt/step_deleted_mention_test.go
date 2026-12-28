package historyadapt

import (
	"errors"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/kb"
	"pgregory.net/rapid"
)

func positionStep(t *testing.T, mine, mention int) *stepFixture {
	t.Helper()
	s := kb.Defaults()
	for key, width := range map[string]int{kb.RuleMine: mine, kb.RuleMentions: mention} {
		r := s.Messages.Rules[key]
		r.Context = &width
		s.Messages.Rules[key] = r
	}
	return newStepWithSelection(t, func() *kb.Selection { return &s }, "group")
}

func mentionStep(t *testing.T, mine ...string) *stepFixture {
	t.Helper()
	f := positionStep(t, 2, 5)
	hits := []history.HistoryAnchor{{Chat: "raw-thread", At: f.now, Position: "100", Mention: true}}
	for _, pos := range mine {
		hits = append(hits, history.HistoryAnchor{Chat: "raw-thread", At: f.now, Position: pos, Mine: true})
	}
	f.h.hits = history.HistoryAnchors{Anchors: hits}
	if err := f.send(t.Context(), f.anchors()); err != nil {
		t.Fatal(err)
	}
	if err := f.send(t.Context(), stepResponse{Op: "commit", Page: f.r.pending.view.Ref}); err != nil {
		t.Fatal(err)
	}
	return f
}

func deletedPage(lo, hi int64) history.HistoryPage {
	return history.HistoryPage{Deferred: true, DeferredReason: "history_around_incomplete", ProvenLo: &lo, ProvenHi: &hi}
}

// Read through the connector adapter. The commit can name only the page and
// its message references. All deletion evidence must come from that read.
func (f *stepFixture) positionRead(t *testing.T, dir string, center int64, page history.HistoryPage, live ...int64) stepResponse {
	t.Helper()
	for _, pos := range live {
		id := strconv.FormatInt(pos, 10)
		page.Messages = append(page.Messages, history.SourceMessage{At: f.now, ID: id, Position: id, Text: id, Mine: pos == 40})
	}
	f.h.answer = page
	if err := f.send(t.Context(), stepResponse{Op: "read", Chat: f.c.view.Ref, Direction: dir, Position: &center, Limit: max(1, len(live))}); err != nil {
		t.Fatal(err)
	}
	op := stepResponse{Op: "commit", Page: f.r.pending.view.Ref, Cover: &[2]int64{center, center}}
	for _, row := range f.r.pending.view.Messages {
		if row.Mine {
			op.Keep = append(op.Keep, row.Ref)
		} else {
			op.Context = append(op.Context, row.Ref)
		}
	}
	return op
}

func (f *stepFixture) cover(t *testing.T, op stepResponse, lo, hi int64, finish bool) {
	t.Helper()
	op.Cover = &[2]int64{lo, hi}
	if err := f.send(t.Context(), op); err != nil {
		t.Fatalf("cover [%d,%d]: %v", lo, hi, err)
	}
	if finish {
		if err := f.finish(t); err != nil {
			t.Fatal("finish", err)
		}
	}
}

func TestStepDeletedMentionEmptyProof(t *testing.T) {
	f := mentionStep(t, "40")
	f.cover(t, f.positionRead(t, "around", 100, deletedPage(98, 102)), 98, 102, false)
	f.reopen(t)
	ps := f.c.view.Positions
	if !ps.Anchors[1].MentionChecked || ps.Anchors[0].MentionChecked || f.c.view.Read != 0 {
		t.Fatalf("wrong persisted check: %+v", ps)
	}
	f.cover(t, f.positionRead(t, "after", 102, history.HistoryPage{}, 103, 104, 105), 103, 105, false)
	f.cover(t, f.positionRead(t, "before", 98, history.HistoryPage{}, 95, 96, 97), 95, 97, false)
	f.cover(t, f.positionRead(t, "around", 40, history.HistoryPage{}, 38, 39, 40, 41, 42), 38, 42, true)
	if !f.c.previous.Finished() || f.c.previous.Written != 11 || !slices.Equal(f.c.view.Positions.Have, [][2]int64{{38, 42}, {95, 105}}) {
		t.Fatalf("lost surviving context or earlier anchor: %+v", f.c.previous)
	}
}

func TestStepDeletedMentionLateCheck(t *testing.T) {
	for _, live := range [][]int64{nil, {99}} {
		f := mentionStep(t, "99")
		st := f.c.previous
		st.Positions.Have = [][2]int64{{97, 101}}
		if err := f.h.assets.PutHistoryState(f.c.id, st); err != nil {
			t.Fatal(err)
		}
		f.reopen(t)
		page := deletedPage(100, 100)
		if len(live) != 0 {
			page.Deferred, page.DeferredReason = false, ""
		}
		f.cover(t, f.positionRead(t, "around", 100, page, live...), 100, 100, false)
		got := f.c.view.Positions
		if f.h.raw.Limit != 1 || !got.Anchors[1].MentionChecked || !slices.Equal(got.Have, st.Positions.Have) || f.c.view.Read != 0 {
			t.Fatalf("late check moved progress: %+v", got)
		}
	}
}

func TestStepDeletedMentionNewest(t *testing.T) {
	f := mentionStep(t, "40")
	page := history.HistoryPage{ProvenLo: new(int64(100)), ProvenHi: new(int64(105))}
	f.cover(t, f.positionRead(t, "around", 100, page, 95, 96, 97, 98, 99), 95, 105, false)
	f.cover(t, f.positionRead(t, "around", 40, history.HistoryPage{}, 38, 39, 40, 41, 42), 38, 42, true)
	if !f.c.previous.Finished() || f.c.previous.Written != 10 || !f.c.view.Positions.Anchors[1].MentionChecked {
		t.Fatalf("deleted newest anchor blocked earlier work: %+v", f.c.previous)
	}
}

func TestStepDeletedMentionStraddled(t *testing.T) {
	f := mentionStep(t)
	op := f.positionRead(t, "around", 100, history.HistoryPage{}, 95, 96, 97, 98, 99, 101, 102, 103, 104, 105)
	f.cover(t, op, 95, 105, true)
	if !f.c.previous.Finished() || !f.c.view.Positions.Anchors[0].MentionChecked || f.c.previous.Written != 10 {
		t.Fatalf("lost straddling context: %+v", f.c.previous)
	}
}

func TestStepDeletedMentionInvalidProof(t *testing.T) {
	empty := deletedPage(98, 102)
	noLow, noHigh, retry, unreadable := empty, empty, empty, empty
	noLow.ProvenLo, noHigh.ProvenHi, retry.Retry, unreadable.Unreadable = nil, nil, true, true
	for _, tc := range []struct {
		name, dir string
		center    int64
		page      history.HistoryPage
		live      []int64
	}{
		{"missing", "around", 100, history.HistoryPage{Deferred: true, DeferredReason: empty.DeferredReason}, nil},
		{"no low", "around", 100, noLow, nil},
		{"no high", "around", 100, noHigh, nil},
		{"inverted", "around", 100, deletedPage(102, 98), nil},
		{"negative", "around", 100, deletedPage(-1, 102), nil},
		{"misses center", "around", 103, deletedPage(98, 102), nil},
		{"retry", "around", 100, retry, nil},
		{"unreadable", "around", 100, unreadable, nil},
		{"one side", "around", 100, history.HistoryPage{}, []int64{101, 102}},
		{"before boundary", "before", 101, history.HistoryPage{}, []int64{99, 101}},
		{"after boundary", "after", 99, history.HistoryPage{}, []int64{99, 101}},
		{"live nonmention", "around", 100, history.HistoryPage{}, []int64{99, 100, 101}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := mentionStep(t, "97", "103")
			before := copyPositions(f.c.view.Positions.saved())
			op := f.positionRead(t, tc.dir, tc.center, tc.page, tc.live...)
			op.Cover = &[2]int64{100, 100}
			if f.send(t.Context(), op) == nil {
				t.Fatal("invalid evidence accepted")
			}
			st, _, err := f.h.assets.HistoryState(f.c.id)
			if err != nil || !reflect.DeepEqual(before, st.Positions) || !reflect.DeepEqual(before, f.c.view.Positions.saved()) || st.Written != 0 {
				t.Fatal("rejection changed the checkpoint", err)
			}
		})
	}
	t.Run("source error", func(t *testing.T) {
		f := mentionStep(t)
		f.h.answer, f.h.readErr = empty, errors.New("read failed")
		err := f.send(t.Context(), stepResponse{Op: "read", Chat: f.c.view.Ref, Direction: "around", Position: new(int64(100))})
		if err != nil || f.r.pending == nil || f.r.pending.view.Reason != "error" || f.r.pending.view.ProvenLo != nil || f.c.view.Positions.Anchors[0].MentionChecked {
			t.Fatal("failed source read issued a proof", err)
		}
	})
	t.Run("duplicate", func(t *testing.T) {
		f := mentionStep(t)
		f.cover(t, f.positionRead(t, "around", 100, empty), 98, 102, false)
		if f.send(t.Context(), f.positionRead(t, "around", 100, empty)) == nil {
			t.Fatal("already checked and covered")
		}
	})
}

func TestStepDeletedMentionProofProperty(t *testing.T) {
	at := time.Unix(100, 0)
	rapid.Check(t, func(rt *rapid.T) {
		lo := rapid.Int64Range(0, 20).Draw(rt, "lo")
		hi := rapid.Int64Range(20, 40).Draw(rt, "hi")
		certified := rapid.Bool().Draw(rt, "certified")
		live := rapid.SliceOfDistinct(rapid.Int64Range(0, 40), func(p int64) int64 { return p }).Draw(rt, "live")
		if len(live) == 0 {
			certified = true
		}
		ps := &history.PositionState{}
		for pos := int64(0); pos <= 40; pos++ {
			if pos == 20 || rapid.Bool().Draw(rt, "hit") {
				ps.Anchors = append(ps.Anchors, history.PositionAnchor{Pos: pos, At: at, Mine: pos == 20 || rapid.Bool().Draw(rt, "mine")})
			}
		}
		c := &boundChat{view: stepChat{Cutoff: at, Plan: history.ReadPlan{Mine: true, Context: 20, Mentions: true, MentionContext: 5}, Positions: positionsOf(ps)}}
		c.rules.Excluded = func(history.SourceMessage) bool { return false }
		p := issuedPage{chat: c, view: stepPage{Direction: "around", Position: new(int64(20))}}
		cover := int64(20)
		if certified {
			p.view.ProvenLo, p.view.ProvenHi = &lo, &hi
			p.view.Deferred, p.view.Reason = len(live) == 0, "history_around_incomplete"
		} else {
			cover = live[0]
		}
		for _, pos := range live {
			p.view.Messages = append(p.view.Messages, stepMessage{Position: &pos, At: at})
			p.body = append(p.body, history.SourceMessage{Position: strconv.FormatInt(pos, 10), At: at})
		}
		got, ok := p.covered(&[2]int64{cover, cover})
		if !ok {
			rt.Fatal("valid page rejected")
		}
		for i, a := range ps.Anchors {
			left, right := false, false
			for _, pos := range live {
				left, right = left || pos < a.Pos, right || pos > a.Pos
			}
			want := !a.Mine && !slices.Contains(live, a.Pos) && (certified && lo <= a.Pos && a.Pos <= hi || left && right)
			if a.MentionChecked || got.Anchors[i].MentionChecked != want {
				rt.Fatalf("pos %d, mine %t, want checked %t, live %v", a.Pos, a.Mine, want, live)
			}
		}
	})
}
