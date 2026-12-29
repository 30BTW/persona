package titles

import "github.com/nwverse/persona/server/internal/assistant/titleguard"

// CleanTopic trims a title topic to the guard's limits.
func CleanTopic(raw string) string { return titleguard.Topic(raw) }
