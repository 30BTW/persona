package sessionexec

// interruptReply is what the manager reads for an interrupt the session's owner took.
type interruptReply struct {
	NotRunning bool   `json:"not_running,omitempty"`
	OK         bool   `json:"ok"`
	Settled    bool   `json:"settled,omitempty"`
	State      string `json:"state,omitempty"`
}

// InterruptReply says how far an interrupt got: the turn has ended (settled), its owner is still ending it (cancelling),
// or none was running (notRunning), which is settled too. With none of them, the owner took the request and said nothing
// about the turn, and nor does the reply.
func InterruptReply(cancelling, settled, notRunning bool) interruptReply {
	reply := interruptReply{NotRunning: notRunning, OK: true, Settled: settled || notRunning}
	if cancelling {
		reply.State = "cancelling"
	}
	return reply
}
