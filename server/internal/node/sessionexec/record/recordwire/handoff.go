//persona:layer contract
package recordwire

import "time"

// Handoff is the first-message content a switch to another engine holds back until the next message. Its JSON shape is
// the session record's pending_handoff value.
type Handoff struct {
	Text    string `json:"text"`
	From    string `json:"from"`
	To      string `json:"to"`
	Model   string `json:"model,omitempty"`
	Resumed bool   `json:"resumed,omitempty"`
	// At is when the start that held its first message back began: a message the session got since (typed at the
	// computer, or one sent before whose arrival was not confirmed) went without it, or with it, and the handoff is
	// dropped then rather than put in front again (send.go).
	At time.Time `json:"at"`
}
