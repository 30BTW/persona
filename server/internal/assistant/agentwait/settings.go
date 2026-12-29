package agentwait

import (
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/settingshape"
)

// Settings says when a supervisor is woken by the answer to an agent_send that does not say: a segment of the flat
// assistant profile.
type Settings struct{ v stored }

// stored is the persisted shape. It stays unnamed (an alias), so a decode error names only the member.
type stored = struct {
	AgentReplyWakeDefault string `json:"agent_reply_wake_default,omitempty"`
}

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// Mode is the mode in effect: immediate unless another known one is saved.
func (s Settings) Mode() string { return DefaultPolicy(s.v.AgentReplyWakeDefault).Mode().String() }

// SetMode saves a mode ParseReplyWakeMode returned.
func (s *Settings) SetMode(mode string) { s.v.AgentReplyWakeDefault = mode }

// Saved is the saved mode as an undo compares it: "" when it was never set.
func (s Settings) Saved() string { return s.v.AgentReplyWakeDefault }

// Check refuses a request for an unknown mode. An empty one asks for nothing.
func (s Settings) Check() error {
	switch s.v.AgentReplyWakeDefault {
	case "", "immediate", "deferred", "none":
		return nil
	}
	return errors.New("agent_reply_wake_default must be immediate, deferred or none")
}

// Apply takes the mode when patch sets one.
func (s *Settings) Apply(patch Settings) {
	if patch.v.AgentReplyWakeDefault != "" {
		s.v = patch.v
	}
}
