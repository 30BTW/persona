package codex

import (
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/screen"
)

// spinner: the frames of the spinner Codex animates in its terminal title while a turn runs, as herdr's own Codex
// detection reads them (its osc_title_working rule).
const spinner = "⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏"

// SpinnerTitle: a word of the title is one spinner frame ("⠦ fix the build | repo"). A title asking for the
// user (Codex's "Action Required" prefix) is not a running turn, whatever else it shows.
func SpinnerTitle(title string) bool {
	if strings.Contains(title, "Action Required") {
		return false
	}
	for _, w := range strings.Fields(title) {
		if r, size := utf8.DecodeRuneInString(w); size == len(w) && strings.ContainsRune(spinner, r) {
			return true
		}
	}
	return false
}

var backgroundFooter = lazyre.New(`(?m)^[ \t]*[•◦][ \t]+(?:Waiting for background terminal\b|[^\n]*[1-9][0-9]* background terminals? running\b)`)

// ForegroundScreen reports whether plain, a screen of Codex or of a CLI with its screens, shows only the foreground
// turn: no question, overlay, compaction or background terminal that explains a quiet screen.
func ForegroundScreen(plain string) bool {
	c := screen.ReadCodex(plain)
	if c.AsyncReady || c.Compacting || backgroundFooter.MatchString(plain) {
		return false
	}
	switch c.View {
	case screen.CodexApproval, screen.CodexQuestion, screen.CodexAsyncPane, screen.CodexTranscript, screen.CodexDialog:
		return false
	}
	return true
}
