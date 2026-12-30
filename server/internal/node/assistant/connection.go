package assistant

// Connection is the node process a conversation's process is on now. A process only says to it what went wrong; it asks
// it for nothing.
type Connection interface {
	AssistantLog(format string, args ...any)
}
