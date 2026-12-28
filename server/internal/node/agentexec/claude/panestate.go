package claude

import (
	"strings"
	"time"
	"unicode/utf8"
)

// SpinnerTitle: the terminal title starts with the spinner Claude Code shows in it while it works — a quarter
// circle (◐◓◑◒, 2.1.3xx) or, in older versions, a braille dot; ✳ when it waits.
func SpinnerTitle(title string) bool {
	r, _ := utf8.DecodeRuneInString(strings.TrimSpace(title))
	return r >= '◐' && r <= '◓' || r >= 0x2800 && r <= 0x28FF
}

// WaitingTitle: the title starts with the mark Claude Code shows in it while it waits for input (✳).
func WaitingTitle(title string) bool {
	r, _ := utf8.DecodeRuneInString(strings.TrimSpace(title))
	return r == '✳'
}

const (
	// blockedStaleGrace allows a real blocked request time to appear before transcript activity overrides it.
	blockedStaleGrace = 10 * time.Second
	// freshWorking bounds the age of transcript activity that can heal a stale blocked status.
	freshWorking = 45 * time.Second
)

// WorkedSinceBlocked reports whether an open turn's latest activity is fresh and went on well after blocked began, so
// the host's blocked is stale.
func WorkedSinceBlocked(blockedSince, latest, now time.Time) bool {
	return !blockedSince.IsZero() && !latest.IsZero() && latest.After(blockedSince.Add(blockedStaleGrace)) && now.Sub(latest) < freshWorking
}
