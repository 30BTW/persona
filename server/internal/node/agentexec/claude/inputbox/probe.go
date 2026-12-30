package inputbox

import (
	"context"
	"strings"
	"time"
)

// Text is the text of the last `❯` row of a plain screen, with the rows under it when a rule closes them (the
// box's bottom rule: a draft that wraps or has several lines), trimmed; ok is false when no row starts with `❯`.
func Text(screenText string) (string, bool) {
	lines := strings.Split(screenText, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		rest, ok := strings.CutPrefix(strings.TrimSpace(lines[i]), "❯")
		if !ok {
			continue
		}
		rows := []string{strings.TrimSpace(rest)}
		for j, l := range lines[i+1:] {
			if strings.HasPrefix(strings.TrimSpace(l), "──") {
				for _, r := range lines[i+1 : i+1+j] {
					rows = append(rows, strings.TrimSpace(r))
				}
				break
			}
		}
		return strings.TrimSpace(strings.Join(rows, "\n")), true
	}
	return "", false
}

// Empty reports whether the box's text (Text) is nothing typed: no text, or the new-session tip.
func Empty(text string) bool { return text == "" || strings.HasPrefix(text, `Try "`) }

// pause waits d, false when ctx ended first.
func pause(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// The box probe (#17042): telling Claude Code's grey suggested next message from a typed draft on a screen read
// without colors (Orca's). Both come back as the same text in the input box, but they take a typed character
// differently: the suggestion goes away and the box holds only that character, while a draft keeps its text and gets
// the character added at the cursor. So before a slash command goes into a box that shows text, the probe types one
// sentinel character, reads the box, and erases the character with one backspace. Enter is never pressed.
//
// Checked on an isolated Orca 1.4.284 with Claude Code 2.1.331, docs/integrations/orca.md "The box probe (#17042)":
// the sentinel replaces the suggestion (a typed letter does so also when the suggestion starts with it) and the
// suggestion comes back after the backspace; a draft (one line, several lines, ending in spaces, the cursor inside it,
// the suggestion taken with Tab) gets the sentinel at the cursor and is exactly as before after the backspace; nothing
// is submitted; the box answers a key within about 35 ms. In vim mode's NORMAL state the sentinel does nothing, which
// the probe reads as "cannot tell".
//
// Every step is checked before the next: the box must read the same twice before anything is typed (nobody is typing
// at the computer, Claude is not redrawing it), the sentinel is erased only when the box shows exactly the expected
// change, and the box must read as before once it is erased. Anything else stops the probe and refuses the command
// ("cannot tell"); a backspace is never pressed on a guess. All reads and keys go to one terminal process (the host's
// Pinned).

// sentinel is the character the probe types. Claude Code's prompt gives a leading z no meaning (unlike / ! # @ ? &
// and space), it does not start any history or command completion, and in vim mode's NORMAL state Claude Code's vim
// keys leave it alone (x, s, r, ~ and the motions would edit the text).
const sentinel = "z"

// backspace is the key that erases the sentinel (DEL, what a terminal sends for backspace).
const backspace = "\x7f"

// Timing of the probe.
const (
	steady  = 250 * time.Millisecond // between the two reads that must agree before the sentinel goes in
	look    = 40 * time.Millisecond  // between reads while waiting for the box to change
	keyWait = 2 * time.Second        // how long a key may take to show in the box
)

// Pinned is one terminal held to the process it ran when pinned: a read or a key after that process went away
// fails instead of reaching another. Pinning checked that an agent is in front and no permission dialog is open.
type Pinned interface {
	// Read is the visible screen as plain text, the input box's text in its row (host.Host.Read's form).
	Read(ctx context.Context) (string, error)
	// Type writes text into the terminal as is: no paste, no enter.
	Type(ctx context.Context, text string) error
}

// Verdict is what the probe found in a box that showed text, a closed set with one constructor per value
// (docs/server/architecture.md "Closed sets and lifecycles"). It is comparable. The zero Verdict is Unclear, so a
// verdict nobody set refuses the command.
type Verdict struct{ verdict uint8 }

// Unclear is a box the probe could not tell: nothing may be typed.
func Unclear() Verdict { return Verdict{} }

// Draft is a box whose text is typed: nothing may be typed.
func Draft() Verdict { return Verdict{verdict: 1} }

// Suggestion is a box that holds only Claude's suggestion: the box is free.
func Suggestion() Verdict { return Verdict{verdict: 2} }

// String names the verdict, for a test's failure.
func (v Verdict) String() string {
	switch v {
	case Draft():
		return "draft"
	case Suggestion():
		return "suggestion"
	}
	return "unclear"
}

// ReadText is the text of the box b shows (Text); ok false when it cannot be read or shows no box.
func ReadText(ctx context.Context, b Pinned) (string, bool) {
	s, err := b.Read(ctx)
	if err != nil {
		return "", false
	}
	return Text(s)
}

// waitBoxChange reads the box until it is no longer was; ok false when it did not change in time or went away.
func waitBoxChange(ctx context.Context, b Pinned, was string) (string, bool) {
	for end := time.Now().Add(keyWait); ; {
		if now, ok := ReadText(ctx, b); !ok {
			return "", false
		} else if now != was {
			return now, true
		}
		if time.Now().After(end) || !pause(ctx, look) {
			return "", false
		}
	}
}

// Probe runs the probe on b, whose box showed before (not empty). why says what stopped a probe that could not
// tell, for the log.
func Probe(ctx context.Context, b Pinned, before string) (v Verdict, why string) {
	// The box as the caller saw it, twice a moment apart: nobody typing, nothing redrawing it.
	for i := range 2 {
		if i > 0 && !pause(ctx, steady) {
			return Unclear(), "cancelled"
		}
		if now, ok := ReadText(ctx, b); !ok || now != before {
			return Unclear(), "the box changed before the probe"
		}
	}
	waitChange := func(was string) (string, bool) { return waitBoxChange(ctx, b, was) }
	if err := b.Type(ctx, sentinel); err != nil {
		return Unclear(), "the sentinel did not go in: " + err.Error()
	}
	after, ok := waitChange(before)
	switch {
	case !ok:
		// Nothing to erase that the box shows (vim's NORMAL state ignores the key): no backspace on a guess.
		return Unclear(), "the box did not show the sentinel"
	case after == sentinel:
		v = Suggestion()
	case Added(before, after, sentinel):
		v = Draft()
	default:
		return Unclear(), "the box changed another way"
	}
	if err := b.Type(ctx, backspace); err != nil {
		return Unclear(), "the backspace did not go in: " + err.Error()
	}
	final, ok := waitChange(after)
	switch {
	case !ok:
		return Unclear(), "the box did not show the backspace"
	case final == before, v == Suggestion() && final == "":
		return v, ""
	}
	return Unclear(), "the box is not as before after the backspace"
}

// Clearing a probed draft (#19340): a send whose user saw a draft refused and chose "clear and send" (clear_draft)
// names the draft it may clear. Checked on an isolated Orca 1.4.284 with Claude Code 2.1.331, docs/integrations/orca.md
// "The box probe (#17042)": ctrl+k then ctrl+u (herdr's clear, screen.ClearKeys) empty a draft that fills one row of
// the box wherever the cursor is in it (in vim mode's INSERT state too), and Claude's suggestion comes back; over the
// suggestion alone they change nothing on the screen; a draft of several rows (pasted lines, or one long line wrapped)
// loses only the cursor's row. Orca's draft puts each row of the box on a line of its own, a wrapped line's rows too, so
// a draft of one line is one row (OneRow): only such a draft is offered for clearing, and cleared.

// clearKeys are ctrl+k (the row after the cursor) and ctrl+u (the row before it), as a terminal sends them.
var clearKeys = []string{"\x0b", "\x15"}

// Timing of the clear.
const (
	keyGap = 40 * time.Millisecond  // between the clear's two keys: each its own key, never read as one paste
	settle = 150 * time.Millisecond // how long the box must read the same after the clear before it is judged
)

// Clear empties the box b shows draft in, for a send whose user chose to clear that draft, and confirms it: the
// box is probed again (it must still show draft, and draft must be typed), cleared with ctrl+k ctrl+u, read until it
// settles, and then must be empty or show only Claude's suggestion (probed once more). Suggestion: the box is free
// (draft was the suggestion after all and nothing was cleared, or it was cleared). Draft: text is still typed in
// the box (left). Unclear: it cannot tell (left: the box as last read); why says what stopped it, for the log.
// Only a draft of one row may be handed in (OneRow): the clear empties no more than the cursor's row.
func Clear(ctx context.Context, b Pinned, draft string) (v Verdict, left, why string) {
	switch v, why := Probe(ctx, b, draft); v {
	case Suggestion():
		return Suggestion(), "", ""
	case Unclear():
		return Unclear(), draft, why
	}
	for i, k := range clearKeys {
		if i > 0 && !pause(ctx, keyGap) {
			return Unclear(), draft, "cancelled"
		}
		if err := b.Type(ctx, k); err != nil {
			return Unclear(), draft, "the clear did not go in: " + err.Error()
		}
	}
	now, ok := settledBox(ctx, b, draft)
	switch {
	case !ok:
		return Unclear(), draft, "the box did not settle after the clear"
	case Empty(now):
		return Suggestion(), "", ""
	}
	switch v, why := Probe(ctx, b, now); v {
	case Suggestion():
		return Suggestion(), "", ""
	case Draft():
		return Draft(), now, "text is left in the box after the clear"
	default:
		return Unclear(), now, why
	}
}

// settledBox reads the box until it no longer shows was and then reads the same for settle (the clear's keys may
// show one at a time); ok false when it did not change within keyWait, kept changing, or could not be read.
func settledBox(ctx context.Context, b Pinned, was string) (string, bool) {
	now, ok := waitBoxChange(ctx, b, was)
	if !ok {
		return "", false
	}
	for end, since := time.Now().Add(keyWait), time.Now(); ; {
		if !pause(ctx, look) {
			return "", false
		}
		next, ok := ReadText(ctx, b)
		switch {
		case !ok:
			return "", false
		case next != now:
			now, since = next, time.Now()
		case time.Since(since) >= settle:
			return now, true
		}
		if time.Now().After(end) {
			return "", false
		}
	}
}
