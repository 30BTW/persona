package modelswitch

import "strings"

// poll verdict constants for one /model confirmation poll.
const (
	pollContinue = iota
	pollRecorded
	pollConfirmed
	pollPicker
)

// classifyModelScreen classifies one screen read during the /model confirmation
// poll. It is pure; the root performs reads, sleeps and esc handling.
func classifyModelScreen(screen, model, cmd, before string, queued, recorded bool) int {
	if recorded {
		return pollRecorded
	}
	if ModelPicker(screen) {
		return pollPicker
	}
	flat := strings.Join(strings.Fields(screen), " ")
	if queued && (screen == before || lastModelCommandIndex(flat, cmd) < 0) {
		return pollContinue
	}
	if ModelOutcome(screen, model) == nil {
		return pollConfirmed
	}
	return pollContinue
}
