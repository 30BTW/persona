package codexstart

import (
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/screen"
)

// Review preserves the observed dialog across the handoff from either startup
// waiter. Callers without an owner interaction still get the original refusal.
type Review struct {
	err                error
	revision, count    string
	ports              ReviewPorts
	pid                int
	birth, thread      string
	replaced, released bool
}

func (r *Review) Error() string { return r.err.Error() }
func (r *Review) Unwrap() error { return r.err }
func (r *Review) Count() string { return r.count }

var hookCount = lazyre.New(`^([1-9][0-9]*) (?:hooks are|hook is) new or changed\. Hooks can run outside the sandbox after you trust them\.$`)

// PauseReview requires stronger evidence for remote input than for stopping
// automatic startup handling. Escape is independent of the highlighted option.
// Never walk the cursor or confirm a selection with Enter.
func PauseReview(text string, refusal error) error {
	if review := parseReview(text); review != nil {
		review.err = refusal
		return review
	}
	return refusal
}

func parseReview(text string) *Review {
	if !screen.CodexHooksReview(text) {
		return nil
	}
	d := screen.ParseDialog(text)
	match := hookCount.FindStringSubmatch(strings.Join(strings.Fields(d.Detail), " "))
	if match == nil || strings.ReplaceAll(d.Options[2].Label, "’", "'") != "Continue without trusting (hooks won't run)" ||
		!strings.HasSuffix(strings.Join(strings.Fields(screen.Plain(text)), " "), "enter confirm · esc skip") {
		return nil
	}
	return &Review{revision: d.Rev, count: match[1]}
}

// Matches compares the question, detail (including the count), choices and
// skip shortcut. A cursor move is harmless because Escape never selects trust.
func (r *Review) Matches(text string) bool {
	next := parseReview(text)
	return next != nil && next.revision == r.revision && next.count == r.count
}
