package inputbox

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/nwverse/persona/server/internal/testkit"
	"pgregory.net/rapid"
)

func TestEmptyBoxOnAScreen(t *testing.T) {
	for screen, want := range map[string]bool{
		"────\n❯ \n────\n  ? for shortcuts":                                         true,
		"────\n❯ Try \"create a util logging.py that...\"\n────\n  ? for shortcuts": true,
		"────\n❯ half-typed draft\n────\n  ? for shortcuts":                         false,
		"no prompt here": false,
	} {
		text, ok := Text(screen)
		if got := ok && Empty(text); got != want {
			t.Errorf("the box of %q is empty: %v", screen, got)
		}
	}
}

// TestRapidText reads any screen without a panic, and a typed draft never as an empty box.
func TestRapidText(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		screen := rapid.String().Draw(rt, "screen")
		if text, ok := Text(screen); !ok && text != "" {
			rt.Fatalf("text %q of a screen without a box: %q", text, screen)
		}
		_ = Empty(screen)
		draft := rapid.SampledFrom([]string{"half-typed draft", "fix this bug", "hello world"}).Draw(rt, "draft")
		if text, ok := Text("────\n❯ " + draft + "\n────\n  ? for shortcuts"); !ok || text != draft || Empty(text) {
			rt.Fatalf("typed draft %q read as %q", draft, text)
		}
	})
}

// The probe tells Claude's suggestion from typed text and leaves the box as it found it; anything it cannot read as
// one or the other stops it, and it never presses a backspace it cannot see the need for.
func TestProbe(t *testing.T) {
	ctx := context.Background()
	text := func(s *testkit.ClaudeBox) string {
		b, _ := s.Read(ctx)
		got, _ := Text(b)
		return got
	}
	for _, c := range []struct {
		name          string
		sim           *testkit.ClaudeBox
		want          Verdict
		keys          string // what the probe typed, joined by |
		cursorFromEnd int
	}{
		{name: "suggestion", sim: testkit.NewClaudeBox("run the tests", ""), want: Suggestion(), keys: "z|\x7f"},
		{name: "suggestion starting with the sentinel", sim: testkit.NewClaudeBox("zip the logs", ""), want: Suggestion(), keys: "z|\x7f"},
		{name: "draft", sim: testkit.NewClaudeBox("run the tests", "fix the flaky test"), want: Draft(), keys: "z|\x7f"},
		{name: "draft ending in spaces", sim: testkit.NewClaudeBox("", "fix the test   "), want: Draft(), keys: "z|\x7f"},
		{name: "draft of two lines", sim: testkit.NewClaudeBox("", "line one\nline two"), want: Draft(), keys: "z|\x7f"},
		{name: "draft with the cursor inside", sim: testkit.NewClaudeBox("", "abc"), want: Draft(), keys: "z|\x7f", cursorFromEnd: 2},
		{name: "draft of the sentinel's letter", sim: testkit.NewClaudeBox("", "zz"), want: Draft(), keys: "z|\x7f"},
		{name: "suggestion taken with Tab", sim: testkit.NewClaudeBox("run the tests", "run the tests"), want: Draft(), keys: "z|\x7f"},
	} {
		synctest.Test(t, func(t *testing.T) {
			t.Log(c.name)
			c.sim.Cursor -= c.cursorFromEnd
			before := text(c.sim)
			typed := string(c.sim.Typed)
			v, why := Probe(ctx, c.sim, before)
			if v != c.want {
				t.Fatalf("verdict %v (%s), want %v", v, why, c.want)
			}
			if got := strings.Join(c.sim.TypedKeys, "|"); got != c.keys {
				t.Fatalf("typed %q, want %q", got, c.keys)
			}
			if string(c.sim.Typed) != typed || text(c.sim) != before {
				t.Fatalf("box left as %q (%q), was %q (%q)", string(c.sim.Typed), text(c.sim), typed, before)
			}
		})
	}

	synctest.Test(t, func(t *testing.T) {
		// vim mode's NORMAL state ignores the key: nothing changes, so nothing is erased.
		s := testkit.NewClaudeBox("", "fix it")
		s.Normal = true
		if v, why := Probe(ctx, s, text(s)); v != Unclear() || strings.Join(s.TypedKeys, "|") != "z" {
			t.Fatalf("NORMAL state: %v (%s), typed %q", v, why, s.TypedKeys)
		}
		// The box changed between the caller's read and the probe's (someone typing at the computer): nothing typed.
		s = testkit.NewClaudeBox("run the tests", "")
		if v, _ := Probe(ctx, s, "run the test"); v != Unclear() || len(s.TypedKeys) != 0 {
			t.Fatalf("changed box: %v, typed %q", v, s.TypedKeys)
		}
		// The key showed as something else (someone typed with it): the sentinel is not erased on a guess.
		s = testkit.NewClaudeBox("run the tests", "")
		s.OnType = func(s *testkit.ClaudeBox, text string) { s.Typed = []rune("hz") }
		if v, _ := Probe(ctx, s, text(s)); v != Unclear() || strings.Join(s.TypedKeys, "|") != "z" {
			t.Fatalf("other change: %v, typed %q", v, s.TypedKeys)
		}
		// The backspace did not bring the box back: cannot tell, whatever the sentinel showed.
		s = testkit.NewClaudeBox("", "fix it")
		s.OnType = func(s *testkit.ClaudeBox, text string) {
			if text == sentinel {
				s.Typed = append(s.Typed, 'z')
			} else {
				s.Typed = []rune("fix i")
			}
		}
		if v, _ := Probe(ctx, s, text(s)); v != Unclear() {
			t.Fatalf("backspace that took more: %v", v)
		}
		// A screen that cannot be read stops the probe before anything is typed.
		s = testkit.NewClaudeBox("run the tests", "")
		s.ReadErr = errors.New("terminal_handle_stale")
		if v, _ := Probe(ctx, s, "run the tests"); v != Unclear() || len(s.TypedKeys) != 0 {
			t.Fatalf("unreadable: %v, typed %q", v, s.TypedKeys)
		}
	})
}

