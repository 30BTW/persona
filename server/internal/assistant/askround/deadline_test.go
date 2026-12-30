package askround_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestParseDeadline(t *testing.T) {
	now := time.Date(2026, 11, 10, 8, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		in   string
		want time.Time
		err  bool
	}{
		{"", time.Time{}, false},
		{"90m", now.Add(90 * time.Minute), false},
		{"2026-11-10T18:00:00+08:00", time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC), false},
		{"2026-11-10T07:00:00Z", time.Time{}, true},
		{"800h", time.Time{}, true},
		{"tomorrow", time.Time{}, true},
	} {
		got, err := askround.ParseDeadline(tc.in, now)
		if (err != nil) != tc.err || !got.Equal(tc.want) {
			t.Errorf("ParseDeadline(%q) = %v, %v", tc.in, got, err)
		}
	}
}

func TestReadDeadlineArguments(t *testing.T) {
	now := time.Date(2026, 11, 10, 8, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ args, want string }{
		{`{"deadline":"1h","questions":[{"question":"Q","recommend":"A","options":[{"label":"A"},{"label":"B"}]}]}`, "reversible"},
		{`{"deadline":"1h","reversible":true,"questions":[{"question":"Q","options":[{"label":"A"},{"label":"B"}]}]}`, "recommend"},
		{`{"deadline":"1h","reversible":true,"questions":[{"question":"Q","recommend":"C","options":[{"label":"A"},{"label":"B"}]}]}`, "recommend"},
	} {
		var a askround.DeadlineArgs
		if err := json.Unmarshal([]byte(tc.args), &a); err != nil {
			t.Fatal(err)
		}
		if _, err := askround.ReadDeadline(a, now); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %v, want one about %q", tc.args, err, tc.want)
		}
	}
}

// A card whose recommended option grants execution is never answered by default, as an earlier server saved it too.
func TestDeadlineOfAGrantOnlyReminds(t *testing.T) {
	card := func(recommend string) proto.Interaction {
		return proto.Interaction{ToolName: "ask_user", ToolInput: json.RawMessage(`{"deadline":"2026-11-10T09:30:00Z","reversible":true,` +
			`"questions":[{"question":"Q","recommend":"` + recommend + `","options":[{"label":"Let it run","grants_execute":true},{"label":"Keep reading"}]}]}`)}
	}
	for recommend, reversible := range map[string]bool{"Let it run": false, "Keep reading": true} {
		if d, ok := askround.DeadlineOf(card(recommend)); !ok || d.At.IsZero() || d.Reversible != reversible {
			t.Errorf("recommend %q: deadline %+v %v, want reversible %v", recommend, d, ok, reversible)
		}
	}
}

func TestMarkRecommended(t *testing.T) {
	qs := []proto.Question{{Question: "Q", Options: []proto.QuestionOption{{Label: "A"}, {Label: "B", Description: "slower"}}}}
	at := time.Date(2026, 11, 10, 9, 30, 0, 0, time.UTC)
	askround.MarkRecommended(i18n.En, time.UTC, qs, askround.Deadline{At: at, Reversible: true, Recommends: []string{"B"}})
	if qs[0].Options[0].Description != "" || qs[0].Options[1].Label != "B" ||
		qs[0].Options[1].Description != "Recommended · taken if there is no answer by 11-10 09:30\nslower" {
		t.Fatalf("options %+v", qs[0].Options)
	}
}

// A recommend is kept when it names one of the question's options, with or without a deadline; reversible as the
// asker said it.
func TestRecommendAndKeepDecision(t *testing.T) {
	opts := []proto.QuestionOption{{Label: "A"}, {Label: "B"}}
	var a askround.DeadlineArgs
	_ = json.Unmarshal([]byte(`{"reversible":false,"questions":[{"recommend":" B "},{"recommend":"C"},{}]}`), &a)
	if got := []string{askround.Recommend(a, 0, opts), askround.Recommend(a, 1, opts), askround.Recommend(a, 2, opts), askround.Recommend(a, 3, opts)}; strings.Join(got, ",") != "B,,," {
		t.Fatalf("recommends %q", got)
	}
	var ix proto.Interaction
	askround.KeepDecision(&ix, a, askround.Deadline{})
	if ix.Deadline != nil || ix.Reversible == nil || *ix.Reversible {
		t.Fatalf("no deadline, reversible false: %+v %+v", ix.Deadline, ix.Reversible)
	}
	ix = proto.Interaction{}
	askround.KeepDecision(&ix, askround.DeadlineArgs{}, askround.Deadline{})
	if ix.Deadline != nil || ix.Reversible != nil {
		t.Fatalf("nothing said: %+v %+v", ix.Deadline, ix.Reversible)
	}
}

