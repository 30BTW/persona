package sessionexec

// interruptReply is what the manager reads for an interrupt the session's owner took.
type interruptReply struct {
	OK      bool   `json:"ok"`
	Settled bool   `json:"settled,omitempty"`
	State   string `json:"state,omitempty"`
}

// InterruptReply says how far an interrupt got: the turn has ended (settled), or its owner is still ending it
// (cancelling). With neither, the owner took the request and said nothing about the turn, and nor does the reply.
func InterruptReply(cancelling, settled bool) interruptReply {
	reply := interruptReply{OK: true, Settled: settled}
	if cancelling {
		reply.State = "cancelling"
	}
	return reply
}
