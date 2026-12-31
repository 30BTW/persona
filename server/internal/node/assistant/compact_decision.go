package assistant

import "time"

// Wave 12-2 compact start and command decisions. The node root owns the write
// boundary marks and instruction lookup; these are the pure rules behind
// narrow ports.

// W122CompactMainDeps is the write-boundary surface the main-conversation
// decision reads and forgets.
type W122CompactMainDeps interface {
	ForgetWriteLaunchKept(id string)
	HasWriteLaunchKept(id string) bool
}

// W122CompactStartsAsMain reports whether a start the manager may not decide
// for (a cold compaction, lost-task recovery) starts id as the main
// conversation. The manager's own answer (one with origin_known) decides, and
// its word that the conversation is not the main one forgets what is kept for
// it. Without one (no answer, or an empty one such as a refusal's), the stored
// state's mark, or a write boundary kept for its replacement
// (launchWritePolicy), which only the main conversation's process leaves, in
// memory or in the record of protected starts (write_boundary_starts.go), says
// it is: otherwise the start would leave the main conversation's write boundary
// out.
func W122CompactStartsAsMain(d W122CompactMainDeps, id string, stored bool, isMain, originKnown, answered bool) bool {
	if answered && originKnown {
		if !isMain {
			d.ForgetWriteLaunchKept(id)
		}
		return isMain
	}
	return stored || isMain || d.HasWriteLaunchKept(id)
}

// W122CompactCommand builds the compact command from configured
// instructions, falling back to the bare /compact command.
func W122CompactCommand(instructions string) string {
	if instructions == "" {
		return "/compact"
	}
	return "/compact " + instructions
}

// W122CompactGenerationMatches reports whether the process generation started
// at startedAt. A zero process generation (a replacement that never ran a
// compaction) never matches a real record start.
func W122CompactGenerationMatches(startedAt, current time.Time) bool {
	if startedAt.IsZero() {
		return false
	}
	return !current.IsZero() && current.Equal(startedAt)
}
