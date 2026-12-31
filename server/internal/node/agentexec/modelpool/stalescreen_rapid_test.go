package modelpool

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// historyRead is a read of the pane's history: from its beginning to its end, a read of the visible screen gives the
// picture it began with.
type historyRead struct {
	from, to time.Duration
	picture  string
}

// staleClaude is a Claude Code terminal whose history is read now and then, on a clock that only Wait moves.
type staleClaude struct {
	*fakeTerminal
	now   time.Duration
	cycle []string
	mode  string
	reads []historyRead
	keys  int
	blind int // keys pressed while the screen did not show the effect of the one before
}

func (c *staleClaude) look() string {
	for i := range c.reads {
		if r := &c.reads[i]; c.now >= r.from && c.now < r.to {
			if r.picture == "" {
				r.picture = modeFooter(c.mode)
			}
			return r.picture
		}
	}
	return modeFooter(c.mode)
}

func (c *staleClaude) ReadPane(context.Context, string) (string, error) { return c.look(), nil }

func (c *staleClaude) SendKeys(context.Context, string, ...string) error {
	if c.look() != modeFooter(c.mode) {
		c.blind++
	}
	c.keys++
	c.mode = c.cycle[(slices.Index(c.cycle, c.mode)+1)%len(c.cycle)]
	return nil
}

func (c *staleClaude) Wait(d time.Duration) {
	for end := c.now + d; c.now < end; c.look() { // a history read that begins meanwhile takes its picture
		c.now += min(10*time.Millisecond, end-c.now)
	}
}

// modeList is what the node lists for the session in the terminal, and how it presses and corrects a mode.
type modeList struct {
	picks TerminalPicks
	site  ModeSite
	mode  string
}

func (l *modeList) drive(t *testing.T, c *staleClaude, target string) (bool, error) {
	changed, shown, err := DriveTuiMode(t.Context(), c, l.site.pane, target, c.Wait)
	if changed && err != nil {
		l.mode = shown
	}
	l.picks.FinishDrive(l.site, shown, changed, err)
	return changed, err
}

func (l *modeList) see(r ModeRead, text string) {
	if id, mode := r.Correction(text); id != "" && l.picks.Consume(r, l.site) {
		l.mode = mode
	}
}

func modeFooter(mode string) string {
	return "────────────\n❯ \n────────────\n" + map[string]string{
		"default": "? for shortcuts", "acceptEdits": "accept edits on", "plan": "plan mode on",
		"auto": "auto mode on", proto.ModeBypass: "bypass permissions on",
	}[mode] + "\n"
}

// TestRapidStaleScreenModeSwitch changes the mode of generated terminals while their history is read at any time and
// for any long: no key goes in blind, the change ends in time, success is the requested mode in the fewest keys, one
// history read of herdr's length never fails it, and after a failure the list follows the terminal.
func TestRapidStaleScreenModeSwitch(t *testing.T) {
	const pane, longest = "w1:p1", 15 * time.Second
	rapid.Check(t, func(rt *rapid.T) {
		cycle := slices.Clone(tuiModeCycle[:rapid.IntRange(2, len(tuiModeCycle)).Draw(rt, "cycle")])
		start := rapid.IntRange(0, len(cycle)-1).Draw(rt, "start")
		target := rapid.SampledFrom(tuiModeCycle).Draw(rt, "target")
		c := &staleClaude{fakeTerminal: &fakeTerminal{}, cycle: cycle, mode: cycle[start]}
		var stale, at time.Duration
		for range rapid.IntRange(0, 3).Draw(rt, "history reads") {
			from := at + time.Duration(rapid.IntRange(0, 3000).Draw(rt, "gap ms"))*time.Millisecond
			at = from + time.Duration(rapid.IntRange(1, 30_000).Draw(rt, "lasts ms"))*time.Millisecond
			c.reads, stale = append(c.reads, historyRead{from: from, to: at}), stale+at-from
		}
		list := &modeList{site: NewModeSite("s1", pane, 1, record.PaneRun{}, time.Time{}, "", 0, ""), mode: cycle[start]}
		c.look()

		changed, err := list.drive(t, c, target)
		away := -1
		if i := slices.Index(cycle, target); i >= 0 {
			away = (i - start + len(cycle)) % len(cycle)
		}
		switch {
		case c.blind > 0:
			rt.Fatalf("%d of %d keys went in blind", c.blind, c.keys)
		case c.now >= 20*time.Second: // planThenSet
			rt.Fatalf("took %v", c.now)
		case changed != (c.keys > 0):
			rt.Fatalf("changed = %v after %d keys", changed, c.keys)
		case err == nil && (c.mode != target || c.keys != away):
			rt.Fatalf("done in %s after %d keys, want %s after %d", c.mode, c.keys, target, away)
		case err != nil && away >= 0 && stale <= longest:
			rt.Fatalf("failed after %v of history reads: %v", stale, err)
		case away >= 0 && c.keys > away:
			rt.Fatalf("%d keys, past the target %d away", c.keys, away)
		case err == nil || !changed:
			return
		}
		c.now = max(c.now, at) // the history was read
		list.see(list.picks.BeforeRead(pane), c.look())
		if list.mode != c.mode {
			rt.Fatalf("lists %s, the terminal is in %s", list.mode, c.mode)
		}
	})
}

