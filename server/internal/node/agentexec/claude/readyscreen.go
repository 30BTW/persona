package claude

import (
	"errors"
	"strings"
)

// Pure classification of Claude Code's startup/ready screens and the keys that
// answer the first-run dialogs the node completes by itself. The polling loop
// that reads the pane and sends keys stays in the node; these decisions are
// independent of IO and are shared by the start path and its tests.

// InputBoxVisible reports whether Claude Code's prompt footer is rendered.
func InputBoxVisible(screen string) bool {
	return strings.Contains(screen, "shift+tab") || strings.Contains(screen, "? for shortcuts") ||
		strings.Contains(screen, "bypass permissions") || strings.Contains(screen, "esc to interrupt") ||
		// Claude Code 2.1.206 in default (manual) mode: "⏸ manual mode on · ← for agents", no shift+tab hint.
		strings.Contains(screen, "manual mode on") || strings.Contains(screen, "← for agents")
}

// TrustDialogShown reports whether the screen is Claude Code's folder/repository
// trust prompt, including while its choices are still drawing. The question has
// used three wordings: "Do you trust this folder?", "Trust this folder?" and the
// newer "Trust this repository?" (whose opening T is capitalized, so the match is
// case-insensitive). The phrase is specific enough that a banner or the input box
// carrying the same words is still the same prompt family; TrustKeys decides
// whether an answer is actually safe to send.
func TrustDialogShown(screen string) bool {
	low := strings.ToLower(screen)
	return strings.Contains(low, "trust this folder") ||
		strings.Contains(low, "trust this repository") ||
		strings.Contains(low, "do you trust")
}

// TrustKeys returns the keys that select "Yes, I trust this folder/repository" on
// Claude Code's trust dialog. The cursor walks from whichever row carries the
// ❯ marker to the Yes choice, because the newer repository prompt opens with the
// cursor on "No, exit" and a bare Enter would decline. It returns nil when the
// prompt is not one of the trust dialogs or no explicit Yes choice is on screen
// yet (fail-closed: never press Enter into an unverified choice).
func TrustKeys(screen string) []string {
	if !TrustDialogShown(screen) {
		return nil
	}
	lines := strings.Split(screen, "\n")
	cur, yes := -1, -1
	for i, l := range lines {
		t := strings.TrimSpace(l)
		// The selected row is drawn with ❯ (newer prompts) or a "> " marker
		// followed by the option label (older captures). The last marker wins: a
		// shell line above the box can carry one too, while the dialog's own rows
		// are the later ones. A bare ">" shell prompt left above a half-drawn box
		// (its own cursor has not rendered yet) is not an option cursor, and a
		// blockquote line is not one either; with no real marker cur stays -1 and
		// the function fails closed.
		if strings.HasPrefix(t, "❯") || strings.HasPrefix(t, "> ") {
			cur = i
		}
		if strings.Contains(t, "Yes, I trust") || strings.Contains(t, "Yes, proceed") {
			yes = i
		}
	}
	if yes < 0 || cur < 0 {
		// No explicit Yes choice, or its cursor cannot be located: do not guess.
		// The newer prompt opens with the cursor on "No, exit", so a bare Enter (or
		// assuming the cursor is already on Yes) would decline the trust. The
		// polling loop looks again on the next frame; Shows keeps this a known dialog.
		return nil
	}
	var keys []string
	for i := cur; i < yes; i++ {
		keys = append(keys, "down")
	}
	for i := cur; i > yes; i-- {
		keys = append(keys, "up")
	}
	return append(keys, "enter")
}

// ThemePickerQuestion is the first-run style picker's prompt.
const ThemePickerQuestion = "Choose the text style that looks best with your terminal"

// firstRunKeys returns the keys that get past one of Claude Code's first-run
// screens the node can answer by itself: the style picker, then the security
// notes.
func firstRunKeys(screen string) []string {
	if keys := ThemePickerKeys(screen); keys != nil {
		return keys
	}
	return SecurityNotesKeys(screen)
}

// ThemePickerKeys returns the keys that accept a theme on the style picker.
func ThemePickerKeys(screen string) []string {
	if !strings.Contains(Unframed(screen), ThemePickerQuestion) {
		return nil
	}
	cur, top, question := -1, -1, -1
	for i, l := range strings.Split(screen, "\n") {
		if question < 0 && strings.Contains(l, "Choose the text") {
			question = i
		}
		if question < 0 {
			continue // above the picker: the shell's own prompt may draw a ❯
		}
		if top < 0 && styleChoice(l) != "" {
			top = i
		}
		if strings.Contains(l, "❯") {
			cur = i
		}
	}
	if top < 0 {
		if cur < 0 {
			return nil // unnumbered choices whose cursor is not drawn yet
		}
		return []string{"enter"}
	}
	if cur < top {
		cur = top // no cursor rendered yet: the first choice is already selected
	}
	var keys []string
	for i := cur; i > top; i-- {
		keys = append(keys, "up")
	}
	return append(keys, "enter")
}

// SecurityNotesKeys returns Enter for Claude Code's first-run "Security notes"
// page, which waits only for it.
func SecurityNotesKeys(screen string) []string {
	if !strings.Contains(screen, "Security notes:") || !strings.Contains(screen, "Press Enter to continue") {
		return nil
	}
	return []string{"enter"}
}

