package claude

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/screen"
	"pgregory.net/rapid"
)

// historyRead is a read of the pane's history: from its beginning to its end, a read of the visible screen gives the
// picture it began with.
type historyRead struct {
	from, to time.Duration
	picture  *screen.Dialog
	taken    bool
}

// staleQuestion is a multi-select question on a terminal whose history is read now and then.
type staleQuestion struct {
	*tui
	t         *testing.T
	begun     time.Time
	reads     []historyRead
	submitted int
	blind     []string // keys pressed while the screen did not show the effect of the one before
}

func (q *staleQuestion) now() *screen.Dialog {
	if q.d == nil {
		return nil
	}
	d := *q.d
	d.Options = slices.Clone(d.Options)
	return &d
}

// look is what a read of the visible screen gives. Every look and key takes the pictures of the history reads begun by
// then, so each has the screen as it was when it began: nothing else changes it.
func (q *staleQuestion) look() *screen.Dialog {
	at, shown := time.Since(q.begun), q.now()
	for i := range q.reads {
		r := &q.reads[i]
		if at >= r.from && !r.taken {
			r.picture, r.taken = q.now(), true
		}
		if at >= r.from && at < r.to {
			shown = r.picture
		}
	}
	return shown
}

func (q *staleQuestion) act(m multiMove, name string) {
	if shown, now := q.look(), q.now(); (shown == nil) != (now == nil) || now != nil && !sameAnswer(shown, now) {
		q.blind = append(q.blind, name)
	}
	switch {
	case q.d == nil:
	case q.d.Review && name == "1":
		q.submitted++
		q.d = nil
	case q.d.Review:
	case name == "enter" && q.d.Cursor == screen.CursorSubmit:
		q.d = &screen.Dialog{Rev: "review", Review: true, Options: []screen.Option{{Key: "1", Label: "Submit answers"}, {Key: "2", Label: "Cancel"}}}
	default:
		q.press(q.t, m)
	}
}

func (q *staleQuestion) ports() DialogPorts {
	return DialogPorts{
		Read: func(context.Context, string) (*screen.Dialog, error) { return q.look(), nil },
		SendKeys: func(_ context.Context, _ string, keys ...string) error {
			for _, k := range keys {
				q.act(multiMove{keys: []string{k}}, k)
			}
			return nil
		},
		SendText: func(_ context.Context, _, text string) error {
			q.act(multiMove{text: text}, "text")
			return nil
		},
	}
}

// TestRapidStaleScreenMultiAnswer answers generated questions while the terminal's history is read at any time and for
// any long: no key goes in blind, success is the wanted answer submitted once with the keys it takes when nobody reads
// history, and an answer whose effects stay unseen ends in time.
func TestRapidStaleScreenMultiAnswer(t *testing.T) {
	questions := map[string]*screen.Dialog{}
	for _, name := range []string{"multiselect-100", "multiselect-checked-56", "multiselect-typed-100", "multiselect-on-submit-100"} {
		questions[name] = dialogFixture(t, name)
	}
	rapid.Check(t, func(rt *rapid.T) {
		question := questions[rapid.SampledFrom(slices.Sorted(maps.Keys(questions))).Draw(rt, "fixture")]
		want := map[string]bool{}
		for _, k := range []string{"1", "2", "3"} {
			want[k] = rapid.Bool().Draw(rt, k)
		}
		text := rapid.SampledFrom([]string{"", "另一个回答"}).Draw(rt, "text")
		var reads []historyRead
		at := time.Duration(0)
		for range rapid.IntRange(0, 3).Draw(rt, "reads") {
			from := at + time.Duration(rapid.IntRange(0, 4000).Draw(rt, "after"))*time.Millisecond
			at = from + time.Duration(rapid.IntRange(1, 20000).Draw(rt, "long"))*time.Millisecond
			reads = append(reads, historyRead{from: from, to: at})
		}
		run := func(reads []historyRead) (q *staleQuestion, took time.Duration, err error) {
			synctest.Test(t, func(t *testing.T) {
				q = &staleQuestion{tui: &tui{d: question}, t: t, begun: time.Now(), reads: reads}
				q.d = q.now()
				_, err = AnswerMulti(t.Context(), "w1:p1", q.look(), want, text, q.begun.Add(AnswerWait), q.ports())
				took = time.Since(q.begun)
			})
			return q, took, err
		}
		plain, usual, err := run(nil)
		if err != nil || plain.submitted != 1 {
			rt.Fatalf("with nobody reading history: %v after %v", err, plain.keys)
		}
		q, took, err := run(reads)
		if len(q.blind) != 0 {
			rt.Fatalf("pressed %v blind, after %v", q.blind, q.keys)
		}
		if limit := AnswerWait + usual + dialogStep; took > limit {
			rt.Fatalf("took %v, over %v", took, limit)
		}
		if n := len(q.keys); n > len(plain.keys) || !slices.Equal(q.keys, plain.keys[:n]) {
			rt.Fatalf("pressed %v, want the start of %v", q.keys, plain.keys)
		}
		if err == nil && (q.submitted != 1 || strings.Join(q.keys, " ") != strings.Join(plain.keys, " ")) {
			rt.Fatalf("said it was answered after %v, submitted %d times", q.keys, q.submitted)
		}
	})
}

// A question that is one of several goes on to the next one, or to the review page; every other dialog has no more keys.
func TestAfterAnswer(t *testing.T) {
	several := func(name string) *screen.Dialog {
		return screen.ParseDialog(screenText(t, "claude-2.1.316-"+name+".txt"))
	}
	question, review := several("questions-single-100"), several("questions-review-100")
	if len(question.Steps) == 0 || !review.Review {
		t.Fatalf("fixtures: %+v, %+v", question, review)
	}
	next := several("questions-multi-next-100")
	for _, c := range []struct {
		name     string
		answered *screen.Dialog
		key      string
		shows    []*screen.Dialog // what each read shows, the last one from then on
		keys     int
		fails    bool
	}{
		{"the next question", question, "1", []*screen.Dialog{question, next}, 0, false},
		{"the review page", question, "1", []*screen.Dialog{question, review, nil}, 1, false},
		{"unanswered questions left", question, "1", []*screen.Dialog{several("questions-review-incomplete-100")}, 0, false},
		{"the question stays on the screen", question, "1", []*screen.Dialog{question}, 0, true},
		{"no review page", question, "1", []*screen.Dialog{nil}, 0, true},
		{"the review page stays on the screen", question, "1", []*screen.Dialog{review}, 1, true},
		{"chat about it instead", question, "4", []*screen.Dialog{review}, 0, false},
		{"the review page's own card", review, "1", []*screen.Dialog{review}, 0, false},
		{"a permission", &screen.Dialog{Rev: "p", Options: []screen.Option{{Key: "1", Label: "Yes"}}}, "1", []*screen.Dialog{review}, 0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				keys := 0
				err := AfterAnswer(t.Context(), "w1:p1", c.answered, c.key, time.Now().Add(AnswerWait), DialogPorts{
					Read: func(context.Context, string) (*screen.Dialog, error) {
						d := c.shows[0]
						c.shows = c.shows[min(1, len(c.shows)-1):]
						return d, nil
					},
					SendKeys: func(context.Context, string, ...string) error { keys++; return nil },
				})
				if (err != nil) != c.fails || keys != c.keys {
					t.Fatalf("%v, pressed %d keys", err, keys)
				}
			})
		})
	}
}
