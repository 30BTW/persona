package node

// pidNSState is the closed set of how a peer process's PID namespace relates to this node's own
// PID namespace. It is a struct value rather than a named integer so no caller can convert another
// integer into a state or do arithmetic on one; the three values below are the only valid states.
// The zero pidNSState is no relation, and classifyPeerPIDNS never returns it.
type pidNSState struct {
	kind uint8
}

var (
	// pidNSSame is the peer confirmed in this node's own PID namespace.
	pidNSSame = pidNSState{kind: 1}
	// pidNSForeign is the peer confirmed in a different, inspectable PID namespace (ns != "").
	pidNSForeign = pidNSState{kind: 2}
	// pidNSUnknown means the peer's PID namespace could not be determined (for example a sibling
	// namespace where SO_PEERCRED reports pid 0 or /proc/<peer>/ns/pid is unreadable).
	pidNSUnknown = pidNSState{kind: 3}
)
