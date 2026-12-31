package memoryapp

import "time"

// Automatic context limits count the rendered heading and separators.
const (
	HandoffFactMax = 1536
	SpaceEntityMax = 2560
	MainEntityMax  = 1536
	// Allow a 2.5 s engine read plus 150 ms for delivery checks and 50 ms for setup.
	MainReadTimeout    = 2700 * time.Millisecond
	SearchTimeout      = MainReadTimeout
	HandoffReadTimeout = MainReadTimeout
	// SharedSearchTimeout bounds an active worker search across shared projects.
	// The worker waits for its own question, and those recalls exceed SearchTimeout.
	SharedSearchTimeout = 3000 * time.Millisecond
	InboxBytes          = 1024
	RecallBytes         = 3072
	FactCount           = 3
	FactCandidates      = 2 * FactCount
)