// TestSeeModeFollowsOnlyAFailedChange: a screen says the session's mode only when its read began after the change that
// failed in its pane, once, and only for the run that change was pressed in.
func TestSeeModeFollowsOnlyAFailedChange(t *testing.T) {
	const pane = "w1:p1"
	started := time.Unix(1, 0)
	run := record.NewPaneRun(started)
	site := NewModeSite("s1", pane, 1, run, started, "i1", 7, "p1")
	fail := func(t *testing.T, l *modeList) {
		t.Helper()
		c := &staleClaude{fakeTerminal: &fakeTerminal{}, cycle: tuiModeCycle, mode: "acceptEdits", reads: []historyRead{{to: time.Hour}}}
		if changed, err := l.drive(t, c, "auto"); !changed || err == nil || c.keys != 1 {
			t.Fatalf("changed=%v err=%v keys=%d", changed, err, c.keys)
		}
		if l.mode != "acceptEdits" {
			t.Fatalf("lists %s, the terminal last showed acceptEdits", l.mode)
		}
	}
	want := func(t *testing.T, l *modeList, r ModeRead, text, mode string) {
		t.Helper()
		if l.see(r, text); l.mode != mode {
			t.Fatalf("lists %s after %q, want %s", l.mode, text, mode)
		}
	}
	l := &modeList{site: site, mode: "default"} // the user pressed shift+tab at the computer
	early := l.picks.BeforeRead(pane)
	fail(t, l)
	want(t, l, early, modeFooter("plan"), "acceptEdits") // its read began before the failure
	first := l.picks.BeforeRead(pane)
	fail(t, l)
	want(t, l, first, modeFooter("plan"), "acceptEdits") // a new failure, though it shows the same
	now := l.picks.BeforeRead(pane)
	want(t, l, l.picks.BeforeRead("w1:p2"), modeFooter("plan"), "acceptEdits")
	want(t, l, now, modeFooter("acceptEdits"), "acceptEdits") // the old picture settles nothing
	want(t, l, now, "a dialog hides the footer", "acceptEdits")
	again := record.NewPaneRun(started)
	for _, other := range []ModeSite{
		NewModeSite("s2", pane, 1, run, started, "i1", 7, "p1"),
		NewModeSite("s1", "w1:p2", 1, run, started, "i1", 7, "p1"),
		NewModeSite("s1", pane, 2, run, started, "i1", 7, "p1"),
		NewModeSite("s1", pane, 1, again, started, "i1", 7, "p1"), // confirmed again in the same instant
		NewModeSite("s1", pane, 1, run, started.Add(1), "i1", 7, "p1"),
		NewModeSite("s1", pane, 1, run, started, "i2", 7, "p1"),
		NewModeSite("s1", pane, 1, run, started, "i1", 8, "p1"),
		NewModeSite("s1", pane, 1, run, started, "i1", 7, "p2"),
	} {
		l.site = other
		want(t, l, now, modeFooter("plan"), "acceptEdits")
	}
	l.site = site
	want(t, l, now, modeFooter("plan"), "plan")
	want(t, l, now, modeFooter("auto"), "plan") // settled: later screens say nothing
	want(t, l, l.picks.BeforeRead(pane), modeFooter("auto"), "plan")

	fail(t, l)
	c := &staleClaude{fakeTerminal: &fakeTerminal{}, cycle: tuiModeCycle, mode: "plan"}
	if _, err := l.drive(t, c, "auto"); err != nil {
		t.Fatal(err)
	}
	l.mode = "auto" // as its caller notes it
	want(t, l, l.picks.BeforeRead(pane), modeFooter("plan"), "auto")
}
