package outboundvoice

import (
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/settingshape"
)

// Settings says how strictly outbound messages are held to the owner's voice: a segment of the flat assistant profile.
type Settings struct{ v stored }

// stored is the persisted shape; a member that was never set is left out. It stays unnamed (an alias), so a decode error
// names only the member.
type stored = struct {
	OutboundVoiceGate *proto.OutboundVoiceGateMode `json:"outbound_voice_gate,omitempty"`
}

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// Mode is the mode in effect; fallback is manager.json's.
func (s Settings) Mode(fallback proto.OutboundVoiceGateMode) proto.OutboundVoiceGateMode {
	return ResolveGateMode(s.v.OutboundVoiceGate, fallback)
}

// Usable reports whether a known mode is saved, so manager.json's does not count.
func (s Settings) Usable() bool { return s.Sent() && s.v.OutboundVoiceGate.Valid() }

// Check refuses a request for an unknown mode.
func (s Settings) Check() error {
	if s.Sent() && !s.Usable() {
		return errors.New("outbound_voice_gate must be off, advisory or strict")
	}
	return nil
}

// Sent reports whether a request's settings carry a mode.
func (s Settings) Sent() bool { return s.v.OutboundVoiceGate != nil }

// SetMode saves a mode ParseGateMode returned.
func (s *Settings) SetMode(mode proto.OutboundVoiceGateMode) { s.v.OutboundVoiceGate = &mode }

// Apply takes the mode when patch sets one.
func (s *Settings) Apply(patch Settings) {
	settingshape.Take(&s.v.OutboundVoiceGate, patch.v.OutboundVoiceGate)
}
