package hooks

import "encoding/json"

const (
	verdictDeny  = "deny"
	verdictAllow = "allow"
)

// Decision is what a check says of a tool call before it runs. The zero Decision leaves the call to the CLI and its own
// permission flow; Deny refuses it, Allow and AllowRewritten approve it.
type Decision struct {
	verdict      string
	reason       string
	updatedInput json.RawMessage
}

// Deny refuses the call, with the reason the model is given.
func Deny(reason string) Decision { return Decision{verdict: verdictDeny, reason: reason} }

// Allow approves the call as it is.
func Allow(reason string) Decision { return Decision{verdict: verdictAllow, reason: reason} }

// AllowRewritten approves input, the whole tool input, in place of the call's own. Nothing of the original is approved.
func AllowRewritten(reason string, input json.RawMessage) Decision {
	return Decision{verdict: verdictAllow, reason: reason, updatedInput: input}
}

// ParseDecision reads the "deny" or "allow" a rule answers in; anything else leaves the call to the CLI.
func ParseDecision(verdict, reason string) Decision {
	switch verdict {
	case verdictDeny:
		return Deny(reason)
	case verdictAllow:
		return Allow(reason)
	}
	return Decision{}
}

// IsZero says that the call is left to the CLI.
func (d Decision) IsZero() bool { return d.verdict == "" }

// DecisionVisitor takes a Decision apart where it is put on the wire.
type DecisionVisitor interface {
	VisitDeny(reason string)
	// VisitAllow has no updatedInput when the call is approved as it is.
	VisitAllow(reason string, updatedInput json.RawMessage)
}

// Accept tells v the decision, and nothing when the call is left to the CLI.
func (d Decision) Accept(v DecisionVisitor) {
	switch d.verdict {
	case verdictDeny:
		v.VisitDeny(d.reason)
	case verdictAllow:
		v.VisitAllow(d.reason, d.updatedInput)
	}
}