// Unframed is the screen with a box's borders and padding taken out and its
// wrapped lines joined, which is how the picker's question spans two lines.
func Unframed(screen string) string {
	var b strings.Builder
	for _, l := range strings.Split(screen, "\n") {
		t := strings.TrimSpace(strings.Trim(strings.TrimSpace(l), "│|╭╮╰╯─"))
		if t == "" {
			continue
		}
		b.WriteString(t)
		b.WriteByte(' ')
	}
	return b.String()
}

// styleChoice is the option text of one line of the picker, or "" when the line
// is not one. The picker may be drawn inside a box, so the choice is found
// anywhere in the line.
func styleChoice(line string) string {
	t := strings.TrimSpace(strings.Trim(strings.TrimSpace(line), "│|"))
	for i := 0; i < len(t); i++ {
		if t[i] < '0' || t[i] > '9' {
			continue
		}
		j := i
		for j < len(t) && t[j] >= '0' && t[j] <= '9' {
			j++
		}
		if j+1 < len(t) && t[j] == '.' && t[j+1] == ' ' {
			return strings.TrimSpace(strings.TrimRight(t[j+1:], "│| "))
		}
		i = j
	}
	return ""
}

// BypassConfirmQuestion is the warning that opens Claude Code's Bypass
// Permissions confirmation.
const BypassConfirmQuestion = "Claude Code running in Bypass Permissions mode"

// BypassConfirmKeys returns the keys that choose "Yes, I accept" on the Bypass
// Permissions confirmation, nil on any other screen. Only the confirmation's
// own lines count: the warning, then both choices below it, the cursor on one.
func BypassConfirmKeys(screen string) []string {
	lines := strings.Split(strings.ReplaceAll(screen, "\r", ""), "\n")
	warn, cur, yes, no := -1, -1, -1, -1
	for i := 0; i < len(lines); i++ {
		t := strings.TrimSpace(strings.ReplaceAll(lines[i], "\u00a0", " "))
		if end, ok := bypassWarningEnd(lines, i); ok {
			// The last drawn confirmation wins; the warning is located by joining
			// its wrapped rows only, and choices are read from its final row on.
			warn, cur, yes, no = end, -1, -1, -1
			i = end
			continue
		}
		if warn < 0 {
			continue
		}
		label := strings.TrimSpace(strings.TrimPrefix(t, "❯"))
		switch label {
		case "Yes, I accept", "2. Yes, I accept":
			yes = i
		case "No, exit", "1. No, exit":
			no = i
		default:
			continue
		}
		if strings.HasPrefix(t, "❯") {
			cur = i
		}
	}
	if warn < 0 || yes < 0 || no < 0 || cur < 0 {
		return nil
	}
	var keys []string
	for i := cur; i < yes; i++ {
		keys = append(keys, "down")
	}
	for i := cur; i > yes; i-- {
		keys = append(keys, "up")
	}
	return append(keys, "enter")
}

// bypassWarningEnd returns the last row of the Bypass Permissions warning
// block starting at row i: Claude Code hard-wraps the warning at the pane
// width, so a narrow pane draws its sentence across adjacent rows. The rows
// are joined with a space only to locate the sentence; a blank row breaks the
// block, and the block opens with "WARNING:", so conversation prose that
// merely quotes the sentence is not mistaken for it. The returned row is where
// the choices below are read from.
func bypassWarningEnd(lines []string, i int) (int, bool) {
	first := strings.TrimSpace(strings.ReplaceAll(lines[i], "\u00a0", " "))
	if !strings.HasPrefix(first, "WARNING:") {
		return i, false
	}
	var joined strings.Builder
	for j := i; j < len(lines); j++ {
		t := strings.TrimSpace(strings.ReplaceAll(lines[j], "\u00a0", " "))
		if t == "" {
			break
		}
		if j > i {
			joined.WriteByte(' ')
		}
		joined.WriteString(t)
		if strings.Contains(joined.String(), BypassConfirmQuestion) {
			return j, true
		}
	}
	return i, false
}

// firstRunScreen names the first-run screen the node cannot complete on its own,
// or "" when the screen is not one. These wait for a person, so the caller
// reports them at once instead of polling until the timeout.
func firstRunScreen(screen string) string {
	switch {
	case strings.Contains(screen, "WARNING: Claude Code running in Bypass Permissions mode") && strings.Contains(screen, "Yes, I accept"):
		return "Claude Code is waiting for its first Bypass Permissions confirmation: choose default permission mode, " +
			"or review and confirm that mode in a terminal on this machine before retrying"
	case strings.Contains(screen, "Select login method:"):
		return "this machine's Claude Code has not been set up yet: it is showing the sign-in screen, run claude once in a terminal there"
	case strings.Contains(screen, "Welcome to Claude Code") && strings.Contains(screen, "Select"):
		return "this machine's Claude Code has not been set up yet: it is showing its first-run screen, run claude once in a terminal there"
	}
	return ""
}

// goneLooks counts consecutive looks whose pane host reported the pane as gone.
// gone is whether this look's error is the host's no-such-pane error.
func goneLooks(n int, gone bool) int {
	if gone {
		return n + 1
	}
	return 0
}

// Stalled is the error of a start whose claude ran but never showed its input
// box: its own screen stopped somewhere (a first-run screen, a dialog the node
// does not know). The start ends with agent_start_stalled and keeps the tab.
type Stalled struct{ err error }

// NewStalled wraps the underlying stall reason.
func NewStalled(err error) *Stalled { return &Stalled{err: err} }

func (e *Stalled) Error() string { return e.err.Error() }
func (e *Stalled) Unwrap() error { return e.err }

// isStalled reports whether err is a Stalled start error.
func isStalled(err error) bool {
	var s *Stalled
	return errors.As(err, &s)
}
