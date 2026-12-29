package claude

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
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

// AdvancedPastBlock says whether the transcript of a Claude Code whose host has called it blocked since blockedSince
// shows its turn going on anyway: a turn is open, and its latest activity (its latest text when the transcript times no
// activity) is recent and came clearly after the block. Whether a request still waits is the caller's to check.
func AdvancedPastBlock(turnOpen, turnClosed bool, activity, lastText, blockedSince, now time.Time) bool {
	if blockedSince.IsZero() || !turnOpen || turnClosed {
		return false
	}
	latest := activity
	if latest.IsZero() {
		latest = lastText
	}
	return !latest.IsZero() && latest.After(blockedSince.Add(blockedStaleGrace)) && now.Sub(latest) < freshWorking
}

// BlockStatus is the status of a Claude Code in a terminal block whose host reports none, from the one it writes itself:
// busy, idle (or shell: idle with background commands running), or waiting while a dialog of its own has the keyboard (a
// question, a permission, a picker). Waiting is blocked. Idle is a turn that ended, done as herdr calls a finished turn
// nobody has looked at, once there is a transcript; before its first message it is idle. An unknown word is "".
func BlockStatus(raw string, transcript bool) string {
	s := MapBgStatus(raw)
	if s == proto.StatusIdle && transcript {
		return proto.StatusDone
	}
	return s
}

// AtRestOnScreen: no work line above Claude's input box, and no "esc to interrupt" under it.
func AtRestOnScreen(ansi string) bool {
	if _, working := ParseStatus(ansi); working {
		return false
	}
	lines := strings.Split(screen.Plain(ansi), "\n")
	for i := len(lines) - 1; i >= 0 && i >= len(lines)-4; i-- {
		if strings.Contains(lines[i], "esc to interrupt") {
			return false
		}
	}
	return true
}
