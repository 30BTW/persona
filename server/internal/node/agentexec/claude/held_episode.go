package claude

// HeldEpisode is the Claude process status evidence for the newest held record's dialog lifecycle (#26490):
// Waiting means the session file says "waiting" (the Held-message dialog or another own dialog has the keyboard);
// Terminal means a positive non-waiting status (busy/idle/shell) observed after the record was armed, i.e. the
// dialog episode ended (Deliver released the message into a turn, or Deny/expire closed it).
type HeldEpisode struct {
	waiting  bool
	terminal bool
}

// Waiting reports the dialog has the keyboard.
func (e HeldEpisode) Waiting() bool { return e.waiting }

// Terminal reports the dialog episode ended.
func (e HeldEpisode) Terminal() bool { return e.terminal }

// HeldEpisodeFromStatus maps a claude process status string to episode evidence. Unknown/empty/spare statuses give no
// evidence rather than a false terminal transition.
func HeldEpisodeFromStatus(status string) HeldEpisode {
	switch status {
	case "waiting":
		return HeldEpisode{waiting: true}
	case "busy", "idle", "shell":
		return HeldEpisode{terminal: true}
	default:
		return HeldEpisode{}
	}
}
