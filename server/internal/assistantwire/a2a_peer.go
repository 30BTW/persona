package assistantwire

// A2ASessionPeer is one discoverable A2A peer session as the a2a_sessions tool returns it.
// It is the wire/contract shape shared by the assistant root discovery projection and the
// pure a2adirectory filtering/budget package; the JSON tags match the historical anonymous
// peer object (machine_id/session_id plus the decorated session fields).
type A2ASessionPeer struct {
	MachineID string `json:"machine_id"`
	SessionID string `json:"session_id"`
	Title     string `json:"title"`
	Agent     string `json:"agent,omitempty"`
	Status    string `json:"status"`
	Assistant bool   `json:"assistant,omitempty"`
	// Space is the peer conversation's Space slug (empty for ordinary/main conversations),
	// used by the default Space scope of a2a_sessions.
	Space string `json:"space,omitempty"`
}
