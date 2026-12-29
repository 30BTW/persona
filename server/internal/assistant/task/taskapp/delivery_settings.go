package taskapp

import (
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/settingshape"
)

// DeliverySettings say how far a task's change must have got before the task is done: a segment of the flat assistant
// profile. The gate replaced the older done_needs_delivery switch, and saving either clears the other.
type DeliverySettings struct{ v storedDelivery }

// storedDelivery is the persisted shape; a member that was never set is left out. It stays unnamed (an alias), so a decode error
// names only the member.
type storedDelivery = struct {
	DeliveryGate      *string `json:"delivery_gate,omitempty"`
	DoneNeedsDelivery *bool   `json:"done_needs_delivery,omitempty"`
}

var _ settingshape.Segment = (*DeliverySettings)(nil)

func (s DeliverySettings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *DeliverySettings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*DeliverySettings) SegmentKeys() []string             { return settingshape.Keys[storedDelivery]() }

// Gate is the gate in effect. Without a usable saved gate, the older switch means live (on) or off (off), and neither
// means merged.
func (s DeliverySettings) Gate() string {
	switch gate, legacy := s.v.DeliveryGate, s.v.DoneNeedsDelivery; {
	case gate != nil && ValidDeliveryGate(*gate):
		return *gate
	case legacy == nil:
		return DeliveryGateMerged
	case *legacy:
		return DeliveryGateLive
	}
	return DeliveryGateOff
}

// ValidDeliveryGate reports whether gate is one of the three.
func ValidDeliveryGate(gate string) bool {
	return gate == DeliveryGateOff || gate == DeliveryGateMerged || gate == DeliveryGateLive
}

// Check refuses a request for another gate.
func (s DeliverySettings) Check() error {
	if s.v.DeliveryGate != nil && !ValidDeliveryGate(*s.v.DeliveryGate) {
		return errors.New("delivery_gate must be off, merged or live")
	}
	return nil
}

// SetGate saves a gate ValidDeliveryGate accepts.
func (s *DeliverySettings) SetGate(gate string) { s.v = storedDelivery{DeliveryGate: &gate} }

// SetDoneNeedsDelivery saves the older switch.
func (s *DeliverySettings) SetDoneNeedsDelivery(on bool) {
	s.v = storedDelivery{DoneNeedsDelivery: &on}
}

// Apply takes what patch sets; its gate wins over its older switch.
func (s *DeliverySettings) Apply(patch DeliverySettings) {
	switch {
	case patch.v.DeliveryGate != nil:
		s.SetGate(*patch.v.DeliveryGate)
	case patch.v.DoneNeedsDelivery != nil:
		s.SetDoneNeedsDelivery(*patch.v.DoneNeedsDelivery)
	}
}

// Image is the saved choice as an undo compares it.
func (s DeliverySettings) Image() any { return [2]any{s.v.DeliveryGate, s.v.DoneNeedsDelivery} }