// Clearing a draft for "clear and send" (#19340): the box is probed again, cleared with ctrl+k ctrl+u, and must then be
// empty or show only Claude's suggestion (probed once more). Anything else stops it with what the box shows.
func TestClear(t *testing.T) {
	ctx := context.Background()
	text := func(s *testkit.ClaudeBox) string {
		b, _ := s.Read(ctx)
		got, _ := Text(b)
		return got
	}
	const probe, clear = "z|\x7f", "\x0b|\x15"
	for _, c := range []struct {
		name          string
		sim           *testkit.ClaudeBox
		cursorFromEnd int
		want          Verdict
		left, keys    string
	}{
		{name: "draft over a suggestion", sim: testkit.NewClaudeBox("run the tests", "fix the flaky test"), want: Suggestion(),
			keys: probe + "|" + clear + "|" + probe},
		{name: "draft, the cursor inside", sim: testkit.NewClaudeBox("run the tests", "abcdef"), cursorFromEnd: 3, want: Suggestion(),
			keys: probe + "|" + clear + "|" + probe},
		{name: "draft, no suggestion after", sim: testkit.NewClaudeBox("", "fix the test   "), want: Suggestion(), keys: probe + "|" + clear},
		{name: "the suggestion after all", sim: testkit.NewClaudeBox("run the tests", ""), want: Suggestion(), keys: probe},
		// Never handed in (OneRow), but should it be: the confirmation finds the first row left.
		{name: "draft of two rows", sim: testkit.NewClaudeBox("run the tests", "line one\nline two"), want: Draft(), left: "line one",
			keys: probe + "|" + clear + "|" + probe},
	} {
		synctest.Test(t, func(t *testing.T) {
			t.Log(c.name)
			c.sim.Cursor -= c.cursorFromEnd
			v, left, why := Clear(ctx, c.sim, text(c.sim))
			if v != c.want || left != c.left {
				t.Fatalf("verdict %v left %q (%s), want %v %q", v, left, why, c.want, c.left)
			}
			if got := strings.Join(c.sim.TypedKeys, "|"); got != c.keys {
				t.Fatalf("typed %q, want %q", got, c.keys)
			}
			if c.want == Suggestion() && strings.TrimSpace(string(c.sim.Typed)) != "" {
				t.Fatalf("left typed %q", string(c.sim.Typed))
			}
		})
	}

	synctest.Test(t, func(t *testing.T) {
		// The box shows other text than the draft the user chose to clear: nothing typed, nothing cleared.
		s := testkit.NewClaudeBox("", "fix the flaky test, then run it")
		if v, left, _ := Clear(ctx, s, "fix the flaky test"); v != Unclear() || left != "fix the flaky test" || len(s.TypedKeys) != 0 {
			t.Fatalf("other text: %v %q, typed %q", v, left, s.TypedKeys)
		}
		// The clear's keys change nothing (a box that ignores them): the box does not settle into anything else.
		s = testkit.NewClaudeBox("", "fix it")
		s.OnType = func(s *testkit.ClaudeBox, text string) {
			switch text {
			case sentinel:
				s.Typed = append(s.Typed, 'z')
			case backspace:
				s.Typed = s.Typed[:len(s.Typed)-1]
			}
		}
		if v, left, _ := Clear(ctx, s, "fix it"); v != Unclear() || left != "fix it" || strings.Join(s.TypedKeys, "|") != probe+"|"+clear {
			t.Fatalf("ignored clear: %v %q, typed %q", v, left, s.TypedKeys)
		}
		if string(s.Typed) != "fix it" {
			t.Fatalf("box left as %q", string(s.Typed))
		}
		// Someone types into the box right after the clear: it is not taken for free.
		s = testkit.NewClaudeBox("", "fix it")
		cleared := false
		s.OnType = func(s *testkit.ClaudeBox, text string) {
			switch {
			case text == sentinel && !cleared:
				s.Typed = append(s.Typed, 'z')
			case text == backspace && !cleared:
				s.Typed = s.Typed[:len(s.Typed)-1]
			case text == clearKeys[1]:
				cleared, s.Typed = true, []rune("new words")
			}
		}
		if v, left, _ := Clear(ctx, s, "fix it"); v == Suggestion() || left != "new words" {
			t.Fatalf("typed after the clear: %v %q", v, left)
		}
	})
}
