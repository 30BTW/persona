package record

import "strings"

// GuestRevocationKind selects the concrete guest kind for a removal. An
// explicit revocation contributes its kind first; ordinary deletion does not,
// so a generic "revoked" tombstone never hides a more specific recorded kind.
func GuestRevocationKind(explicit bool, explicitKind, oldKind, previousKind string) string {
	kinds := []string{oldKind, previousKind}
	if explicit {
		kinds = append([]string{explicitKind}, kinds...)
	}
	return SpecificGuestKind(kinds...)
}

// GuestRevocationCwd selects the directory to remember, preferring the explicit
// evidence, then the row and the previous revocation book.
func GuestRevocationCwd(explicit bool, explicitCwd, oldCwd, previousCwd string) string {
	if explicit {
		if cwd := strings.TrimSpace(explicitCwd); cwd != "" {
			return cwd
		}
	}
	if cwd := strings.TrimSpace(oldCwd); cwd != "" {
		return cwd
	}
	return strings.TrimSpace(previousCwd)
}

// GuestRevocationRoomKind chooses the room tombstone kind: the previous room
// record wins, then this revocation's concrete kind, otherwise the meeting room.
func GuestRevocationRoomKind(previousRoomKind, currentKind string) string {
	return SpecificGuestKind(previousRoomKind, currentKind, "meeting")
}

// ShouldStampStartedAt reports whether a revocation must backfill a missing
// start time. Only an explicit revocation of a zero-time row does so; ordinary
// deletion never adds a time.
func ShouldStampStartedAt(explicit bool, startedAtZero bool) bool {
	return explicit && startedAtZero
}
