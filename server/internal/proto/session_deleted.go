package proto

import "time"

// stillDeleted reports whether s stays out of session lists given when it was deleted on the hub: it has not run or
// been used since. Finished, seen (idle), unknown and interrupted sessions count like offline: the user asked for it
// to go, and only new work brings it back (#6433 follow-up). What counts is a turn running (working, blocked), starting,
// an assistant conversation, a pending interaction, or a newer updated_at, the session's last real exchange.
func stillDeleted(s Session, at time.Time) bool {
	finished := s.Status == StatusOffline || s.Status == StatusDone || s.Status == StatusIdle ||
		s.Status == StatusUnknown || s.Status == StatusInterrupted
	return finished && !s.Starting && !s.Assistant && s.PendingInteractions == 0 && !s.UpdatedAt.After(at)
}

// SessionHiddenByDeletion reports whether s stays hidden by a hub deletion note at deleted[s.ConversationID()].
// Shared by the hub and managers so both apply the exact same visibility and undeletion precedence (#21216).
func SessionHiddenByDeletion(s Session, deleted map[string]time.Time) bool {
	at, ok := deleted[s.ConversationID()]
	return ok && (s.ArchiveChangedAt == nil || !s.ArchiveChangedAt.After(at)) && stillDeleted(s, at)
}
