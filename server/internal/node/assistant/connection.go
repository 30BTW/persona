package assistant

// Connection is the node process a conversation's process is on now.
type Connection interface {
	AssistantLog(format string, args ...any)
}

// ProcessEvents hears what a process printed and that it exited, and does with the session list, notices, transcripts
// and records what follows from that. It answers nothing and is called with no lock held.
type ProcessEvents interface {
	// AssistantLine is one JSON line p printed. The one goroutine that reads p says each in turn, on the connection p is
	// on by then; line is only good until it returns.
	AssistantLine(p *Process, line []byte)
	// AssistantExited: p ended as err says, once. Its pid may be another process's already, and its group is not swept
	// yet: whoever has it takes it out of its tables, then calls CleanUp.
	AssistantExited(p *Process, err error)
}

// events is who hears of p at this moment: the connection it is on, or started before it has one.
func (p *Process) events(started ProcessEvents) ProcessEvents {
	if on, _ := p.Connection().(ProcessEvents); on != nil {
		return on
	}
	return started
}