func TestExpiredQuestionDeadline(t *testing.T) {
	d := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name        string
		rec         askround.AskTodo
		wantDefault string
		wantZero    bool
	}{
		{"no deadline", askround.AskTodo{}, "", true},
		{"reversible recommended", askround.AskTodo{Deadline: d, Reversible: true, Recommends: []string{"A"}}, askround.DefaultTaken, false},
		{"irreversible", askround.AskTodo{Deadline: d, Reversible: false, Recommends: []string{"A"}}, askround.DefaultNever, false},
		{"default already handled", askround.AskTodo{Deadline: d, Reversible: true, Recommends: []string{"A"}, DueAt: d}, askround.DefaultNever, false},
		{"reversible without recommendation", askround.AskTodo{Deadline: d, Reversible: true}, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotAt, gotDefault := askround.ExpiredQuestionDeadline(tc.rec)
			if tc.wantZero {
				if !gotAt.IsZero() || gotDefault != "" {
					t.Fatalf("got %s/%q, want no deadline", gotAt, gotDefault)
				}
				return
			}
			if !gotAt.Equal(d) || gotDefault != tc.wantDefault {
				t.Fatalf("got %s/%q, want %s/%q", gotAt, gotDefault, d, tc.wantDefault)
			}
		})
	}
}

func TestDecisionDeadline(t *testing.T) {
	at := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	before, after := at.Add(-time.Hour), at.Add(time.Hour)
	for _, tc := range []struct {
		name                      string
		deadline, due             time.Time
		takes, ownerOnly, blocked bool
		want                      time.Time
		wantDefault               string
	}{
		{name: "none"},
		{name: "none, owner only", ownerOnly: true, wantDefault: askround.DefaultNever},
		{name: "taken at the deadline", deadline: at, takes: true, ownerOnly: true, want: at, wantDefault: askround.DefaultTaken},
		{name: "cannot be taken", deadline: at, want: at, wantDefault: askround.DefaultNever},
		{name: "default failed at the deadline", deadline: at, due: at, takes: true, want: at, wantDefault: askround.DefaultNever},
		{name: "reminded after it", deadline: at, due: after, want: at, wantDefault: askround.DefaultNever},
		{name: "handled before it", deadline: at, due: before, takes: true, wantDefault: askround.DefaultNever},
		{name: "answer blocked", deadline: at, takes: true, blocked: true, wantDefault: askround.DefaultNever},
	} {
		if got, def := askround.DecisionDeadline(tc.deadline, tc.due, tc.takes, tc.ownerOnly, tc.blocked); !got.Equal(tc.want) || def != tc.wantDefault {
			t.Errorf("%s: %v %q, want %v %q", tc.name, got, def, tc.want, tc.wantDefault)
		}
	}
}

// The deadline never runs past the card's own: a Claude Code hook card goes back to the terminal when it expires, so
// the question goes on a minute before that. A card with no real time it was asked has no deadline.
func TestQuestionDeadline(t *testing.T) {
	asked := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	ix := proto.Interaction{CreatedAt: asked, ExpiresAt: asked.Add(30 * time.Minute)}
	if at, ok := askround.QuestionDeadline(ix, 30*time.Minute); !ok || !at.Equal(asked.Add(29*time.Minute)) {
		t.Fatalf("capped deadline = %v %v", at, ok)
	}
	if at, ok := askround.QuestionDeadline(ix, 10*time.Minute); !ok || !at.Equal(asked.Add(10*time.Minute)) {
		t.Fatalf("deadline = %v %v", at, ok)
	}
	ix.ExpiresAt = time.Time{}
	if at, ok := askround.QuestionDeadline(ix, time.Hour); !ok || !at.Equal(asked.Add(time.Hour)) {
		t.Fatalf("deadline without expiry = %v %v", at, ok)
	}
	for _, zero := range []time.Time{{}, time.Unix(0, 0).UTC()} {
		if _, ok := askround.QuestionDeadline(proto.Interaction{CreatedAt: zero}, time.Minute); ok {
			t.Fatalf("a card asked at %v has a deadline", zero)
		}
	}
}

