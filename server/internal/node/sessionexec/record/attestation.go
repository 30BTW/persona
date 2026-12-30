package record

import (
	"strings"
	"time"
)

// FillAttestedStart fills missing launcher, working directory and start time from a consumed start token. now is the
// observation time and is only used when the row still has no start time. It reports whether the row changed.
func FillAttestedStart(launcher, cwd *string, startedAt *time.Time, startLauncher, startCwd string, now time.Time) bool {
	changed := false
	if *launcher == "" && startLauncher != "" {
		*launcher = startLauncher
		changed = true
	}
	if *cwd == "" && startCwd != "" {
		*cwd = startCwd
		changed = true
	}
	if startedAt.IsZero() {
		*startedAt = now
		changed = true
	}
	return changed
}

// InboxAttestationExcluded reports whether the current row fails the inbox-origin boundary after the origin check,
// which the caller performs. The excluded callback evaluates the room and extension probes last, in that order.
func InboxAttestationExcluded(guest []string, guestKind string, excluded func() bool) bool {
	if guest != nil || strings.TrimSpace(guestKind) != "" {
		return true
	}
	return excluded()
}

// GuestRenewalExcluded reports whether an existing guest/visitor row fails its boundary. A visitor token requires the
// row already marked Visitor; an ordinary guest row needs either live tools or a room directory.
func GuestRenewalExcluded(isVisitorToken bool, visitor bool, guest []string, guestKind string, inRoom func() bool) bool {
	if isVisitorToken {
		return !visitor
	}
	if guest == nil && strings.TrimSpace(guestKind) == "" && !inRoom() {
		return true
	}
	return guest != nil && len(guest) == 0
}