// A decision the owner keeps waiting never says its recommendation is taken, before its deadline or after it. Every other
// line is the one it was.
func TestDecisionDeadlineText(t *testing.T) {
	at := time.Date(2026, 11, 10, 9, 30, 0, 0, time.UTC)
	before, after := at.Add(-time.Hour), at.Add(time.Hour)
	text := func(now time.Time, manual, reversible, grants, waits bool) string {
		return askround.DecisionDeadlineText(i18n.En, time.UTC, at, time.Time{}, now, manual, reversible, grants, waits)
	}
	for _, now := range []time.Time{before, after} {
		for _, reversible := range []bool{true, false} {
			for _, grants := range []bool{true, false} {
				ordinary := askround.CardDeadlineText(i18n.En, time.UTC, at, reversible, grants, now)
				if got := text(now, false, reversible, grants, false); got != ordinary {
					t.Errorf("not kept waiting: %q, want %q", got, ordinary)
				}
				kept := reversible && !grants
				if got := text(now, false, reversible, grants, true); (got != ordinary) != kept {
					t.Errorf("kept waiting (reversible %v, grants %v): %q, ordinary %q", reversible, grants, got, ordinary)
				}
				if manual := text(now, true, reversible, grants, false); manual == ordinary || manual != text(now, true, reversible, grants, true) {
					t.Errorf("a recommendation only the terminal can carry out: %q", manual)
				}
			}
		}
	}
	if got := askround.DecisionDeadlineText(i18n.En, time.UTC, time.Time{}, time.Time{}, after, false, true, false, true); got != "" {
		t.Errorf("no deadline: %q", got)
	}
	for l, want := range map[i18n.Lang][2]string{
		i18n.En:     {"nothing is taken automatically; if it is still waiting for you then, you are reminded", "nothing was taken"},
		i18n.ZhHans: {"到期不会自动执行", "没有自动执行"},     // i18n-ignore
		i18n.Ja:     {"自動では実行しません", "実行していません"}, // i18n-ignore
	} {
		for i, now := range []time.Time{before, after} {
			if got := askround.DecisionDeadlineText(l, time.UTC, at, time.Time{}, now, false, true, false, true); !strings.Contains(got, want[i]) || !strings.Contains(got, "11-10 09:30") {
				t.Errorf("%s: %q, want %q", l, got, want[i])
			}
		}
	}
}

// Once a deadline was handled without a default nothing is taken at it, so no line promises that, whatever the setting is
// by then: the line and DecisionDeadline agree on "never".
func TestDecisionDeadlineTextOnceHandled(t *testing.T) {
	at := time.Date(2026, 11, 10, 9, 30, 0, 0, time.UTC)
	const promise = "takes the recommendation"
	for _, waits := range []bool{true, false} {
		text := func(handled, now time.Time) string {
			return askround.DecisionDeadlineText(i18n.En, time.UTC, at, handled, now, false, true, false, waits)
		}
		if got := text(time.Time{}, at.Add(-time.Hour)); strings.Contains(got, promise) == waits {
			t.Errorf("not handled yet, kept waiting %v: %q", waits, got)
		}
		// Reminded at the deadline, and handled before it because the owner asked for the background.
		for handled, want := range map[time.Time]string{at.Add(time.Minute): "nothing was taken", at.Add(-time.Hour): "Never taken by default"} {
			got := text(handled, at.Add(2*time.Minute))
			if _, def := askround.DecisionDeadline(at, handled, !waits, true, false); def != askround.DefaultNever {
				t.Fatalf("listed as %q", def)
			}
			if strings.Contains(got, promise) || !strings.Contains(got, want) {
				t.Errorf("handled at %v, kept waiting %v: %q, want %q", handled, waits, got, want)
			}
		}
	}
	for l, want := range map[i18n.Lang]string{i18n.En: "nothing was taken", i18n.ZhHans: "没有自动执行", i18n.Ja: "実行していません"} { // i18n-ignore
		if got := askround.DecisionDeadlineText(l, time.UTC, at, at, at, false, true, false, false); !strings.Contains(got, want) || !strings.Contains(got, "11-10 09:30") {
			t.Errorf("%s: %q, want %q", l, got, want)
		}
	}
}
